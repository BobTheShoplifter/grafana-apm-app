package plugin

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Deploy markers: when a new version of a service rolled out. Deployments and Argo Rollouts
// both roll out by creating a ReplicaSet named <workload>-<pod-template-hash>, so the
// ReplicaSets' creation times (kube-state-metrics) are the deploys. The version is the image
// the ReplicaSet's pods ran: its tag, or a short digest when the image is pinned by digest.

// deployPoints is about how many points the deploy queries take over the window. They only
// need to see every ReplicaSet once, so they are coarse.
const deployPoints = 60

// DeployMarker is one rollout: a new ReplicaSet of the service's workload.
type DeployMarker struct {
	Time       int64  `json:"time"` // unix seconds, when the ReplicaSet was created
	ReplicaSet string `json:"replicaSet"`
	Version    string `json:"version,omitempty"` // image tag or short digest, when known
	// Change is "image" when the image differs from the previous ReplicaSet's, "config" when it
	// is the same (an env, config or other spec change); empty when the previous one is unknown.
	Change string `json:"change,omitempty"`
	// Previous is the previous ReplicaSet's version, when known.
	Previous string `json:"previous,omitempty"`
}

// Deploy change kinds.
const (
	deployChangeImage  = "image"
	deployChangeConfig = "config"
)

// DeploysResponse lists the rollouts in a window, oldest first.
type DeploysResponse struct {
	Deploys []DeployMarker `json:"deploys"`
	// Incomplete names what the metrics store did not answer: "deploys" or "versions".
	Incomplete []string `json:"incomplete,omitempty"`
}

