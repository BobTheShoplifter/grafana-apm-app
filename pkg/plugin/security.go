package plugin

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Security: the vulnerabilities in the images a service runs (Trivy Operator) and the runtime
// threats seen in its containers (Falco), as an APM's code security and workload protection
// views show them. Both sources are optional and found on their own; without either the tab
// and page stay hidden.
//
//	trivy_image_vulnerabilities{namespace, image_digest, image_repository, image_tag, severity}   CVE count
//	trivy_vulnerability_id{namespace, image_digest, vuln_id, severity, resource, installed_version,
//	                       fixed_version, vuln_title, vuln_score, ...}                           1 per CVE
//	trivy_image_exposedsecrets{namespace, image_digest, severity}                                secret count
//	kube_pod_container_info{namespace, pod, container, image_id}                                 a pod's image
//
// Trivy reports per workload (a ReplicaSet), and old ReplicaSets keep their reports, so an
// image is identified by its digest: the service's images are the digests its pods ran
// (kube-state-metrics' image_id), which also leaves out the old ReplicaSets that no longer
// run. trivy_vulnerability_id is opt-in in the operator (metricsVulnIdEnabled) and a store may
// keep only some severities of it; the counts always cover every severity.
//
// Falco's events come from Loki (security_runtime.go).

const (
	trivyVulnMetric    = "trivy_image_vulnerabilities"
	trivyVulnIDMetric  = "trivy_vulnerability_id"
	trivySecretsMetric = "trivy_image_exposedsecrets"

	// maxSecurityCVEs caps the CVEs listed for a service: the most severe are kept.
	maxSecurityCVEs = 300
	// maxSecurityImages caps the images listed for a service: the running ones first.
	maxSecurityImages = 25
	// securityTrendPoints is about how many points the trend takes over the window.
	securityTrendPoints = 150
	// securityTimeout bounds one security query.
	securityTimeout = 25 * time.Second
)

// Severities, most severe first, as Trivy names them.
const (
	sevCritical = "Critical"
	sevHigh     = "High"
	sevMedium   = "Medium"
	sevLow      = "Low"
	sevUnknown  = "Unknown"
)

// vulnSeverityRank orders severities, most severe first. Unknown names rank last.
func vulnSeverityRank(s string) int {
	switch s {
	case sevCritical:
		return 0
	case sevHigh:
		return 1
	case sevMedium:
		return 2
	case sevLow:
		return 3
	default:
		return 4
	}
}

// SeverityCounts counts vulnerabilities (or secrets) by severity.
type SeverityCounts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
	Unknown  int `json:"unknown"`
}

func (c *SeverityCounts) add(severity string, n int) {
	switch severity {
	case sevCritical:
		c.Critical += n
	case sevHigh:
		c.High += n
	case sevMedium:
		c.Medium += n
	case sevLow:
		c.Low += n
	default:
		c.Unknown += n
	}
}

// digestVulnCounts are each image digest's CVE counts by severity. Trivy reports a digest once
// per reference it was scanned under (another tag, another registry), each series with the
// image's full counts: the largest is kept, never their sum. Pure.
func digestVulnCounts(vulns []queries.PromResult) map[string]SeverityCounts {
	most := map[string]map[string]int{}
	for _, r := range vulns {
		d, sev := r.Metric["image_digest"], r.Metric["severity"]
		if most[d] == nil {
			most[d] = map[string]int{}
		}
		if n := int(safeFloat(r.Value.Float())); n > most[d][sev] {
			most[d][sev] = n
		}
	}
	out := make(map[string]SeverityCounts, len(most))
	for d, bySev := range most {
		var c SeverityCounts
		for sev, n := range bySev {
			c.add(sev, n)
		}
		out[d] = c
	}
	return out
}

// Total is every severity together.
func (c SeverityCounts) Total() int { return c.Critical + c.High + c.Medium + c.Low + c.Unknown }

