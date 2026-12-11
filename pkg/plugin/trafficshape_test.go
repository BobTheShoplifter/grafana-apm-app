package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// One hour of a busy service, as Tempo answered histogram_over_time(span:duration) and
// quantile_over_time(span:duration, .5, .95, .99) for the same spans.
var tempoHistogramFixture = []LatencyBucket{
	{1.048576, 1}, {2.097152, 210}, {4.194304, 454}, {8.388608, 1530}, {16.777216, 1246},
	{33.554432, 1669}, {67.108864, 824}, {134.217728, 380}, {268.435456, 83}, {536.870912, 35},
	{1073.741824, 21}, {2147.483648, 3}, {4294.967296, 3}, {17179.869184, 1},
}

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol*math.Max(1, math.Abs(b)) }

func TestLog2QuantileMatchesTempo(t *testing.T) {
	for _, c := range []struct{ p, wantMs float64 }{
		{0.5, 14.919109664819664}, {0.95, 97.18366645266424}, {0.99, 266.20304026175673},
	} {
		if got := log2Quantile(c.p, tempoHistogramFixture); !near(got, c.wantMs, 1e-9) {
			t.Errorf("log2Quantile(%v) = %v, want Tempo's %v", c.p, got, c.wantMs)
		}
	}
	// A quantile that lands exactly on a bucket's last sample is that bucket's bound.
	if got := log2Quantile(0.5, []LatencyBucket{{2, 5}, {4, 5}}); got != 2 {
		t.Errorf("exact bucket end = %v, want 2", got)
	}
	// The first bucket interpolates from half its bound.
	if got := log2Quantile(0.5, []LatencyBucket{{4, 2}}); !near(got, 2*math.Sqrt2, 1e-12) {
		t.Errorf("first bucket = %v, want 2√2", got)
	}
	if log2Quantile(0.5, nil) != 0 || log2Quantile(0.5, []LatencyBucket{{1, 0}}) != 0 {
		t.Error("no samples: 0")
	}
}

func TestPromHistogramQuantileMatchesPrometheus(t *testing.T) {
	// Span metrics buckets (seconds, cumulative) for the same hour, and what histogram_quantile
	// answered for them.
	b := []promBucket{
		{0.002, 163.86242359427118}, {0.004, 634.9165693674156}, {0.008, 2081.467658701202},
		{0.016, 3375.483080856705}, {0.032, 5017.166370425552}, {0.064, 5902.992638170631},
		{0.128, 6303.753285193834}, {0.256, 6393.2039859373035}, {0.512, 6425.357871793838},
		{1.02, 6450.462477945693}, {2.05, 6453.492638618276}, {4.1, 6455.501007379327},
		{math.Inf(1), 6457.508663982075},
	}
	for _, c := range []struct{ q, want float64 }{
		{0.5, 0.015092877897104166}, {0.95, 0.10099214989622327}, {0.99, 0.2556130572496502},
	} {
		if got := promHistogramQuantile(c.q, b); !near(got, c.want, 1e-9) {
			t.Errorf("q%v = %v, want %v", c.q, got, c.want)
		}
	}
	// In the +Inf bucket: the highest finite bound. Non-monotonic counts are evened out.
	if got := promHistogramQuantile(0.99, []promBucket{{1, 10}, {2, 9}, {math.Inf(1), 100}}); got != 2 {
		t.Errorf("+Inf bucket = %v, want 2", got)
	}
	if promHistogramQuantile(0.5, []promBucket{{1, 0}, {math.Inf(1), 0}}) != 0 || promHistogramQuantile(0.5, []promBucket{{1, 1}, {2, 2}}) != 0 {
		t.Error("empty or no +Inf bucket: 0")
	}
}

func TestFillLog2Gaps(t *testing.T) {
	got := fillLog2Gaps([]LatencyBucket{{1.048576, 1}, {8.388608, 3}, {16.777216, 2}})
	var les []float64
	for _, b := range got {
		les = append(les, b.LeMs)
	}
	want := []float64{1.048576, 2.097152, 4.194304, 8.388608, 16.777216}
	if len(les) != len(want) {
		t.Fatalf("buckets = %v, want %v", les, want)
	}
	for i := range want {
		if !near(les[i], want[i], 1e-9) {
			t.Fatalf("buckets = %v, want %v", les, want)
		}
	}
	if got[1].Count != 0 || got[3].Count != 3 {
		t.Errorf("gaps must be empty and the rest kept: %+v", got)
	}
}

