package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	digestC = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func secSeries(labels map[string]string, v string) queries.PromResult {
	return queries.PromResult{Metric: labels, Value: queries.NewPromValue(0, v)}
}

// orderedPromServer answers each query with the results of the first matcher it contains (in
// order: a query holding several metric names takes the first that fits), else nothing. Range
// queries get a matrix.
func orderedPromServer(t *testing.T, matchers []string, results [][]queries.PromResult) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	seen := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		mu.Lock()
		*seen = append(*seen, q)
		mu.Unlock()
		res := []queries.PromResult{}
		for i, m := range matchers {
			if strings.Contains(q, m) {
				res = results[i]
				break
			}
		}
		kind := "vector"
		if strings.HasSuffix(r.URL.Path, "query_range") {
			kind = "matrix"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: kind, Result: res}})
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

func TestImageDigest(t *testing.T) {
	for in, want := range map[string]string{
		"registry.example.com/shop/api@" + digestA: digestA,
		"docker-pullable://shop/api@" + digestB:    digestB,
		digestC:                                    digestC,
		"shop/api:1.2.3":                           "",
		"":                                         "",
	} {
		if got := imageDigest(in); got != want {
			t.Errorf("imageDigest(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildSecurityQueries(t *testing.T) {
	q := buildSecurityQueries("kube_pod_container_info", "namespace", "container", "shop", "api", `cluster="eu"`, 6*time.Hour)
	for name, want := range map[string]string{
		"seen":    `max by (image_id, image_spec) (max_over_time(kube_pod_container_info{namespace="shop", container="api", cluster="eu"}[21600s]))`,
		"running": `count by (image_id) (kube_pod_container_info{namespace="shop", container="api", cluster="eu"})`,
	} {
		got := map[string]string{"seen": q.seen, "running": q.running}[name]
		if got != want {
			t.Errorf("%s = %s\nwant %s", name, got, want)
		}
	}
	if !strings.Contains(q.vulns, `trivy_image_vulnerabilities{namespace="shop", cluster="eu"}`) {
		t.Errorf("vulns scope: %s", q.vulns)
	}
	if !strings.Contains(q.trend, `and on (image_digest) label_replace(kube_pod_container_info{namespace="shop", container="api", cluster="eu"}`) ||
		!strings.Contains(q.trend, `severity=~"Critical|High"`) {
		t.Errorf("trend joins the running pods' digests: %s", q.trend)
	}
	cq := cveQuery("namespace", "shop", "", []string{digestA, digestB})
	if !strings.Contains(cq, `image_digest=~"`+digestA+"|"+digestB+`"`) || !strings.Contains(cq, "fixed_version") {
		t.Errorf("cve query: %s", cq)
	}
}

func TestSecurityImages(t *testing.T) {
	seen := []queries.PromResult{
		secSeries(map[string]string{"image_id": "reg/shop/api@" + digestA, "image_spec": "reg/shop/api:2"}, "1"),
		secSeries(map[string]string{"image_id": "reg/shop/api@" + digestB, "image_spec": "reg/shop/api:1"}, "1"),
		secSeries(map[string]string{"image_id": "reg/shop/api@" + digestC, "image_spec": "reg/shop/api:0"}, "1"),
		secSeries(map[string]string{"image_id": "no-digest", "image_spec": "x"}, "1"),
	}
	running := []queries.PromResult{secSeries(map[string]string{"image_id": "reg/shop/api@" + digestA}, "3")}
	vulns := []queries.PromResult{
		secSeries(map[string]string{"image_digest": digestA, "image_registry": "reg", "image_repository": "shop/api", "image_tag": "2", "severity": "High"}, "4"),
		secSeries(map[string]string{"image_digest": digestA, "image_registry": "reg", "image_repository": "shop/api", "image_tag": "2", "severity": "Critical"}, "1"),
		secSeries(map[string]string{"image_digest": digestB, "image_registry": "reg", "image_repository": "shop/api", "image_tag": "1", "severity": "High"}, "9"),
		secSeries(map[string]string{"image_digest": "sha256:other", "severity": "High"}, "50"),
	}
	secrets := []queries.PromResult{secSeries(map[string]string{"image_digest": digestB, "severity": "High"}, "2")}

	imgs := securityImages(seen, running, vulns, secrets)
	if len(imgs) != 3 {
		t.Fatalf("images = %+v", imgs)
	}
	if imgs[0].Digest != digestA || !imgs[0].Running || imgs[0].Pods != 3 || imgs[0].Image != "shop/api:2" {
		t.Errorf("the running image comes first: %+v", imgs[0])
	}
	if imgs[0].Counts.Critical != 1 || imgs[0].Counts.High != 4 || !imgs[0].Scanned {
		t.Errorf("counts of A: %+v", imgs[0])
	}
	var b, c SecurityImage
	for _, i := range imgs {
		switch i.Digest {
		case digestB:
			b = i
		case digestC:
			c = i
		}
	}
	if b.Running || b.Counts.High != 9 || b.ExposedSecrets != 2 {
		t.Errorf("B ran earlier: %+v", b)
	}
	if c.Scanned || c.Image != "reg/shop/api:0" || imgs[2].Digest != digestC {
		t.Errorf("C has no report, keeps the pod spec's image and sorts last: %+v", c)
	}
	cur := currentImage(imgs)
	if cur == nil || cur.Digest != digestA {
		t.Errorf("current = %+v", cur)
	}
	if currentImage([]SecurityImage{{Digest: digestB}}) != nil {
		t.Error("no running image: no current one")
	}
}

func TestSecurityCVEs(t *testing.T) {
	images := []SecurityImage{
		{Image: "api:2", Digest: digestA, Running: true, Scanned: true},
		{Image: "api:1", Digest: digestB, Scanned: true},
	}
	cve := func(d, id, sev, pkg, fixed, score string) queries.PromResult {
		return secSeries(map[string]string{"image_digest": d, "vuln_id": id, "severity": sev, "resource": pkg,
			"installed_version": "1.0.0", "fixed_version": fixed, "vuln_score": score, "vuln_title": id + " title"}, "1")
	}
	rows := []queries.PromResult{
		cve(digestA, "CVE-2026-0002", "High", "lodash", "", "7.5"),
		cve(digestA, "CVE-2026-0001", "High", "express", "4.22.0", "7.1"),
		cve(digestA, "GHSA-xxxx-yyyy-zzzz", "Critical", "jsonwebtoken", "10.0.0", "9.8"),
		cve(digestB, "CVE-2026-0009", "High", "express", "4.21.0", "8.0"),
		cve(digestB, "CVE-2026-0001", "High", "express", "4.22.0", "7.1"),
		cve("sha256:unknown", "CVE-2026-7777", "Critical", "x", "1", "10"),
	}
	out, truncated := securityCVEs(rows, images)
	if truncated || len(out) != 3 {
		t.Fatalf("cves = %+v", out)
	}
	if out[0].ID != "GHSA-xxxx-yyyy-zzzz" || out[0].URL != "https://github.com/advisories/GHSA-xxxx-yyyy-zzzz" {
		t.Errorf("critical first: %+v", out[0])
	}
	if out[1].ID != "CVE-2026-0001" || out[1].Fixed != "4.22.0" || out[1].URL != "https://avd.aquasec.com/nvd/cve-2026-0001" {
		t.Errorf("then fixable before unfixable: %+v", out[1])
	}
	if out[2].ID != "CVE-2026-0002" || out[2].Score != 7.5 || len(out[2].Images) != 1 || out[2].Images[0] != "api:2" {
		t.Errorf("unfixable last: %+v", out[2])
	}
	if images[0].Fixable == nil || *images[0].Fixable != 2 {
		t.Errorf("A has two fixable Critical/High: %v", images[0].Fixable)
	}
	if images[1].Fixable == nil || *images[1].Fixable != 2 {
		t.Errorf("B's fixable count is kept although it no longer runs: %v", images[1].Fixable)
	}
}

func TestDisplayImage(t *testing.T) {
	for _, tc := range []struct{ ref, digest, want string }{
		{"registry.example.com/team/api:1.2", digestA, "team/api:1.2"},
		{"registry.example.com/team/api", digestA, "team/api@aaaaaaaaaaaa"},
		{"registry.example.com/team/api@" + digestB, digestB, "team/api@bbbbbbbbbbbb"},
		{"localhost:5000/api", digestA, "api@aaaaaaaaaaaa"},
		{"localhost/api:dev", digestA, "api:dev"},
		{"library/nginx:1.27", digestA, "library/nginx:1.27"},
		{"", digestA, shortDigest(digestA)},
	} {
		if got := displayImage(tc.ref, tc.digest); got != tc.want {
			t.Errorf("displayImage(%q) = %q, want %q", tc.ref, got, tc.want)
		}
	}
}

func TestSecurityTrend(t *testing.T) {
	rows := []queries.PromResult{
		{Metric: map[string]string{"severity": "High"}, Values: []queries.PromValue{queries.NewPromValue(200, "5"), queries.NewPromValue(100, "7")}},
		{Metric: map[string]string{"severity": "Critical"}, Values: []queries.PromValue{queries.NewPromValue(100, "1")}},
	}
	got := securityTrend(rows)
	if len(got) != 2 || got[0].T != 100 || got[0].High != 7 || got[0].Critical != 1 || got[1].High != 5 || got[1].Critical != 0 {
		t.Errorf("trend = %+v", got)
	}
}

func TestClusterMatchers(t *testing.T) {
	a := &App{settings: queries.PluginSettings{
		ClusterSelectors:     map[string]string{"prod": `cluster="prod-eu",`, "bad": `cluster="x"} or vector(1) #`},
		QueueBrokerSelectors: map[string]string{"prod": `cluster="ignored"`, "dev": `cluster="dev-eu"`},
	}}
	for env, want := range map[string]string{"prod": `cluster="prod-eu"`, "dev": `cluster="dev-eu"`, "bad": "", "": "", "prod,dev": "", "x": ""} {
		if got := a.clusterMatchers(env); got != want {
			t.Errorf("clusterMatchers(%q) = %q, want %q", env, got, want)
		}
	}
}

// A real event line, as falcosidekick ships it with the outputFieldFormat
// "<timestamp>: <priority> <output> <custom_fields>".
const falcoLine = "09:06:44.859921416: Notice Unexpected connection to K8s API Server from container | " +
	"connection=10.0.4.192:46118->10.0.32.1:443 lport=46118 rport=443 fd_type=ipv4 fd_proto=tcp evt_type=connect " +
	"user=<NA> user_uid=10001 user_loginuid=-1 process=manager proc_exepath=/operator/manager_amd64 parent=containerd-shim " +
	"command=manager controller --leader-elect --max-concurrent-reconciles=10 --config-map-name=op-config webhook=x terminal=0 " +
	"container_id=881710e25f80 container_name=manager container_image_repository=ghcr.io/example/operator " +
	"container_image_tag=1.30.2 k8s_pod_name=operator-5675858d4b-4k9tm k8s_ns_name=operators cluster=eu"

func TestParseFalcoLine(t *testing.T) {
	msg, f := parseFalcoLine(falcoLine, "Notice")
	if msg != "Unexpected connection to K8s API Server from container" {
		t.Errorf("message = %q", msg)
	}
	for k, want := range map[string]string{
		"connection":     "10.0.4.192:46118->10.0.32.1:443",
		"user":           "<NA>",
		"process":        "manager",
		"command":        "manager controller --leader-elect --max-concurrent-reconciles=10 --config-map-name=op-config webhook=x",
		"terminal":       "0",
		"container_name": "manager",
		"k8s_pod_name":   "operator-5675858d4b-4k9tm",
		"cluster":        "eu",
	} {
		if f[k] != want {
			t.Errorf("field %s = %q, want %q", k, f[k], want)
		}
	}
	if _, ok := f["webhook"]; ok {
		t.Error("a key=value inside the command line is part of the command")
	}

	// Older outputs put the fields in parentheses after the message.
	msg, f = parseFalcoLine("2026-12-10T10:00:00.000000000+0000: Warning Shell spawned (user=root shell=sh parent=node)", "Warning")
	if msg != "Shell spawned" || f["user"] != "root" || f["parent"] != "node" || f["shell"] != "sh" {
		t.Errorf("older format: %q %v", msg, f)
	}
	msg, f = parseFalcoLine("Critical Something happened", "Critical")
	if msg != "Something happened" || f != nil {
		t.Errorf("no fields: %q %v", msg, f)
	}
}

func TestRuntimeSelector(t *testing.T) {
	got := runtimeSelector(runtimeTarget{namespace: "shop", service: "api.v2", cluster: `cluster="eu"`})
	want := `{rule=~".+", priority=~".+", k8s_ns_name="shop", k8s_pod_name=~"api\\.v2-.+", cluster="eu"} |~ ` + "`container_name=api\\.v2( |$)`"
	if got != want {
		t.Errorf("service selector = %s\nwant %s", got, want)
	}
	if got := runtimeSelector(runtimeTarget{}); got != `{rule=~".+", priority=~".+", k8s_ns_name=~".+"}` {
		t.Errorf("fleet selector = %s", got)
	}
	if got := runtimeSelector(runtimeTarget{namespace: "shop", urgentOnly: true}); !strings.Contains(got, `priority=~"(?i)emergency|alert|critical|error|warning"`) {
		t.Errorf("urgent selector = %s", got)
	}
	if got := runtimeCountQuery(runtimeTarget{namespace: "shop"}, time.Hour); !strings.HasPrefix(got, "sum by (rule, priority) (count_over_time({") ||
		!strings.HasSuffix(got, " [3600s]))") {
		t.Errorf("count query = %s", got)
	}
}

func TestFoldRuntime(t *testing.T) {
	ns := func(sec int64) string { return strconv.FormatInt(sec*int64(time.Second), 10) }
	streams := []lokiStream{
		{Stream: map[string]string{"rule": "Terminal shell in container", "priority": "Notice", "k8s_pod_name": "api-1", "k8s_ns_name": "shop", "tags": ",T1059,container,mitre_execution,shell"},
			Values: [][2]string{{ns(100), "Notice A shell was spawned | user=root process=sh container_name=api"}}},
		{Stream: map[string]string{"rule": "Exec into app container", "priority": "Critical", "k8s_pod_name": "api-2", "k8s_ns_name": "shop"},
			Values: [][2]string{{ns(300), "Critical Exec | process=sh"}, {ns(200), "Critical Exec | process=bash"}}},
	}
	counts := []queries.PromResult{
		secSeries(map[string]string{"rule": "Exec into app container", "priority": "Critical"}, "7"),
		secSeries(map[string]string{"rule": "Terminal shell in container", "priority": "Notice"}, "1"),
	}
	rt := foldRuntime(counts, streams)
	if rt.Total != 8 || len(rt.Rules) != 2 {
		t.Fatalf("runtime = %+v", rt)
	}
	if r := rt.Rules[0]; r.Rule != "Exec into app container" || r.Count != 7 || r.LastSeen != 300_000 || len(r.Pods) != 1 {
		t.Errorf("the critical rule first, counted from the metric query: %+v", r)
	}
	if tags := rt.Rules[1].Tags; len(tags) != 4 || tags[0] != "T1059" {
		t.Errorf("tags = %v", tags)
	}
	if len(rt.Events) != 3 || rt.Events[0].Time != 300_000 || rt.Events[0].Fields["process"] != "sh" || rt.Events[0].Pod != "api-2" {
		t.Errorf("events, newest first: %+v", rt.Events)
	}
	// Without the counts the events count themselves.
	if rt := foldRuntime(nil, streams); rt.Total != 3 {
		t.Errorf("events alone: total %d", rt.Total)
	}

	changes := runtimeChanges(rt, "api", changeScopeService)
	if len(changes) != 2 {
		t.Fatalf("the two critical events are in different minutes; the notice is left out: %+v", changes)
	}
}

func TestRuntimeChanges(t *testing.T) {
	rt := &RuntimeSecurity{Events: []RuntimeEvent{
		{Time: 120_500, Rule: "Exec into app container", Priority: "Critical", Pod: "api-1", Message: "Exec", Fields: map[string]string{"process": "sh"}},
		{Time: 120_000, Rule: "Exec into app container", Priority: "Critical", Pod: "api-1", Message: "Exec"},
		{Time: 60_000, Rule: "Write below etc", Priority: "Error", Pod: "api-1", Message: "Write"},
		{Time: 60_000, Rule: "Contact K8S API", Priority: "Notice", Pod: "api-1", Message: "API"},
	}}
	got := runtimeChanges(rt, "api", changeScopeService)
	if len(got) != 2 {
		t.Fatalf("changes = %+v", got)
	}
	if got[0].Kind != changeKindSecurity || got[0].Count != 2 || got[0].Severity != changeSeverityCritical ||
		got[0].Time != 120 || got[0].Detail != "Exec (process sh)" || got[0].Source != changeSourceFalco {
		t.Errorf("one change per rule, pod and minute: %+v", got[0])
	}
	if got[1].Severity != changeSeverityWarning || got[1].Title != "Write below etc" {
		t.Errorf("error is a warning: %+v", got[1])
	}
	if runtimeChanges(nil, "", changeScopeService) != nil {
		t.Error("nil runtime: no changes")
	}
}

func TestFoldFleet(t *testing.T) {
	running := []queries.PromResult{
		secSeries(map[string]string{"cluster": "eu", "namespace": "shop", "container": "api", "image_id": "r/api@" + digestA}, "2"),
		secSeries(map[string]string{"cluster": "eu", "namespace": "shop", "container": "api", "image_id": "r/api@" + digestA}, "1"),
		secSeries(map[string]string{"cluster": "eu", "namespace": "shop", "container": "web", "image_id": "r/web@" + digestB}, "1"),
		secSeries(map[string]string{"cluster": "us", "namespace": "shop", "container": "api", "image_id": "r/api@" + digestA}, "1"),
		secSeries(map[string]string{"cluster": "eu", "namespace": "infra", "container": "agent", "image_id": "r/agent@" + digestC}, "3"),
	}
	vulns := []queries.PromResult{
		secSeries(map[string]string{"image_digest": digestA, "image_repository": "api", "image_tag": "2", "severity": "Critical"}, "2"),
		secSeries(map[string]string{"image_digest": digestA, "image_repository": "api", "image_tag": "2", "severity": "High"}, "5"),
		secSeries(map[string]string{"image_digest": digestB, "image_repository": "web", "image_tag": "9", "severity": "High"}, "1"),
	}
	fixable := []queries.PromResult{secSeries(map[string]string{"image_digest": digestA}, "4")}
	rt := []queries.PromResult{
		secSeries(map[string]string{"cluster": "eu", "k8s_ns_name": "shop", "container_name": "web", "priority": "Critical"}, "3"),
		secSeries(map[string]string{"cluster": "eu", "k8s_ns_name": "shop", "container_name": "web", "priority": "Notice"}, "10"),
		secSeries(map[string]string{"cluster": "eu", "k8s_ns_name": "gone", "container_name": "old", "priority": "Warning"}, "1"),
	}
	rows, totals, n := foldFleet(running, vulns, nil, fixable, rt, "namespace", "container", true)
	if n != 3 || totals.Critical != 2 || totals.High != 6 {
		t.Errorf("totals count each running image once: %d %+v", n, totals)
	}
	if len(rows) != 5 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Container != "api" || rows[0].Counts.Critical != 2 || rows[0].Pods != 3 || *rows[0].Fixable != 4 || rows[0].Images[0] != "api:2" {
		t.Errorf("most critical first, a digest once per row: %+v", rows[0])
	}
	var web, old, agent *SecurityWorkload
	for i := range rows {
		switch rows[i].Container {
		case "web":
			web = &rows[i]
		case "old":
			old = &rows[i]
		case "agent":
			agent = &rows[i]
		}
	}
	if web == nil || web.RuntimeEvents != 13 || web.RuntimeUrgent != 3 {
		t.Errorf("web's events: %+v", web)
	}
	if old == nil || old.Running || old.RuntimeUrgent != 1 {
		t.Errorf("a container with events and no pod: %+v", old)
	}
	if agent == nil || agent.Scanned || agent.Images[0] != shortDigest(digestC) {
		t.Errorf("an image without a report: %+v", agent)
	}
}

func TestServiceSecurity(t *testing.T) {
	srv, seen := orderedPromServer(t,
		[]string{"label_replace", "max_over_time(kube_pod_container_info", "count by (image_id)", trivyVulnIDMetric, trivySecretsMetric, trivyVulnMetric},
		[][]queries.PromResult{
			{{Metric: map[string]string{"severity": "High"}, Values: []queries.PromValue{queries.NewPromValue(100, "4"), queries.NewPromValue(400, "6")}}},
			{secSeries(map[string]string{"image_id": "r/api@" + digestA, "image_spec": "r/api:2"}, "1")},
			{secSeries(map[string]string{"image_id": "r/api@" + digestA}, "2")},
			{secSeries(map[string]string{"image_digest": digestA, "vuln_id": "CVE-2026-1", "severity": "High", "resource": "express", "installed_version": "4.0.0", "fixed_version": "4.1.0"}, "1")},
			{},
			{secSeries(map[string]string{"image_digest": digestA, "image_repository": "r/api", "image_tag": "2", "severity": "High"}, "6")},
		})
	app := &App{otelCfg: otelconfig.Default(), settings: queries.PluginSettings{}}
	prom := queries.NewPrometheusClient(srv.URL, "")
	src := queries.SecurityCapability{Vulnerabilities: true, CVEDetail: true}
	to := time.Unix(1_700_000_000, 0)
	resp := app.serviceSecurity(context.Background(), prom, nil, src, "shop", "api", "", to.Add(-time.Hour), to)
	if len(resp.Incomplete) != 0 {
		t.Fatalf("incomplete: %v (queries %v)", resp.Incomplete, *seen)
	}
	if resp.Current == nil || resp.Current.Counts.High != 6 || resp.Current.Pods != 2 || *resp.Current.Fixable != 1 {
		t.Errorf("current = %+v", resp.Current)
	}
	if len(resp.CVEs) != 1 || resp.CVEs[0].Fixed != "4.1.0" {
		t.Errorf("cves = %+v", resp.CVEs)
	}
	if len(resp.Trend) != 2 || resp.Trend[1].High != 6 {
		t.Errorf("trend = %+v", resp.Trend)
	}
	if resp.Runtime != nil {
		t.Error("no runtime source: no runtime part")
	}
	if r := app.serviceSecurity(context.Background(), prom, nil, src, "", "api", "", to.Add(-time.Hour), to); len(r.Images) != 0 {
		t.Error("without a namespace nothing is looked up")
	}
}

func TestFormatServiceSecurity(t *testing.T) {
	fix := 1
	r := ServiceSecurityResponse{
		Sources: queries.SecurityCapability{Vulnerabilities: true, CVEDetail: true, RuntimeEvents: true},
		Images:  []SecurityImage{{Image: "api:2", Running: true, Pods: 2, Scanned: true, Counts: SeverityCounts{High: 3}, Fixable: &fix}},
		CVEs:    []SecurityCVE{{ID: "CVE-2026-1", Severity: "High", Package: "express", Installed: "4.0.0", Fixed: "4.1.0"}},
		Runtime: &RuntimeSecurity{Total: 2, Rules: []RuntimeRule{{Rule: "Exec into app container", Priority: "Critical", Count: 2,
			Tags: []string{"T1059", "container", "mitre_execution"}}},
			Events: []RuntimeEvent{{Rule: "Exec into app container", Fields: map[string]string{"command": "sh -c printenv SECRET"}}}},
	}
	r.Current = &r.Images[0]
	text := formatServiceSecurity("api", "shop", r, time.Unix(0, 0), time.Unix(3600, 0))
	for _, want := range []string{"Running now: api:2 on 2 pods: 0 Critical, 3 High", "1 of the Critical and High have a fixed version",
		"High CVE-2026-1 in express 4.0.0 (fixed in 4.1.0)", `Critical "Exec into app container": 2 events`, "MITRE T1059, mitre_execution"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "printenv") {
		t.Error("command lines stay out of the model's input")
	}
	none := formatServiceSecurity("api", "shop", ServiceSecurityResponse{}, time.Unix(0, 0), time.Unix(1, 0))
	if !strings.Contains(none, "No security source is installed") {
		t.Errorf("no sources: %s", none)
	}
}

func TestParseLokiVector(t *testing.T) {
	body := []byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"rule":"r","priority":"Critical"},"value":[1700000000.1,"5"]}]}}`)
	got, err := parseLokiVector(body)
	if err != nil || len(got) != 1 || got[0].Metric["rule"] != "r" || got[0].Value.Float() != 5 {
		t.Errorf("vector = %+v, %v", got, err)
	}
	if got, err := parseLokiVector([]byte(`{"data":{"resultType":"streams","result":[]}}`)); err != nil || got != nil {
		t.Errorf("streams answer: %v %v", got, err)
	}
}

// One digest scanned under two tags (or registries) is two Trivy series with the same counts:
// the image's and the fleet's numbers count it once.
func TestTrivyDigestUnderTwoTagsCountsOnce(t *testing.T) {
	vulns := []queries.PromResult{
		secSeries(map[string]string{"image_digest": digestA, "image_repository": "shop/api", "image_tag": "1.4.0", "severity": "Critical"}, "5"),
		secSeries(map[string]string{"image_digest": digestA, "image_repository": "shop/api", "image_tag": "latest", "severity": "Critical"}, "5"),
		secSeries(map[string]string{"image_digest": digestA, "image_registry": "mirror.example.com", "image_repository": "shop/api", "image_tag": "1.4.0", "severity": "High"}, "2"),
		secSeries(map[string]string{"image_digest": digestA, "image_repository": "shop/api", "image_tag": "1.4.0", "severity": "High"}, "2"),
	}
	running := []queries.PromResult{
		secSeries(map[string]string{"cluster": "c", "namespace": "shop", "container": "api", "image_id": "x@" + digestA}, "2"),
	}
	rows, totals, _ := foldFleet(running, vulns, nil, nil, nil, "namespace", "container", false)
	if len(rows) != 1 || rows[0].Counts.Critical != 5 || rows[0].Counts.High != 2 || totals.Critical != 5 || totals.High != 2 {
		t.Errorf("fleet: rows %+v, totals %+v", rows, totals)
	}
	seen := []queries.PromResult{secSeries(map[string]string{"image_id": "x@" + digestA, "image_spec": "shop/api:1.4.0"}, "1")}
	imgs := securityImages(seen, nil, vulns, nil)
	if len(imgs) != 1 || imgs[0].Counts.Critical != 5 || imgs[0].Counts.High != 2 || !imgs[0].Scanned {
		t.Errorf("service images: %+v", imgs)
	}
}