// SecurityImage is one image the service ran in the window.
type SecurityImage struct {
	// Image is repository:tag as Trivy reports it, or the pod spec's image when Trivy has no
	// report for it.
	Image  string `json:"image"`
	Digest string `json:"digest"`
	// Running says pods ran it at the window's end; Pods is how many.
	Running bool `json:"running"`
	Pods    int  `json:"pods,omitempty"`
	// Scanned says Trivy has a report for it: without one the counts are unknown, not zero.
	Scanned        bool           `json:"scanned"`
	Counts         SeverityCounts `json:"counts"`
	ExposedSecrets int            `json:"exposedSecrets,omitempty"`
	// Fixable counts its Critical and High CVEs that have a fixed version. Set only with the
	// per-CVE series.
	Fixable *int `json:"fixable,omitempty"`
}

// SecurityCVE is one vulnerability in a package of the running images.
type SecurityCVE struct {
	ID          string  `json:"id"`
	Severity    string  `json:"severity"`
	Package     string  `json:"package"`
	PackageType string  `json:"packageType,omitempty"`
	Installed   string  `json:"installed"`
	Fixed       string  `json:"fixed,omitempty"`
	Title       string  `json:"title,omitempty"`
	Score       float64 `json:"score,omitempty"`
	Published   string  `json:"published,omitempty"`
	URL         string  `json:"url,omitempty"`
	// Images are the running images that have it (Image of SecurityImage).
	Images []string `json:"images"`
	// Loaded says whether the service's processes load the package at this version (from
	// their loaded-packages reports); nil without reports.
	Loaded *bool `json:"loaded,omitempty"`
}

// SecurityTrendPoint is the most Critical and High CVEs of any image the service ran at a time.
type SecurityTrendPoint struct {
	T        int64 `json:"t"` // unix seconds
	Critical int   `json:"critical"`
	High     int   `json:"high"`
}