func TestMarkPodOutliers(t *testing.T) {
	pod := func(name string, req, errs, p95 float64) TrafficPod {
		return TrafficPod{Pod: name, Requests: req, Errors: errs, P95Ms: p95}
	}
	t.Run("slow pod", func(t *testing.T) {
		pods := []TrafficPod{pod("a", 1000, 1, 100), pod("b", 1000, 1, 110), pod("c", 1000, 2, 320), pod("d", 900, 0, 95)}
		markPodOutliers(pods)
		if len(pods[2].Outliers) != 1 || pods[2].Outliers[0] != "latency" || !strings.Contains(pods[2].Why[0], "3.2×") {
			t.Errorf("c is slow: %+v", pods[2])
		}
		for _, i := range []int{0, 1, 3} {
			if len(pods[i].Outliers) > 0 {
				t.Errorf("%s flagged: %+v", pods[i].Pod, pods[i])
			}
		}
	})
	t.Run("erroring pod", func(t *testing.T) {
		pods := []TrafficPod{pod("a", 2000, 2, 50), pod("b", 2000, 120, 52)}
		markPodOutliers(pods)
		if len(pods[1].Outliers) != 1 || pods[1].Outliers[0] != "errors" || !strings.Contains(pods[1].Why[0], "on the other pod") {
			t.Errorf("b errs: %+v", pods[1])
		}
		if len(pods[0].Outliers) > 0 {
			t.Errorf("a flagged: %+v", pods[0])
		}
	})
	t.Run("noise is not an outlier", func(t *testing.T) {
		pods := []TrafficPod{
			pod("small", 40, 10, 900), // too few requests to judge
			pod("a", 500, 3, 2),       // 2ms vs 1ms: twice, but 1ms apart
			pod("b", 500, 0, 1),
			pod("c", 500, 4, 1.2), // 4 errors: below the minimum
		}
		markPodOutliers(pods)
		for _, p := range pods {
			if len(p.Outliers) > 0 {
				t.Errorf("%s flagged: %+v", p.Pod, p)
			}
		}
	})
	t.Run("a small difference on few requests is chance", func(t *testing.T) {
		pods := []TrafficPod{pod("a", 120, 6, 10), pod("b", 120, 2, 10)}
		markPodOutliers(pods)
		if len(pods[0].Outliers) > 0 {
			t.Errorf("6/120 vs 2/120 flagged: %+v", pods[0])
		}
	})
	t.Run("one pod alone is not compared", func(t *testing.T) {
		pods := []TrafficPod{pod("a", 5000, 500, 900)}
		markPodOutliers(pods)
		if len(pods[0].Outliers) > 0 {
			t.Error("a single pod has nothing to stand out from")
		}
	})
}

// histBucket is one bucket of a pod's instant histogram over the window.
func histBucket(pod, version, status string, b LatencyBucket) tmSeries {
	return tmSeries{
		Labels: map[string]string{podAttr: pod, versionAttr: version, statusAttr: status, "__bucket": strconv.FormatFloat(b.LeMs/1000, 'f', -1, 64)},
		Value:  b.Count,
	}
}

// podCounts is a pod's range count: its requests per step, stamped at each step's end.
func podCounts(pod, version string, points ...tmPoint) tmSeries {
	return tmSeries{Labels: map[string]string{podAttr: pod, versionAttr: version}, Points: points}
}

