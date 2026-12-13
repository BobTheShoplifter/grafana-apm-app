package plugin

import (
	"context"
	"encoding/json"
	"math"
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

func newTimelineApp() *App {
	return &App{otelCfg: otelconfig.Default()}
}

func TestTimelineStep(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	cases := []struct {
		window time.Duration
		want   time.Duration
	}{
		{time.Hour, 30 * time.Second},
		{3 * time.Hour, 2 * time.Minute},
		{6 * time.Hour, 5 * time.Minute},
		{24 * time.Hour, 15 * time.Minute},
		{7 * 24 * time.Hour, 2 * time.Hour},
		{400 * 24 * time.Hour, 24 * time.Hour},
	}
	for _, c := range cases {
		if got := timelineStep(base, base.Add(c.window)); got != c.want {
			t.Errorf("timelineStep(%s) = %s, want %s", c.window, got, c.want)
		}
	}
}

func TestAlignRange(t *testing.T) {
	start, end := alignRange(time.Unix(1000, 0), time.Unix(1095, 0), 30*time.Second)
	if start.Unix() != 990 || end.Unix() != 1110 {
		t.Errorf("alignRange = %d..%d, want 990..1110", start.Unix(), end.Unix())
	}
	start, end = alignRange(time.Unix(1200, 0), time.Unix(1200, 0), time.Minute)
	if start.Unix() != 1200 || end.Unix() != 1260 {
		t.Errorf("an empty range still gets one step: %d..%d", start.Unix(), end.Unix())
	}
}

func TestJoinLegsTagsEverySeries(t *testing.T) {
	q := joinLegs([]timelineLeg{{key: "a", expr: "sum(x)"}, {key: "b", expr: "max(y)"}})
	want := `label_replace(sum(x), "apm_series", "a", "", "") or label_replace(max(y), "apm_series", "b", "", "")`
	if q != want {
		t.Errorf("joinLegs =\n%s\nwant\n%s", q, want)
	}
}

func legKeys(legs []timelineLeg) map[string]timelineLeg {
	m := make(map[string]timelineLeg, len(legs))
	for _, l := range legs {
		m[l.key] = l
	}
	return m
}

func TestRuntimeLegsNodeJS(t *testing.T) {
	a := newTimelineApp()
	discovered := map[string]bool{
		"nodejs_heap_size_used_bytes":    true,
		"nodejs_heap_size_limit_bytes":   true,
		"nodejs_eventloop_delay_p99":     true, // unit suffix left off by some exporters
		"nodejs_gc_duration_seconds_sum": true,
	}
	runtime, legs := a.runtimeTimelineLegs(discovered, `app="checkout"`, windowsFor(30*time.Second))
	if runtime != "nodejs" {
		t.Fatalf("runtime = %q, want nodejs", runtime)
	}
	got := legKeys(legs)
	for _, k := range []string{tsEventLoopP99, tsGCPause, tsHeapUsed, tsHeapLimit} {
		if _, ok := got[k]; !ok {
			t.Errorf("missing leg %s", k)
		}
	}
	for _, k := range []string{tsEventLoopUtil, tsHeapCommitted} {
		if _, ok := got[k]; ok {
			t.Errorf("leg %s for a metric the service does not emit", k)
		}
	}
	if !strings.Contains(got[tsEventLoopP99].expr, `max_over_time(nodejs_eventloop_delay_p99{app="checkout"}[60s])`) {
		t.Errorf("event loop leg should use the unsuffixed name and a 1m window: %s", got[tsEventLoopP99].expr)
	}
	gc := got[tsGCPause]
	if gc.by != "kind" || !strings.Contains(gc.expr, "sum by (kind) (rate(nodejs_gc_duration_seconds_sum") || !strings.Contains(gc.expr, "[120s]") {
		t.Errorf("GC leg = %+v", gc)
	}
}

func TestRuntimeLegsJVMAndGo(t *testing.T) {
	a := newTimelineApp()
	runtime, legs := a.runtimeTimelineLegs(map[string]bool{
		"jvm_memory_used_bytes":       true,
		"jvm_memory_max_bytes":        true,
		"jvm_gc_duration_seconds_sum": true,
	}, `app="orders"`, windowsFor(5*time.Minute))
	if runtime != "jvm" {
		t.Fatalf("runtime = %q, want jvm", runtime)
	}
	got := legKeys(legs)
	if got[tsGCPause].by != "gc" {
		t.Errorf("JVM GC splits by the gc label: %+v", got[tsGCPause])
	}
	if !strings.Contains(got[tsHeapLimit].expr, `> 0`) || !strings.Contains(got[tsHeapLimit].expr, `area="heap"`) {
		t.Errorf("JVM heap limit must skip unbounded pools: %s", got[tsHeapLimit].expr)
	}
	if _, ok := got[tsEventLoopP99]; ok {
		t.Error("no event loop for the JVM")
	}

	runtime, legs = a.runtimeTimelineLegs(map[string]bool{"go_goroutines": true, "go_memstats_alloc_bytes": true, "go_gc_duration_seconds_sum": true}, `app="gw"`, windowsFor(time.Minute))
	if runtime != "go" {
		t.Fatalf("runtime = %q, want go", runtime)
	}
	if got := legKeys(legs); got[tsGCPause].by != "" || got[tsHeapUsed].expr == "" {
		t.Errorf("Go legs = %+v", legs)
	}

	if runtime, legs := a.runtimeTimelineLegs(map[string]bool{"process_cpu_seconds_total": true}, `app="x"`, windowsFor(time.Minute)); runtime != "" || len(legs) != 0 {
		t.Errorf("no runtime: got %q with %d legs", runtime, len(legs))
	}
}

func TestInfraAndRestartLegs(t *testing.T) {
	a := newTimelineApp()
	legs := legKeys(a.infraTimelineLegs("checkout", "shop", windowsFor(30*time.Second)))
	if !strings.Contains(legs[tsCPUThrottled].expr, `container_cpu_cfs_throttled_periods_total{container="checkout", namespace="shop"}[120s]`) {
		t.Errorf("throttling leg = %s", legs[tsCPUThrottled].expr)
	}
	if !strings.Contains(legs[tsHPAMax].expr, `kube_horizontalpodautoscaler_info{namespace="shop", scaletargetref_name="checkout"}`) {
		t.Errorf("the autoscaler is found by its scale target: %s", legs[tsHPAMax].expr)
	}
	if !strings.Contains(legs[tsMemoryUsedMax].expr, "container_memory_working_set_bytes") {
		t.Errorf("memory is the working set: %s", legs[tsMemoryUsedMax].expr)
	}
	// No namespace: no empty matcher in the selectors.
	for _, l := range a.infraTimelineLegs("checkout", "", windowsFor(time.Minute)) {
		if strings.Contains(l.expr, "{, ") || strings.Contains(l.expr, ", }") {
			t.Errorf("bad selector without a namespace: %s", l.expr)
		}
	}

	r := legKeys(a.restartTimelineLegs("checkout", "shop", restartStep(30*time.Second)))
	if !strings.Contains(r[tsRestarts].expr, "[120s]") {
		t.Errorf("restarts count over the restart step: %s", r[tsRestarts].expr)
	}
	if !strings.Contains(r[tsOOMKills].expr, `reason="OOMKilled"`) || !strings.Contains(r[tsOOMKills].expr, "on (namespace, pod, container)") {
		t.Errorf("OOM kills leg = %s", r[tsOOMKills].expr)
	}
}

func TestParseTimelineSeries(t *testing.T) {
	legs := []timelineLeg{{key: tsGCPause, by: "kind"}, {key: tsRestarts}}
	results := []queries.PromResult{
		{Metric: map[string]string{timelineSeriesLabel: tsGCPause, "kind": "major"}, Values: []queries.PromValue{
			queries.NewPromValue(60, "0.01"), queries.NewPromValue(90, "NaN"), queries.NewPromValue(120, "+Inf"),
		}},
		{Metric: map[string]string{timelineSeriesLabel: tsRestarts}, Values: []queries.PromValue{
			queries.NewPromValue(60, "1.0138"), queries.NewPromValue(120, "0.2"),
		}},
		{Metric: map[string]string{timelineSeriesLabel: "unknown"}, Values: []queries.PromValue{queries.NewPromValue(60, "1")}},
		{Metric: map[string]string{timelineSeriesLabel: tsGCPause, "kind": "minor"}, Values: []queries.PromValue{queries.NewPromValue(60, "NaN")}},
	}
	got := parseTimelineSeries(results, legs)
	if len(got) != 2 {
		t.Fatalf("series = %+v, want the major GC and restarts only", got)
	}
	if got[0].Label != "major" || len(got[0].Points) != 1 || got[0].Points[0] != [2]float64{60, 0.01} {
		t.Errorf("GC series = %+v", got[0])
	}
	if got[1].Points[0][1] != 1 || got[1].Points[1][1] != 0 {
		t.Errorf("restarts are whole numbers: %+v", got[1].Points)
	}
}

// timelineMockServer answers the discovery query with names, and each range query with one
// series per leg it asks for (by the leg key in the query), or fails queries containing fail.
func timelineMockServer(t *testing.T, names []string, fail string) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		mu.Lock()
		seen = append(seen, q)
		mu.Unlock()
		if fail != "" && strings.Contains(q, fail) {
			http.Error(w, "too many outstanding requests", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/api/v1/query") {
			res := make([]queries.PromResult, 0, len(names))
			for _, n := range names {
				res = append(res, queries.PromResult{Metric: map[string]string{"__name__": n}, Value: queries.NewPromValue(0, "1")})
			}
			_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: res}})
			return
		}
		var res []queries.PromResult
		for _, part := range strings.Split(q, " or label_replace(") {
			i := strings.Index(part, `"apm_series", "`)
			if i < 0 {
				continue
			}
			key, _, _ := strings.Cut(part[i+len(`"apm_series", "`):], `"`)
			res = append(res, queries.PromResult{
				Metric: map[string]string{timelineSeriesLabel: key},
				Values: []queries.PromValue{queries.NewPromValue(1000, "2"), queries.NewPromValue(1030, "3")},
			})
		}
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "matrix", Result: res}})
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestRuntimeTimelineQueries(t *testing.T) {
	srv, seen := timelineMockServer(t, []string{"nodejs_heap_size_used_bytes", "nodejs_eventloop_delay_p99_seconds"}, "")
	a := newTimelineApp()
	client := queries.NewPrometheusClient(srv.URL, "")
	from := time.Unix(1_700_000_000, 0)
	tl := a.runtimeTimeline(context.Background(), client, "shop", "checkout", "prod", from, from.Add(time.Hour))

	if tl.Runtime != "nodejs" || tl.Step != 30 || len(tl.Incomplete) != 0 {
		t.Fatalf("timeline = runtime %q step %d incomplete %v", tl.Runtime, tl.Step, tl.Incomplete)
	}
	// One discovery query and three range queries: few metrics-store slots per page.
	if len(*seen) != 4 {
		t.Errorf("queries = %d, want 4: %v", len(*seen), *seen)
	}
	keys := map[string]bool{}
	for _, s := range tl.Series {
		keys[s.Metric] = true
	}
	for _, k := range []string{tsEventLoopP99, tsHeapUsed, tsCPUUsed, tsMemoryLimit, tsHPAMax, tsRestarts, tsOOMKills} {
		if !keys[k] {
			t.Errorf("missing series %s", k)
		}
	}
	if keys[tsEventLoopUtil] {
		t.Error("event loop utilization is not emitted, so it is not queried")
	}
	envMatcher := a.otelCfg.Labels.DeploymentEnv + `="prod"`
	for _, q := range *seen {
		if strings.Contains(q, "nodejs_") && !strings.Contains(q, `app="checkout", namespace="shop", `+envMatcher) {
			t.Errorf("runtime query without the service and environment filter: %s", q)
		}
	}
}