// ServiceSecurityResponse is GET /services/{namespace}/{service}/security.
type ServiceSecurityResponse struct {
	Sources queries.SecurityCapability `json:"sources"`
	// Images the service ran in the window, running ones first.
	Images []SecurityImage `json:"images"`
	// Current is the image most of the service's pods run at the window's end.
	Current *SecurityImage `json:"current,omitempty"`
	// CVEs in the running images, most severe first (with the per-CVE series).
	CVEs          []SecurityCVE `json:"cves"`
	CVEsTruncated bool          `json:"cvesTruncated,omitempty"`
	// Trend is the Critical and High CVEs of the running images over the window.
	Trend     []SecurityTrendPoint `json:"trend"`
	TrendStep int64                `json:"trendStep"`
	Runtime   *RuntimeSecurity     `json:"runtime,omitempty"`
	// Loaded summarizes the processes' loaded-packages reports; nil without any.
	Loaded *LoadedPackages `json:"loaded,omitempty"`
	// Incomplete names the parts a store did not answer: those are missing, not empty.
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r ServiceSecurityResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// handleServiceSecurity serves GET /services/{namespace}/{service}/security?from=&to=&environment=
func (a *App) handleServiceSecurity(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	if !to.After(from) {
		http.Error(w, `{"error":"from must be before to"}`, http.StatusBadRequest)
		return
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("security", orgID, roundedUnix(from), roundedUnix(to), namespace, service, env)
	a.writeCached(ctx, w, ck, "querying the service's security data failed", func(ctx context.Context) (any, error) {
		caps := a.cachedOrDetectCapabilities(ctx)
		loki := a.changeLoki(req.Header, a.resolveServiceToken(ctx), env)
		return a.serviceSecurity(ctx, a.prom(ctx), loki, caps.Security, namespace, service, env, from, to), nil
	})
}

// clusterMatchers are the configured label matchers that scope cluster-wide data to one
// environment: clusterSelectors, else queueBrokerSelectors. "" without an entry (or with several
// environments).
func (a *App) clusterMatchers(env string) string {
	if env == "" || strings.Contains(env, ",") {
		return ""
	}
	for _, m := range []map[string]string{a.settings.ClusterSelectors, a.settings.QueueBrokerSelectors} {
		if s, ok := m[env]; ok && validBrokerMatchers(s) {
			return strings.TrimSuffix(strings.TrimSpace(s), ",")
		}
	}
	return ""
}

// securityQueries are the PromQL of a service's security data.
type securityQueries struct {
	seen, running, vulns, secrets, trend string
}

// digestPattern finds an image digest in kube-state-metrics' image_id
// ("registry/repo@sha256:…", "docker-pullable://…@sha256:…" or a bare "sha256:…").
const digestPattern = `(?:.*@)?(sha256:[0-9a-f]{64})`

var imageDigestRe = regexp.MustCompile(`sha256:[0-9a-f]{64}`)

// imageDigest is the digest in an image id, or "". Pure.
func imageDigest(imageID string) string { return imageDigestRe.FindString(imageID) }

// buildSecurityQueries builds the queries for a service's container in a namespace. cluster are
// extra matchers (clusterMatchers). Pure.
func buildSecurityQueries(ksmInfo, nsLabel, containerLabel, namespace, service, cluster string, window time.Duration) securityQueries {
	ns := fmt.Sprintf(`%s=%s`, nsLabel, promStr(namespace))
	pods := matchers(ns, fmt.Sprintf(`%s=%s`, containerLabel, promStr(service)), cluster)
	trivy := matchers(ns, cluster)
	return securityQueries{
		seen: fmt.Sprintf(`max by (image_id, image_spec) (max_over_time(%s{%s}[%s]))`,
			ksmInfo, pods, promDuration(window)),
		running: fmt.Sprintf(`count by (image_id) (%s{%s})`, ksmInfo, pods),
		vulns: fmt.Sprintf(`max by (image_digest, image_registry, image_repository, image_tag, severity) (%s{%s})`,
			trivyVulnMetric, trivy),
		secrets: fmt.Sprintf(`max by (image_digest, severity) (%s{%s})`, trivySecretsMetric, trivy),
		trend: fmt.Sprintf(`max by (severity) (max by (image_digest, severity) (%s{%s, severity=~"Critical|High"}) `+
			`and on (image_digest) label_replace(%s{%s}, "image_digest", "$1", "image_id", %q))`,
			trivyVulnMetric, trivy, ksmInfo, pods, digestPattern),
	}
}

// cveQuery reads the per-CVE series of the given digests (digests are hex: no quoting needed).
// Pure.
func cveQuery(nsLabel, namespace, cluster string, digests []string) string {
	return fmt.Sprintf(`max by (image_digest, vuln_id, severity, resource, package_type, installed_version, fixed_version, `+
		`vuln_title, vuln_score, published_date) (%s{%s})`,
		trivyVulnIDMetric, matchers(fmt.Sprintf(`%s=%s`, nsLabel, promStr(namespace)), cluster,
			fmt.Sprintf(`image_digest=~"%s"`, strings.Join(digests, "|"))))
}

// securityTrendStep picks the trend's resolution: about securityTrendPoints points, at least
// five minutes, whole minutes.
func securityTrendStep(from, to time.Time) time.Duration {
	step := maxDuration(to.Sub(from)/securityTrendPoints, 5*time.Minute)
	return step.Round(time.Minute)
}

// serviceSecurity answers the Security tab for a service. loki is the logs datasource (nil
// without one): Falco's events and the loaded-packages reports are read from it.
func (a *App) serviceSecurity(ctx context.Context, prom *queries.PrometheusClient, loki *lokiSource,
	src queries.SecurityCapability, namespace, service, env string, from, to time.Time) ServiceSecurityResponse {
	resp := ServiceSecurityResponse{Sources: src, Images: []SecurityImage{}, CVEs: []SecurityCVE{}, Trend: []SecurityTrendPoint{}}
	if namespace == "" {
		// Pods, reports and events are all found through the namespace.
		return resp
	}
	cluster := a.clusterMatchers(env)
	logger := log.DefaultLogger.With("handler", "security")
	var mu sync.Mutex
	fail := func(part string, err error) {
		logger.Warn("security query failed", "part", part, "error", err)
		mu.Lock()
		resp.Incomplete = append(resp.Incomplete, part)
		mu.Unlock()
	}
	var wg sync.WaitGroup
	if src.Vulnerabilities && prom != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.securityVulnerabilities(ctx, prom, src, namespace, service, cluster, from, to, &resp, &mu, fail)
		}()
	}
	var loadedSet map[string]bool
	if src.CVEDetail && prom != nil && loki != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			set, info, err := a.readLoadedPackages(ctx, loki, namespace, service, cluster, to)
			if err != nil {
				fail("loaded packages", err)
				return
			}
			mu.Lock()
			loadedSet, resp.Loaded = set, info
			mu.Unlock()
		}()
	}
	if src.RuntimeEvents && loki != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rt, err := runtimeEvents(ctx, loki, runtimeTarget{namespace: namespace, service: service, cluster: cluster}, from, to)
			if err != nil {
				fail("runtime events", err)
				return
			}
			mu.Lock()
			resp.Runtime = rt
			mu.Unlock()
		}()
	}
	wg.Wait()
	markLoaded(resp.CVEs, loadedSet)
	sort.Strings(resp.Incomplete)
	return resp
}

