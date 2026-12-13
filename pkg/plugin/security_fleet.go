package plugin

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The Security page: every container running in the clusters with the vulnerabilities of its
// image and the Falco events seen in it, whether or not it is an instrumented service. Rows are
// (cluster, namespace, container): the APM's services are containers named after the service,
// and platform workloads (agents, operators, databases) show up next to them.

// maxFleetWorkloads caps the page's rows: the most severe are kept.
const maxFleetWorkloads = 1000

// SecurityWorkload is one container across its running pods.
type SecurityWorkload struct {
	Cluster   string `json:"cluster,omitempty"`
	Namespace string `json:"namespace"`
	Container string `json:"container"`
	// Images are the images it runs at the window's end (repository:tag).
	Images []string `json:"images"`
	Pods   int      `json:"pods"`
	// Scanned says Trivy has a report for at least one of its images.
	Scanned        bool           `json:"scanned"`
	Counts         SeverityCounts `json:"counts"`
	ExposedSecrets int            `json:"exposedSecrets,omitempty"`
	// Fixable counts the Critical and High CVEs with a fixed version (with the per-CVE series).
	Fixable *int `json:"fixable,omitempty"`
	// RuntimeEvents counts its Falco events in the window; RuntimeUrgent those of warning
	// priority and above. Running is false for a container that has events but no pod now.
	RuntimeEvents int  `json:"runtimeEvents"`
	RuntimeUrgent int  `json:"runtimeUrgent"`
	Running       bool `json:"running"`
}

// SecurityFleetResponse is GET /security.
type SecurityFleetResponse struct {
	Sources   queries.SecurityCapability `json:"sources"`
	Workloads []SecurityWorkload         `json:"workloads"`
	// Totals add up the distinct running images once each; Images counts them.
	Totals     SeverityCounts `json:"totals"`
	Images     int            `json:"images"`
	Truncated  bool           `json:"truncated,omitempty"`
	Incomplete []string       `json:"incomplete,omitempty"`
}

func (r SecurityFleetResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// handleSecurityFleet serves GET /security?from=&to=&environment=
func (a *App) handleSecurityFleet(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	if !to.After(from) {
		http.Error(w, `{"error":"from must be before to"}`, http.StatusBadRequest)
		return
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("security-fleet", orgID, roundedUnix(from), roundedUnix(to), env)
	a.writeCached(ctx, w, ck, "querying the security overview failed", func(ctx context.Context) (any, error) {
		caps := a.cachedOrDetectCapabilities(ctx)
		var loki *lokiSource
		if caps.Security.RuntimeEvents {
			loki = a.changeLoki(req.Header, a.resolveServiceToken(ctx), env)
		}
		return a.securityFleet(ctx, a.prom(ctx), loki, caps.Security, env, from, to), nil
	})
}

// fleetKey identifies a row.
type fleetKey struct{ cluster, namespace, container string }

// fleetQueries are the page's PromQL. cluster are extra matchers. Pure.
func fleetQueries(ksmInfo, nsLabel, containerLabel, cluster string, cveDetail bool) (running, vulns, secrets, fixable string) {
	running = fmt.Sprintf(`count by (cluster, %s, %s, image_id) (%s{%s})`, nsLabel, containerLabel, ksmInfo, cluster)
	vulns = fmt.Sprintf(`max by (image_digest, image_registry, image_repository, image_tag, severity) (%s{%s})`,
		trivyVulnMetric, cluster)
	secrets = fmt.Sprintf(`max by (image_digest, severity) (%s{%s})`, trivySecretsMetric, cluster)
	if cveDetail {
		fixable = fmt.Sprintf(`count by (image_digest) (max by (image_digest, vuln_id, resource, installed_version) (%s{%s}))`,
			trivyVulnIDMetric, matchers(cluster, `fixed_version!=""`, `severity=~"Critical|High"`))
	}
	return running, vulns, secrets, fixable
}

// fleetRuntimeQuery counts every container's Falco events by priority over a window, the
// container read from the event's text. Pure.
func fleetRuntimeQuery(cluster string, window time.Duration) string {
	return fmt.Sprintf("sum by (cluster, k8s_ns_name, container_name, priority) (count_over_time(%s | regexp `container_name=(?P<container_name>[^ ]+)` [%s]))",
		runtimeSelector(runtimeTarget{cluster: cluster}), promDuration(window))
}

func (a *App) securityFleet(ctx context.Context, prom *queries.PrometheusClient, loki *lokiSource,
	src queries.SecurityCapability, env string, from, to time.Time) SecurityFleetResponse {
	resp := SecurityFleetResponse{Sources: src, Workloads: []SecurityWorkload{}}
	if prom == nil {
		return resp
	}
	ctx, cancel := context.WithTimeout(ctx, securityTimeout)
	defer cancel()
	cluster := a.clusterMatchers(env)
	runningQ, vulnsQ, secretsQ, fixableQ := fleetQueries(a.otelCfg.Runtime.Kube.ContainerInfo,
		a.otelCfg.Runtime.Labels.Namespace, a.otelCfg.Runtime.Container.ContainerLabel, cluster, src.CVEDetail)

	var running, vulns, secrets, fixable, rt []queries.PromResult
	errs := map[string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	query := func(part, q string, out *[]queries.PromResult) {
		if q == "" {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := prom.InstantQuery(ctx, q, to)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[part] = err
				return
			}
			*out = res
		}()
	}
	query("containers", runningQ, &running)
	if src.Vulnerabilities {
		query("vulnerabilities", vulnsQ, &vulns)
		query("exposed secrets", secretsQ, &secrets)
		query("fixable", fixableQ, &fixable)
	}
	if src.RuntimeEvents && loki != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, err := loki.get(ctx, "/loki/api/v1/query", url.Values{
				"query": {fleetRuntimeQuery(cluster, to.Sub(from))},
				"time":  {strconv.FormatInt(to.UnixNano(), 10)},
			})
			var res []queries.PromResult
			if err == nil {
				res, err = parseLokiVector(body)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs["runtime events"] = err
				return
			}
			rt = res
		}()
	}
	wg.Wait()
	for part, err := range errs {
		log.DefaultLogger.Warn("security overview query failed", "part", part, "error", err)
		resp.Incomplete = append(resp.Incomplete, part)
	}
	sort.Strings(resp.Incomplete)
	if errs["containers"] != nil {
		return resp
	}
	nsLabel, ctrLabel := a.otelCfg.Runtime.Labels.Namespace, a.otelCfg.Runtime.Container.ContainerLabel
	resp.Workloads, resp.Totals, resp.Images = foldFleet(running, vulns, secrets, fixable, rt, nsLabel, ctrLabel, src.CVEDetail)
	if len(resp.Workloads) > maxFleetWorkloads {
		resp.Workloads = resp.Workloads[:maxFleetWorkloads]
		resp.Truncated = true
	}
	return resp
}