func TestRuntimeTimelinePartial(t *testing.T) {
	srv, _ := timelineMockServer(t, nil, "kube_horizontalpodautoscaler_info")
	a := newTimelineApp()
	from := time.Unix(1_700_000_000, 0)
	tl := a.runtimeTimeline(context.Background(), queries.NewPrometheusClient(srv.URL, ""), "shop", "checkout", "", from, from.Add(time.Hour))
	if len(tl.Incomplete) != 1 || tl.Incomplete[0] != timelineSectionInfra || !tl.uncacheable() {
		t.Errorf("incomplete = %v", tl.Incomplete)
	}
	if tl.Runtime != "" {
		t.Errorf("nothing discovered: runtime = %q", tl.Runtime)
	}
	for _, s := range tl.Series {
		if s.Metric == tsCPUUsed {
			t.Error("the failed section has no series")
		}
	}
	if tl.Series == nil {
		t.Error("series must encode as [] not null")
	}
}

func TestRuntimeTimelineWithoutClient(t *testing.T) {
	a := newTimelineApp()
	from := time.Unix(1_700_000_000, 0)
	tl := a.runtimeTimeline(context.Background(), nil, "shop", "checkout", "", from, from.Add(time.Hour))
	if tl.Series == nil || len(tl.Series) != 0 || len(tl.Incomplete) != 0 || math.Abs(float64(tl.To-tl.From)) < 3600 {
		t.Errorf("no metrics datasource: an empty timeline over the window, got %+v", tl)
	}
}