// securityVulnerabilities fills the images, CVEs and trend.
func (a *App) securityVulnerabilities(ctx context.Context, prom *queries.PrometheusClient, src queries.SecurityCapability,
	namespace, service, cluster string, from, to time.Time, resp *ServiceSecurityResponse, mu *sync.Mutex, fail func(string, error)) {
	ctx, cancel := context.WithTimeout(ctx, securityTimeout)
	defer cancel()
	q := buildSecurityQueries(a.otelCfg.Runtime.Kube.ContainerInfo, a.otelCfg.Runtime.Labels.Namespace,
		a.otelCfg.Runtime.Container.ContainerLabel, namespace, service, cluster, to.Sub(from))

	var seen, running, vulns, secrets, trend []queries.PromResult
	var seenErr, runningErr, vulnsErr, secretsErr, trendErr error
	step := securityTrendStep(from, to)
	start, end := alignRange(from, to, step)
	var wg sync.WaitGroup
	run := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
	}
	run(func() { seen, seenErr = prom.InstantQuery(ctx, q.seen, to) })
	run(func() { running, runningErr = prom.InstantQuery(ctx, q.running, to) })
	run(func() { vulns, vulnsErr = prom.InstantQuery(ctx, q.vulns, to) })
	run(func() { secrets, secretsErr = prom.InstantQuery(ctx, q.secrets, to) })
	run(func() { trend, trendErr = prom.RangeQuery(ctx, q.trend, start, end, step) })
	wg.Wait()

	if seenErr != nil || runningErr != nil || vulnsErr != nil {
		fail("vulnerabilities", firstErr(seenErr, runningErr, vulnsErr))
		return
	}
	if secretsErr != nil {
		fail("exposed secrets", secretsErr)
	}
	images := securityImages(seen, running, vulns, secrets)

	var cves []SecurityCVE
	truncated := false
	if src.CVEDetail {
		digests := make([]string, 0, len(images))
		for _, img := range images {
			if img.Scanned {
				digests = append(digests, img.Digest)
			}
		}
		if len(digests) > 0 {
			rows, err := prom.InstantQuery(ctx, cveQuery(a.otelCfg.Runtime.Labels.Namespace, namespace, cluster, digests), to)
			if err != nil {
				fail("CVE list", err)
			} else {
				cves, truncated = securityCVEs(rows, images)
			}
		}
	}

	mu.Lock()
	defer mu.Unlock()
	resp.Images = images
	resp.Current = currentImage(images)
	if cves != nil {
		resp.CVEs = cves
	}
	resp.CVEsTruncated = truncated
	resp.TrendStep = int64(step.Seconds())
	if trendErr != nil {
		resp.Incomplete = append(resp.Incomplete, "trend")
		log.DefaultLogger.Warn("security trend query failed", "error", trendErr)
	} else {
		resp.Trend = securityTrend(trend)
	}
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// securityImages joins the images the service ran with Trivy's counts: running images first
// (most pods first), then the others by name. Pure.
func securityImages(seen, running, vulns, secrets []queries.PromResult) []SecurityImage {
	byDigest := map[string]*SecurityImage{}
	order := []string{}
	get := func(digest string) *SecurityImage {
		if img, ok := byDigest[digest]; ok {
			return img
		}
		img := &SecurityImage{Digest: digest}
		byDigest[digest] = img
		order = append(order, digest)
		return img
	}
	for _, r := range seen {
		d := imageDigest(r.Metric["image_id"])
		if d == "" {
			continue
		}
		img := get(d)
		if img.Image == "" {
			img.Image = displayImage(r.Metric["image_spec"], d)
		}
	}
	for _, r := range running {
		d := imageDigest(r.Metric["image_id"])
		if d == "" {
			continue
		}
		img := get(d)
		img.Running = true
		img.Pods += int(safeFloat(r.Value.Float()))
	}
	counts := digestVulnCounts(vulns)
	for _, r := range vulns {
		img, ok := byDigest[r.Metric["image_digest"]]
		if !ok {
			continue
		}
		if !img.Scanned {
			img.Scanned = true
			img.Counts = counts[img.Digest]
			if ref := imageRef(r.Metric); ref != "" {
				img.Image = displayImage(ref, img.Digest)
			}
		}
	}
	for _, r := range secrets {
		if img, ok := byDigest[r.Metric["image_digest"]]; ok {
			img.ExposedSecrets += int(safeFloat(r.Value.Float()))
		}
	}
	out := make([]SecurityImage, 0, len(order))
	for _, d := range order {
		img := byDigest[d]
		if img.Image == "" {
			img.Image = shortDigest(d)
		}
		out = append(out, *img)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Running != out[j].Running {
			return out[i].Running
		}
		if out[i].Scanned != out[j].Scanned {
			return out[i].Scanned
		}
		if out[i].Pods != out[j].Pods {
			return out[i].Pods > out[j].Pods
		}
		return out[i].Image < out[j].Image
	})
	if len(out) > maxSecurityImages {
		out = out[:maxSecurityImages]
	}
	return out
}