func TestAssembleTrafficShape(t *testing.T) {
	from := time.UnixMilli(0)
	to := from.Add(time.Hour)
	step := time.Minute
	m := int64(60000)
	// Two healthy pods and one slow pod that started half-way through the window: their
	// histograms over the window, and their requests per step the way Tempo's range answer
	// comes, the sample at T counting (T-step, T].
	r := map[string][]tmSeries{
		"podHist": {
			histBucket("api-1", "1.0", "unset", LatencyBucket{8.388608, 900}),
			histBucket("api-1", "1.0", "unset", LatencyBucket{16.777216, 100}),
			histBucket("api-2", "1.0", "unset", LatencyBucket{8.388608, 500}),
			histBucket("api-2", "1.0", "ok", LatencyBucket{8.388608, 380}),
			histBucket("api-2", "1.0", "unset", LatencyBucket{16.777216, 120}),
			histBucket("api-3", "1.1", "unset", LatencyBucket{8.388608, 100}),
			histBucket("api-3", "1.1", "unset", LatencyBucket{67.108864, 170}),
			histBucket("api-3", "1.1", "error", LatencyBucket{67.108864, 30}),
		},
		"podSteps": {
			podCounts("api-1", "1.0", tmPoint{TimeMs: m, Value: 500}, tmPoint{TimeMs: 60 * m, Value: 500}),
			// The sample at the window's start counts the minute before it: not this window's.
			podCounts("api-2", "1.0", tmPoint{TimeMs: 0, Value: 40}, tmPoint{TimeMs: m, Value: 600}, tmPoint{TimeMs: 31 * m, Value: 400}),
			podCounts("api-3", "1.1", tmPoint{TimeMs: 31 * m, Value: 100}, tmPoint{TimeMs: 60 * m, Value: 200}),
			// A pod gone before the window is not one of its pods.
			podCounts("api-0", "0.9", tmPoint{TimeMs: 0, Value: 70}),
		},
	}
	resp := assembleTrafficShape(r, nil, from, to, step)
	if resp.Mode != "traceql" || len(resp.Incomplete) != 0 || resp.BucketMs != 60000 {
		t.Fatalf("resp = %+v", resp)
	}
	if len(resp.Pods) != 3 || resp.Pods[0].Pod != "api-3" {
		t.Fatalf("outlier first: %+v", resp.Pods)
	}
	slow := resp.Pods[0]
	if strings.Join(slow.Outliers, ",") != "latency,errors" || slow.Version != "1.1" || !slow.Active {
		t.Errorf("api-3 = %+v", slow)
	}
	// 300 requests over the 30 minutes it served: from the start of its first bucket to the
	// end of its last.
	if !near(slow.Rate, 300.0/(30*60), 1e-9) || !near(slow.ErrorRate, 10, 1e-9) {
		t.Errorf("api-3 rate %v, error rate %v", slow.Rate, slow.ErrorRate)
	}
	if resp.Pods[1].Pod != "api-1" || resp.Pods[2].Active {
		t.Errorf("then busiest first, api-2 gone: %+v", resp.Pods[1:])
	}
	if !near(resp.Pods[1].Rate, 1000.0/3600, 1e-9) || len(resp.Pods[1].Buckets) != 3 {
		t.Errorf("api-1 = %+v", resp.Pods[1])
	}
	// The pods' requests are the window's: not the range answer's, which counts a step more.
	api2 := resp.Pods[2]
	if api2.Requests != 1000 || api2.FirstSeen != m || api2.Buckets[0] != 600 {
		t.Errorf("api-2 = %+v", api2)
	}
	// The distribution sums the pods, fills the empty power of two, and its percentiles are
	// log2Quantile over the pods' buckets together.
	d := resp.Latency
	if d.Total != 2300 || len(d.Buckets) != 4 || d.Buckets[2].Count != 0 {
		t.Errorf("distribution = %+v", d)
	}
	all := []LatencyBucket{{8.388608, 1880}, {16.777216, 220}, {67.108864, 200}}
	if !near(d.P95Ms, log2Quantile(0.95, all), 1e-12) || !near(d.P50Ms, log2Quantile(0.5, all), 1e-12) {
		t.Errorf("p50 %v p95 %v", d.P50Ms, d.P95Ms)
	}
}