func TestRoundSignificant(t *testing.T) {
	cases := map[float64]float64{0.0001342938: 0.0001343, 536870912: 536870912, 1234.56: 1235, 2: 2, 0: 0, -0.123456: -0.1235, 123.456: 123.5}
	for in, want := range cases {
		if got := roundSignificant(in, 4); math.Abs(got-want) > 1e-12*math.Max(1, math.Abs(want)) {
			t.Errorf("roundSignificant(%v) = %v, want %v", in, got, want)
		}
	}
}

// Runtime and custom metrics are discovered over the window: discovered at `to` only, a service
// scaled to 0 showed an empty Runtime tab for the time it ran.
func TestRuntimeAndCustomMetricsAreDiscoveredOverTheWindow(t *testing.T) {
	to := time.Now()
	from := to.Add(-6 * time.Hour)
	tr := "?from=" + strconv.FormatInt(from.Unix(), 10) + "&to=" + strconv.FormatInt(to.Unix(), 10)
	for _, tc := range []struct {
		name, path, discovery string
		call                  func(*App, http.ResponseWriter, *http.Request)
	}{
		{"runtime timeline", "runtime/timeline", "count by (__name__) (last_over_time(", (*App).handleRuntimeTimeline},
		{"custom metrics", "custom-metrics", "group by (__name__) (last_over_time(", (*App).handleCustomMetrics},
	} {
		srv, captured := queryCapturingPromServer(t, nil)
		app := newTestApp(t, srv.URL, defaultCaps())
		req := httptest.NewRequest(http.MethodGet, "/services/team/svc/"+tc.path+tr, nil)
		req.SetPathValue("namespace", "team")
		req.SetPathValue("service", "svc")
		tc.call(app, httptest.NewRecorder(), req)
		srv.Close()
		found := false
		for _, q := range *captured {
			found = found || (strings.HasPrefix(q, tc.discovery) && strings.Contains(q, "[21600s]"))
		}
		if !found {
			t.Errorf("%s: no discovery over the 6h window in %v", tc.name, *captured)
		}
	}
}