// imageRef is repository:tag from a Trivy series (the registry left out, as displayImage
// does). Pure.
func imageRef(m map[string]string) string {
	repo := m["image_repository"]
	if repo == "" {
		return ""
	}
	if tag := m["image_tag"]; tag != "" {
		return repo + ":" + tag
	}
	return repo
}

// displayImage names an image for display: the reference without its registry host, and
// with the digest's first 12 hex digits when it has no tag (an image pinned by digest).
// Pure.
func displayImage(ref, digest string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if first, rest, ok := strings.Cut(ref, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		ref = rest
	}
	if ref == "" {
		return shortDigest(digest)
	}
	if strings.Contains(ref[strings.LastIndex(ref, "/")+1:], ":") {
		return ref
	}
	hex := strings.TrimPrefix(digest, "sha256:")
	if len(hex) > 12 {
		hex = hex[:12]
	}
	if hex == "" {
		return ref
	}
	return ref + "@" + hex
}

// shortDigest is "sha256:" and the first 12 hex digits. Pure.
func shortDigest(d string) string {
	if len(d) > 19 {
		return d[:19]
	}
	return d
}

// currentImage is the running image with the most pods (ties: the more severe), or nil. Pure.
func currentImage(images []SecurityImage) *SecurityImage {
	var best *SecurityImage
	for i := range images {
		img := &images[i]
		if !img.Running {
			continue
		}
		if best == nil || img.Pods > best.Pods ||
			(img.Pods == best.Pods && img.Counts.Critical*1000+img.Counts.High > best.Counts.Critical*1000+best.Counts.High) {
			best = img
		}
	}
	if best == nil {
		return nil
	}
	c := *best
	return &c
}