func TestAssembleTrafficShapeWithGaps(t *testing.T) {
	from := time.Unix(0, 0)
	to := from.Add(time.Hour)
	// Spans without a pod name: one pod "", seen in one step.
	r := map[string][]tmSeries{
		"podHist":  {histBucket("", "", "unset", LatencyBucket{2.097152, 5})},
		"podSteps": {podCounts("", "", tmPoint{TimeMs: 60000, Value: 5})},
	}
	resp := assembleTrafficShape(r, nil, from, to, time.Minute)
	if len(resp.Pods) != 1 || resp.Pods[0].Pod != "" || !near(resp.Pods[0].Rate, 5.0/60, 1e-9) {
		t.Errorf("pods = %+v", resp.Pods)
	}
	if resp.uncacheable() {
		t.Error("a complete answer is cacheable")
	}
	failed := assembleTrafficShape(map[string][]tmSeries{}, []string{"podHist"}, from, to, time.Minute)
	if strings.Join(failed.Incomplete, "|") != "pods and latency distribution" || !failed.uncacheable() {
		t.Errorf("incomplete = %v", failed.Incomplete)
	}
	// Without the steps the pods keep the window's numbers and say what is missing.
	noSteps := assembleTrafficShape(map[string][]tmSeries{"podHist": r["podHist"]}, []string{"podSteps"}, from, to, time.Minute)
	if strings.Join(noSteps.Incomplete, "|") != "pods over time" || len(noSteps.Pods) != 1 || noSteps.Pods[0].Requests != 5 || noSteps.Latency.Total != 5 {
		t.Errorf("without the steps: %+v", noSteps)
	}
	if !strings.Contains(formatTrafficShape(resp), "no pod name") {
		t.Error("spans without a pod name must say so")
	}
}

func TestWindowPoints(t *testing.T) {
	// A window from 03:13:00 to 04:01:45 in minute steps: Tempo answers 03:13 to 04:02, the
	// sample at T counting (T-1m, T]. 03:13 is the minute before the window.
	m := int64(60000)
	from := time.UnixMilli(193 * m)
	to := from.Add(48*time.Minute + 45*time.Second)
	in := []tmSeries{podCounts("a", "1", tmPoint{TimeMs: 193 * m, Value: 16}, tmPoint{TimeMs: 194 * m, Value: 16},
		tmPoint{TimeMs: 242 * m, Value: 12}, tmPoint{TimeMs: 243 * m, Value: 20})}
	got := windowPoints(in, from, to, time.Minute)
	if len(got) != 1 || len(got[0].Points) != 2 || got[0].Points[0].TimeMs != 194*m || got[0].Points[1].TimeMs != 242*m {
		t.Errorf("kept %+v", got)
	}
	if got[0].Labels[podAttr] != "a" || len(in[0].Points) != 4 {
		t.Error("labels kept, input untouched")
	}
}

func testTrafficApp() *App {
	a := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache()}
	a.otelCfg.Labels.ServiceName = "service"
	a.otelCfg.Labels.DeploymentEnv = "deployment_environment"
	return a
}

func TestSpanMetricsFilterAndWeekQueries(t *testing.T) {
	a := testTrafficApp()
	f, ok := a.spanMetricsFilter(trafficScope{namespace: "shop", service: "checkout", env: "prod"})
	if !ok || f != `service="checkout", service_namespace="shop", span_kind=~"SPAN_KIND_SERVER|SPAN_KIND_CONSUMER", deployment_environment="prod"` {
		t.Errorf("service filter = %s", f)
	}
	f, ok = a.spanMetricsFilter(trafficScope{service: "checkout", endpoint: `GET /a "b"`, kind: "consumer"})
	if !ok || f != `service="checkout", span_name="GET /a \"b\"", span_kind="SPAN_KIND_CONSUMER"` {
		t.Errorf("endpoint filter = %s", f)
	}
	if _, ok := a.spanMetricsFilter(trafficScope{service: `x"}`}); ok {
		t.Error("an unsafe service name must not reach PromQL")
	}

	step, n := weekSlicing(time.Hour)
	if step != 5*time.Minute || n != 12 {
		t.Errorf("slices of an hour = %v × %d", step, n)
	}
	if step, n := weekSlicing(5 * time.Minute); step != time.Minute || n != 5 {
		t.Errorf("slices of 5m = %v × %d", step, n)
	}
	calls, latency := weekQueries("calls_total", "latency_bucket", `service="a"`, "status_code", "le", time.Hour, step)
	if calls != `label_replace(sum by (status_code) (increase(calls_total{service="a"}[300s])), "apm_week", "this", "", "") or label_replace(sum by (status_code) (increase(calls_total{service="a"}[300s] offset 7d)), "apm_week", "last", "", "")` {
		t.Errorf("calls = %s", calls)
	}
	if !strings.Contains(latency, `sum by (le) (increase(latency_bucket{service="a"}[3600s] offset 7d))`) {
		t.Errorf("latency = %s", latency)
	}
}