// uncacheable keeps a partial answer out of the response cache.
func (r DeploysResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

func (a *App) handleDeploys(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	from, to := parseTimeRange(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("deploys", orgID, roundedUnix(from), roundedUnix(to), namespace, service)
	a.writeCached(ctx, w, ck, "querying deploys failed", func(ctx context.Context) (any, error) {
		return a.deployMarkers(ctx, a.prom(ctx), namespace, service, from, to), nil
	})
}

// deployStep is the deploy queries' resolution: about deployPoints points, at least 5 minutes.
func deployStep(from, to time.Time) time.Duration {
	step := maxDuration(to.Sub(from)/deployPoints, 5*time.Minute)
	return step.Round(time.Minute)
}

// deployQueries builds the two deploy queries: each ReplicaSet's creation time (leaving out
// ReplicaSets another workload owns), and the images its pods ran.
func (a *App) deployQueries(service, namespace string, window time.Duration) (created, images string) {
	k := a.otelCfg.Runtime.Kube
	win := promDuration(window)
	var nsMatcher string
	if namespace != "" {
		nsMatcher = fmt.Sprintf(`%s="%s"`, a.otelCfg.Runtime.Labels.Namespace, namespace)
	}
	rs := promRegexLiteral(service) + "-[a-z0-9]+"
	rsMatcher := fmt.Sprintf(`replicaset=~"%s"`, rs)
	created = fmt.Sprintf(
		`max by (replicaset) (max_over_time(%s{%s}[%s])) unless on (replicaset) max by (replicaset) (max_over_time(%s{%s}[%s]))`,
		k.ReplicaSetCreated, matchers(nsMatcher, rsMatcher), win,
		k.ReplicaSetOwner, matchers(nsMatcher, rsMatcher, fmt.Sprintf(`owner_name!="%s"`, service)), win)
	images = fmt.Sprintf(
		`max by (replicaset, image_spec, image) (label_replace(max by (pod, image_spec, image) (max_over_time(%s{%s}[%s])), "replicaset", "$1", "pod", "(.+)-[a-z0-9]+"))`,
		k.ContainerInfo, matchers(a.otelCfg.ContainerFilter(service, namespace), fmt.Sprintf(`pod=~"%s-[a-z0-9]+"`, rs)), win)
	return created, images
}

// deployMarkers lists the service's rollouts in [from, to].
func (a *App) deployMarkers(ctx context.Context, client *queries.PrometheusClient, namespace, service string, from, to time.Time) DeploysResponse {
	resp := DeploysResponse{Deploys: []DeployMarker{}}
	if client == nil {
		return resp
	}
	logger := log.DefaultLogger.With("handler", "deploys")
	step := deployStep(from, to)
	start, end := alignRange(from, to, step)
	createdQ, imagesQ := a.deployQueries(service, namespace, step)

	var created, images []queries.PromResult
	var createdErr, imagesErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		created, createdErr = client.RangeQuery(ctx, createdQ, start, end, step)
	}()
	go func() {
		defer wg.Done()
		images, imagesErr = client.RangeQuery(ctx, imagesQ, start, end, step)
	}()
	wg.Wait()

	if createdErr != nil {
		logger.Warn("deploy query failed", "error", createdErr)
		resp.Incomplete = append(resp.Incomplete, "deploys")
		return resp
	}
	if imagesErr != nil {
		logger.Warn("deploy versions query failed", "error", imagesErr)
		resp.Incomplete = append(resp.Incomplete, "versions")
	}
	resp.Deploys = buildDeployMarkers(created, images, from, to)
	return resp
}

// buildDeployMarkers joins ReplicaSet creation times with their images, keeping the ReplicaSets
// created in [from, to], oldest first. Each is compared with the ReplicaSet created before it
// (one that existed in the window, so its pods ran): a different image is a new version, the
// same image a change to the rest of the pod spec.
func buildDeployMarkers(created, images []queries.PromResult, from, to time.Time) []DeployMarker {
	refs := make(map[string]string)
	for _, r := range images {
		rs := r.Metric["replicaset"]
		if rs == "" || refs[rs] != "" {
			continue
		}
		if ref := strings.TrimSpace(r.Metric["image_spec"]); ref != "" {
			refs[rs] = ref
		} else if ref := strings.TrimSpace(r.Metric["image"]); ref != "" {
			refs[rs] = ref
		}
	}

	type replicaSet struct {
		name string
		at   int64
	}
	var all []replicaSet
	for _, r := range created {
		rs := r.Metric["replicaset"]
		var at float64
		for _, v := range r.Values {
			if f := v.Float(); isValidMetricValue(f) && f > at {
				at = f
			}
		}
		if rs != "" && at > 0 {
			all = append(all, replicaSet{name: rs, at: int64(at)})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].at != all[j].at {
			return all[i].at < all[j].at
		}
		return all[i].name < all[j].name
	})

	out := []DeployMarker{}
	for i, rs := range all {
		if rs.at < from.Unix() || rs.at > to.Unix() {
			continue
		}
		d := DeployMarker{Time: rs.at, ReplicaSet: rs.name, Version: imageVersion(refs[rs.name])}
		if ref := refs[rs.name]; ref != "" {
			for j := i - 1; j >= 0; j-- {
				prev := refs[all[j].name]
				if prev == "" {
					continue
				}
				d.Previous = imageVersion(prev)
				d.Change = deployChangeImage
				if prev == ref {
					d.Change = deployChangeConfig
				}
				break
			}
		}
		out = append(out, d)
	}
	return out
}

// imageVersion names the version in an image reference: its tag ("1.4.2"), else a short digest
// ("sha256:6511af12dee9") for an image pinned by digest or a bare image id. "" when neither.
func imageVersion(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	name, digest, _ := strings.Cut(ref, "@")
	slash := strings.LastIndex(name, "/")
	if i := strings.LastIndex(name, ":"); i > slash && !strings.HasPrefix(name, "sha256:") {
		return name[i+1:]
	}
	if digest == "" && strings.HasPrefix(name, "sha256:") {
		digest = name
	}
	if algo, hex, ok := strings.Cut(digest, ":"); ok && hex != "" {
		if len(hex) > 12 {
			hex = hex[:12]
		}
		return algo + ":" + hex
	}
	return ""
}