// securityCVEs folds the per-CVE series into the running images' CVEs (most severe, fixable,
// highest score first) and fills each image's fixable count. truncated is set past
// maxSecurityCVEs. Pure apart from writing images[i].Fixable.
func securityCVEs(rows []queries.PromResult, images []SecurityImage) ([]SecurityCVE, bool) {
	idx := map[string]int{}
	for i, img := range images {
		idx[img.Digest] = i
	}
	fixable := map[string]map[string]bool{} // digest -> CVE|package with a fix
	byKey := map[string]*SecurityCVE{}
	var keys []string
	for _, r := range rows {
		m := r.Metric
		i, ok := idx[m["image_digest"]]
		if !ok || m["vuln_id"] == "" {
			continue
		}
		sev := m["severity"]
		key := m["vuln_id"] + "|" + m["resource"] + "|" + m["installed_version"]
		if m["fixed_version"] != "" && vulnSeverityRank(sev) <= 1 {
			if fixable[m["image_digest"]] == nil {
				fixable[m["image_digest"]] = map[string]bool{}
			}
			fixable[m["image_digest"]][key] = true
		}
		if !images[i].Running {
			continue
		}
		c, ok := byKey[key]
		if !ok {
			score, _ := strconv.ParseFloat(m["vuln_score"], 64)
			c = &SecurityCVE{ID: m["vuln_id"], Severity: sev, Package: m["resource"], PackageType: m["package_type"],
				Installed: m["installed_version"], Fixed: m["fixed_version"], Title: m["vuln_title"], Score: score,
				Published: m["published_date"], URL: cveURL(m["vuln_id"]), Images: []string{}}
			byKey[key] = c
			keys = append(keys, key)
		}
		if !containsString(c.Images, images[i].Image) {
			c.Images = append(c.Images, images[i].Image)
		}
	}
	for i := range images {
		if !images[i].Scanned {
			continue
		}
		n := len(fixable[images[i].Digest])
		images[i].Fixable = &n
	}
	out := make([]SecurityCVE, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ra, rb := vulnSeverityRank(a.Severity), vulnSeverityRank(b.Severity); ra != rb {
			return ra < rb
		}
		if (a.Fixed != "") != (b.Fixed != "") {
			return a.Fixed != ""
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Package < b.Package
	})
	if len(out) > maxSecurityCVEs {
		return out[:maxSecurityCVEs], true
	}
	return out, false
}

// cveURL links a vulnerability id to its advisory: CVEs to the Aqua vulnerability database
// (Trivy's own), GitHub advisories to GitHub. "" for other ids. Pure.
func cveURL(id string) string {
	switch {
	case strings.HasPrefix(id, "CVE-"):
		return "https://avd.aquasec.com/nvd/" + strings.ToLower(id)
	case strings.HasPrefix(id, "GHSA-"):
		return "https://github.com/advisories/" + id
	default:
		return ""
	}
}

// securityTrend reads the trend query's two series (one per severity) into points. Pure.
func securityTrend(rows []queries.PromResult) []SecurityTrendPoint {
	byT := map[int64]*SecurityTrendPoint{}
	for _, r := range rows {
		sev := r.Metric["severity"]
		for _, v := range r.Values {
			t := v.Timestamp()
			p, ok := byT[t]
			if !ok {
				p = &SecurityTrendPoint{T: t}
				byT[t] = p
			}
			n := int(safeFloat(v.Float()))
			switch sev {
			case sevCritical:
				p.Critical = n
			case sevHigh:
				p.High = n
			}
		}
	}
	out := make([]SecurityTrendPoint, 0, len(byT))
	for _, p := range byT {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}

// detectSecurity finds the optional security sources.
func (a *App) detectSecurity(ctx context.Context, headers http.Header, serviceToken string) queries.SecurityCapability {
	var out queries.SecurityCapability
	var mu sync.Mutex
	var wg sync.WaitGroup
	probe := func(metric string, set func(*queries.SecurityCapability)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := a.prom(ctx).SeriesExists(ctx, metric)
			if err != nil || !ok {
				return
			}
			mu.Lock()
			set(&out)
			mu.Unlock()
		}()
	}
	if a.promClient != nil {
		probe(trivyVulnMetric, func(c *queries.SecurityCapability) { c.Vulnerabilities = true })
		probe(trivyVulnIDMetric, func(c *queries.SecurityCapability) { c.CVEDetail = true })
	}
	if base := a.lokiURL(""); base != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok := detectRuntimeEvents(ctx, &lokiSource{base: base, headers: headers, token: serviceToken})
			mu.Lock()
			out.RuntimeEvents = ok
			mu.Unlock()
		}()
	}
	wg.Wait()
	if !out.Vulnerabilities {
		out.CVEDetail = false
	}
	return out
}