func tsPromResult(metric map[string]string, v string) queries.PromResult {
	return queries.PromResult{Metric: metric, Value: queries.NewPromValue(0, v)}
}

// promRange is a range result with one value per slice start..start+len(values)-1 (minutes).
func promRange(metric map[string]string, start int, values ...string) queries.PromResult {
	r := queries.PromResult{Metric: metric}
	for i, v := range values {
		r.Values = append(r.Values, queries.NewPromValue(float64((start+i)*60), v))
	}
	return r
}

func TestParseWeekOverWeek(t *testing.T) {
	this := func(status string) map[string]string {
		return map[string]string{weekLabel: "this", "status_code": status}
	}
	last := func(status string) map[string]string {
		return map[string]string{weekLabel: "last", "status_code": status}
	}
	calls := []queries.PromResult{
		promRange(this("STATUS_CODE_UNSET"), 0, "300", "300", "300"),
		promRange(this("STATUS_CODE_ERROR"), 0, "50", "0", "50"),
		promRange(last("STATUS_CODE_UNSET"), 0, "700", "700", "600"),
	}
	latency := []queries.PromResult{
		tsPromResult(map[string]string{weekLabel: "this", "le": "0.1"}, "500"),
		tsPromResult(map[string]string{weekLabel: "this", "le": "+Inf"}, "1000"),
		tsPromResult(map[string]string{weekLabel: "last", "le": "0.1"}, "2000"),
		tsPromResult(map[string]string{weekLabel: "last", "le": "+Inf"}, "2000"),
	}
	w := parseWeekOverWeek(calls, latency, "status_code", "STATUS_CODE_ERROR", "le", 1000, 100, 3)
	if w.ThisWeek.Requests != 1000 || w.ThisWeek.Errors != 100 || w.ThisWeek.ErrorRate != 10 || w.ThisWeek.Rate != 10 || w.ThisWeek.Coverage != 1 {
		t.Errorf("this week = %+v", w.ThisWeek)
	}
	if w.LastWeek.Requests != 2000 || w.LastWeek.ErrorRate != 0 || !near(w.LastWeek.P50Ms, 50, 1e-9) || !near(w.ThisWeek.P50Ms, 100, 1e-9) {
		t.Errorf("last week = %+v, this p50 %v", w.LastWeek, w.ThisWeek.P50Ms)
	}
	if w.Partial {
		t.Error("both weeks fully covered")
	}
	text := formatTrafficShape(TrafficShapeResponse{Mode: "unavailable", Week: &w})
	if !strings.Contains(text, "requests 1000 vs 2000 (-50%)") || !strings.Contains(text, "error rate 10.00% vs 0.00%") {
		t.Errorf("text = %s", text)
	}

	// Span metrics that start late in last week's window: the totals do not compare.
	calls = []queries.PromResult{
		promRange(this("STATUS_CODE_UNSET"), 0, "300", "300", "300", "300"),
		promRange(last("STATUS_CODE_UNSET"), 3, "900"),
	}
	w = parseWeekOverWeek(calls, nil, "status_code", "STATUS_CODE_ERROR", "le", 1000, 240, 4)
	if !w.Partial || w.LastWeek.Coverage != 0.25 || !strings.Contains(w.Note, "25% of that window last week") {
		t.Errorf("partial week = %+v", w)
	}
	text = formatTrafficShape(TrafficShapeResponse{Mode: "unavailable", Week: &w})
	if !strings.Contains(text, "not compared") || strings.Contains(text, "vs") {
		t.Errorf("a partial week must not be compared: %s", text)
	}
	// A quiet endpoint with gaps in both weeks still compares.
	calls = []queries.PromResult{
		promRange(this("STATUS_CODE_UNSET"), 0, "3", "3"),
		promRange(last("STATUS_CODE_UNSET"), 1, "4"),
	}
	if w := parseWeekOverWeek(calls, nil, "status_code", "STATUS_CODE_ERROR", "le", 1000, 240, 4); w.Partial {
		t.Errorf("50%% vs 25%% coverage is quiet, not missing: %+v", w)
	}
}

// fakeProm answers the week queries.
type fakeProm struct {
	mu      sync.Mutex
	queries []string
	at      []time.Time
	err     error
}