// fleetImage is one image's Trivy data.
type fleetImage struct {
	ref     string
	counts  SeverityCounts
	scanned bool
	secrets int
	fixable int
}

// foldFleet joins the running containers with their images' reports and their Falco events,
// most severe first. Pure.
func foldFleet(running, vulns, secrets, fixable, rt []queries.PromResult, nsLabel, ctrLabel string, cveDetail bool) ([]SecurityWorkload, SeverityCounts, int) {
	images := map[string]*fleetImage{}
	img := func(d string) *fleetImage {
		i, ok := images[d]
		if !ok {
			i = &fleetImage{}
			images[d] = i
		}
		return i
	}
	counts := digestVulnCounts(vulns)
	for _, r := range vulns {
		i := img(r.Metric["image_digest"])
		i.scanned = true
		i.counts = counts[r.Metric["image_digest"]]
		if i.ref == "" {
			i.ref = displayImage(imageRef(r.Metric), r.Metric["image_digest"])
		}
	}
	for _, r := range secrets {
		img(r.Metric["image_digest"]).secrets += int(safeFloat(r.Value.Float()))
	}
	for _, r := range fixable {
		img(r.Metric["image_digest"]).fixable = int(safeFloat(r.Value.Float()))
	}

	rows := map[fleetKey]*SecurityWorkload{}
	digestsOf := map[fleetKey]map[string]bool{}
	row := func(k fleetKey) *SecurityWorkload {
		w, ok := rows[k]
		if !ok {
			w = &SecurityWorkload{Cluster: k.cluster, Namespace: k.namespace, Container: k.container, Images: []string{}}
			rows[k] = w
			digestsOf[k] = map[string]bool{}
		}
		return w
	}
	runningDigests := map[string]bool{}
	for _, r := range running {
		k := fleetKey{r.Metric["cluster"], r.Metric[nsLabel], r.Metric[ctrLabel]}
		if k.namespace == "" || k.container == "" {
			continue
		}
		w := row(k)
		w.Running = true
		w.Pods += int(safeFloat(r.Value.Float()))
		d := imageDigest(r.Metric["image_id"])
		if d == "" || digestsOf[k][d] {
			continue
		}
		digestsOf[k][d] = true
		runningDigests[d] = true
		i, ok := images[d]
		if !ok || !i.scanned {
			w.Images = append(w.Images, shortDigest(d))
			continue
		}
		w.Images = append(w.Images, i.ref)
		w.Scanned = true
		w.Counts.Critical += i.counts.Critical
		w.Counts.High += i.counts.High
		w.Counts.Medium += i.counts.Medium
		w.Counts.Low += i.counts.Low
		w.Counts.Unknown += i.counts.Unknown
		w.ExposedSecrets += i.secrets
		if cveDetail {
			n := i.fixable
			if w.Fixable != nil {
				n += *w.Fixable
			}
			w.Fixable = &n
		}
	}
	for _, r := range rt {
		k := fleetKey{r.Metric["cluster"], r.Metric["k8s_ns_name"], r.Metric["container_name"]}
		if k.namespace == "" || k.container == "" {
			continue
		}
		n := int(safeFloat(r.Value.Float()))
		if n <= 0 {
			continue
		}
		w := row(k)
		w.RuntimeEvents += n
		if falcoPriorityRank(r.Metric["priority"]) <= 4 {
			w.RuntimeUrgent += n
		}
	}

	var totals SeverityCounts
	count := 0
	for d := range runningDigests {
		if i, ok := images[d]; ok && i.scanned {
			totals.Critical += i.counts.Critical
			totals.High += i.counts.High
			totals.Medium += i.counts.Medium
			totals.Low += i.counts.Low
			totals.Unknown += i.counts.Unknown
		}
		count++
	}
	out := make([]SecurityWorkload, 0, len(rows))
	for _, w := range rows {
		sort.Strings(w.Images)
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Counts.Critical != b.Counts.Critical {
			return a.Counts.Critical > b.Counts.Critical
		}
		if a.RuntimeUrgent != b.RuntimeUrgent {
			return a.RuntimeUrgent > b.RuntimeUrgent
		}
		if a.Counts.High != b.Counts.High {
			return a.Counts.High > b.Counts.High
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Container != b.Container {
			return a.Container < b.Container
		}
		return a.Cluster < b.Cluster
	})
	return out, totals, count
}