func (f *fakeProm) record(q string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	f.at = append(f.at, at)
}

func (f *fakeProm) InstantQuery(_ context.Context, q string, at time.Time) ([]queries.PromResult, error) {
	f.record(q, at)
	return nil, f.err
}

func (f *fakeProm) RangeQuery(_ context.Context, q string, start, end time.Time, step time.Duration) ([]queries.PromResult, error) {
	f.record(q, end)
	if f.err != nil {
		return nil, f.err
	}
	n := int(end.Sub(start)/step) + 1
	this := make([]string, n)
	last := make([]string, n)
	for i := range this {
		this[i], last[i] = "20", "10"
	}
	return []queries.PromResult{
		promRange(map[string]string{weekLabel: "this", "status_code": "STATUS_CODE_UNSET"}, 0, this...),
		promRange(map[string]string{weekLabel: "last", "status_code": "STATUS_CODE_UNSET"}, 0, last...),
	}, nil
}

// tsFakeTempo answers the traffic-shape queries by what they compute: the histogram as an
// instant query, the requests per pod as a range one (a sample at the window's end).
func tsFakeTempo(t *testing.T, fail string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		instant := r.URL.Path == "/api/metrics/query"
		label := func(k, v string) map[string]any {
			return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
		}
		dbl := func(k string, v float64) map[string]any {
			return map[string]any{"key": k, "value": map[string]any{"doubleValue": v}}
		}
		var series []map[string]any
		switch {
		case fail != "" && strings.Contains(q, fail):
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		case instant && strings.Contains(q, "histogram_over_time") && strings.Contains(q, "by (resource.k8s.pod.name, resource.service.version, status)"):
			for _, pod := range []string{"web-a", "web-b"} {
				ok := 150.0
				if pod == "web-b" {
					ok = 147
					series = append(series, map[string]any{
						"labels": []any{label(podAttr, pod), label(versionAttr, "v2"), label(statusAttr, "error"), dbl("__bucket", 0.016777216)},
						"value":  3,
					})
				}
				series = append(series, map[string]any{
					"labels": []any{label(podAttr, pod), label(versionAttr, "v2"), label(statusAttr, "unset"), dbl("__bucket", 0.016777216)},
					"value":  ok,
				})
			}
		case !instant && strings.Contains(q, "count_over_time() by (resource.k8s.pod.name, resource.service.version)"):
			end := r.URL.Query().Get("end") + "000"
			for _, pod := range []string{"web-a", "web-b"} {
				series = append(series, map[string]any{
					"labels":  []any{label(podAttr, pod), label(versionAttr, "v2")},
					"samples": []any{map[string]any{"timestampMs": end, "value": 150}},
				})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"series": series})
	}))
}

// gridTempo is Tempo 2.10 over one request span every 10 seconds (20ms, pod web-1, version
// v1), every third of them failed: an instant query counts the spans in (start, end]; a range
// query answers on its step grid, from the step at or before start to the first at or after
// end, the sample at T counting (T-step, T]. It answers the summary's request count, the
// versions' counts, the traffic shape's queries and the error tracking's window query;
// everything else is empty.
func gridTempo(t *testing.T) *tempoAPI {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := r.URL.Query()
		q := v.Get("q")
		start, _ := strconv.ParseInt(v.Get("start"), 10, 64)
		end, _ := strconv.ParseInt(v.Get("end"), 10, 64)
		every := int64(10)
		spans := func(a, b int64) float64 { // spans in (a, b], unix seconds
			return float64(floorDiv(b, every) - floorDiv(a, every))
		}
		labels := []any{}
		add := func(k, val string) {
			labels = append(labels, map[string]any{"key": k, "value": map[string]any{"stringValue": val}})
		}
		switch {
		case strings.Contains(q, "status=error} | count_over_time() by (span:kind, span:name"):
			every = 30
			add("kind", "server")
			add("name", "GET /x")
			add(versionAttr, "v1")
		case strings.Contains(q, "} | count_over_time() by ("+versionAttr+")") && !strings.Contains(q, "status=error"):
			add(versionAttr, "v1")
		case strings.HasSuffix(q, "} | count_over_time()") && !strings.Contains(q, "status=error"):
		case strings.Contains(q, "histogram_over_time(span:duration) by ("+podAttr):
			add(podAttr, "web-1")
			add(versionAttr, "v1")
			add(statusAttr, "unset")
			add("__bucket", "0.033554432")
		case strings.Contains(q, "count_over_time() by ("+podAttr):
			add(podAttr, "web-1")
			add(versionAttr, "v1")
		default:
			_, _ = w.Write([]byte(`{"series":[]}`))
			return
		}
		one := map[string]any{"labels": labels}
		if r.URL.Path == "/api/metrics/query" {
			one["value"] = spans(start, end)
		} else {
			d, _ := time.ParseDuration(v.Get("step"))
			step := int64(d.Seconds())
			var samples []any
			for at := floorDiv(start, step) * step; at < end+step; at += step {
				samples = append(samples, map[string]any{"timestampMs": strconv.FormatInt(at*1000, 10), "value": spans(at-step, at)})
			}
			one["samples"] = samples
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"series": []any{one}})
	}))
	t.Cleanup(srv.Close)
	return &tempoAPI{base: srv.URL, client: srv.Client()}
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// The traffic shape counts the window the summary counts: the latency distribution's total and
// the pods' requests are the summary's "Total in window", whatever the window's alignment to
// Tempo's step grid. Summed from a range answer they counted the step before the window and
// the rest of its last step too.
func TestTrafficShapeCountsTheSummarysWindow(t *testing.T) {
	a := testTrafficApp()
	api := gridTempo(t)
	sel := a.serviceSelectors("", "web")
	for _, c := range []struct {
		name     string
		from, to time.Time
	}{
		{"03:13:00 to 04:01:45", time.Unix(1796958780, 0), time.Unix(1796961705, 0)},
		{"on the minute", time.Unix(1796958780, 0), time.Unix(1796962380, 0)},
		{"off the minute at both ends", time.Unix(1796958795, 0), time.Unix(1796962352, 0)},
		{"three hours", time.Unix(1796958780, 0), time.Unix(1796969605, 0)},
	} {
		t.Run(c.name, func(t *testing.T) {
			summary := a.requestDetail(context.Background(), api, sel, "web", "service", detailScope{service: true}, c.from, c.to, log.DefaultLogger)
			want := summary.Summary.Requests
			if want != math.Floor(c.to.Sub(c.from).Seconds()/10) && want != math.Ceil(c.to.Sub(c.from).Seconds()/10) {
				t.Fatalf("summary counts %v requests", want)
			}
			shape := a.queryTrafficShape(context.Background(), api, nil, queries.Capabilities{}, trafficScope{service: "web"}, c.from, c.to, log.DefaultLogger)
			if shape.Latency.Total != want {
				t.Errorf("latency distribution counts %v requests, the summary %v", shape.Latency.Total, want)
			}
			if len(shape.Pods) != 1 || shape.Pods[0].Requests != want || shape.Pods[0].Version != "v1" || !shape.Pods[0].Active {
				t.Errorf("pods = %+v, want the summary's %v requests", shape.Pods, want)
			}
		})
	}
}

func TestQueryTrafficShape(t *testing.T) {
	a := testTrafficApp()
	caps := queries.Capabilities{SpanMetrics: queries.SpanMetricsCapability{
		Detected: true, CallsMetric: "traces_spanmetrics_calls_total", DurationMetric: "traces_spanmetrics_latency_bucket", DurationUnit: "s",
	}}
	from := time.Unix(1_700_000_000, 0)
	to := from.Add(30 * time.Minute)
	prom := &fakeProm{}
	srv := tsFakeTempo(t, "")
	defer srv.Close()
	api := &tempoAPI{base: srv.URL, client: srv.Client()}
	scope := trafficScope{namespace: "shop", service: "web", endpoint: "GET /", kind: "server"}
	resp := a.queryTrafficShape(context.Background(), api, prom, caps, scope, from, to, log.DefaultLogger)
	if resp.Mode != "traceql" || len(resp.Pods) != 2 || resp.Latency.Total != 300 || resp.Pods[0].Version != "v2" {
		t.Fatalf("resp = %+v", resp)
	}
	var webB TrafficPod
	for _, p := range resp.Pods {
		if p.Pod == "web-b" {
			webB = p
		}
	}
	if webB.Requests != 150 || webB.Errors != 3 || len(webB.Buckets) != 1 {
		t.Errorf("web-b = %+v", webB)
	}
	if resp.Week == nil || resp.Week.ThisWeek.Requests != 300 || resp.Week.LastWeek.Requests != 150 || resp.Week.Partial || len(prom.queries) != 2 {
		t.Errorf("week = %+v, queries %v", resp.Week, prom.queries)
	}
	if !strings.Contains(prom.queries[0]+prom.queries[1], `span_name="GET /"`) || !prom.at[0].Equal(to) || !prom.at[1].Equal(to) {
		t.Errorf("week queries must be scoped to the endpoint and end with the window: %v %v", prom.queries, prom.at)
	}

	// The metrics store failing leaves the week out, says so, and keeps the answer out of the cache.
	resp = a.queryTrafficShape(context.Background(), api, &fakeProm{err: errors.New("down")}, caps, scope, from, to, log.DefaultLogger)
	if resp.Week == nil || !resp.Week.Failed || !resp.uncacheable() || resp.Incomplete[len(resp.Incomplete)-1] != "last week" {
		t.Errorf("failed week = %+v, incomplete %v", resp.Week, resp.Incomplete)
	}
	if strings.Contains(formatTrafficShape(resp), "week earlier") {
		t.Error("an unknown week must not be described")
	}

	// No span metrics: no week at all, nothing incomplete.
	resp = a.queryTrafficShape(context.Background(), api, nil, queries.Capabilities{}, scope, from, to, log.DefaultLogger)
	if resp.Week != nil || resp.uncacheable() {
		t.Errorf("no metrics store: %+v", resp)
	}

	failing := tsFakeTempo(t, "histogram_over_time")
	defer failing.Close()
	resp = a.queryTrafficShape(context.Background(), &tempoAPI{base: failing.URL, client: failing.Client()}, nil, caps, scope, from, to, log.DefaultLogger)
	if len(resp.Pods) != 0 || resp.Incomplete[0] != "pods and latency distribution" {
		t.Errorf("without the histogram: %+v", resp)
	}
}

func TestFormatTrafficShapeAndPlacement(t *testing.T) {
	r := TrafficShapeResponse{
		Mode: "traceql",
		Pods: []TrafficPod{
			{Pod: "web-b", Requests: 1000, Rate: 0.5, P95Ms: 400, Active: true, Why: []string{"p95 400ms is 4.0× the other pod's 100ms"}, Outliers: []string{"latency"}},
			{Pod: "web-a", Requests: 1000, Rate: 0.5, P95Ms: 100, LastSeen: 60000},
		},
		Latency: LatencyDistribution{Total: 2000, Buckets: []LatencyBucket{{LeMs: 128, Count: 1500}, {LeMs: 256, Count: 0}, {LeMs: 512, Count: 500}}},
	}
	text := formatTrafficShape(r)
	for _, want := range []string{"PODS THAT STAND OUT: web-b (p95 400ms is 4.0×", "- web-b [active]: 1000 requests", "web-a [gone, last request 1970-01-01T00:01:00Z]", "≤128.0ms 1500; ≤512.0ms 500;"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "≤256.0ms") {
		t.Error("empty buckets are left out of the text")
	}
	detail := "Service web, from every span.\nRequests 2000.\n\nEndpoints:\n- GET /\n"
	got := withTrafficShape(detail, "SHAPE\n")
	if !strings.HasPrefix(got, "Service web, from every span.\nRequests 2000.\n\nSHAPE\n\nEndpoints:") {
		t.Errorf("shape goes after the headline:\n%s", got)
	}
	if withTrafficShape(detail, "") != detail {
		t.Error("nothing to add: unchanged")
	}
	if change(110, 100) != "+10%" || change(0, 0) != "no change" || change(5, 0) != "none before" {
		t.Error("change wording")
	}
}

func TestTrafficShapeToolsCarryTheNote(t *testing.T) {
	tools := investigationTools()
	for _, name := range []string{"service_overview", "endpoint_detail"} {
		if !strings.HasSuffix(tools[name].description, trafficShapeToolNote) {
			t.Errorf("%s does not mention the pods and the week comparison", name)
		}
	}
}
