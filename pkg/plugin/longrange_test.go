package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// cumulative turns per-bucket counts into Prometheus's cumulative buckets, +Inf last.
func cumulative(per []LatencyBucket, beyond float64) []promBucket {
	out := make([]promBucket, 0, len(per)+1)
	var n float64
	for _, b := range per {
		n += b.Count
		out = append(out, promBucket{le: b.LeMs, count: n})
	}
	return append(out, promBucket{le: math.Inf(1), count: n + beyond})
}

func TestSpanMetricQuantileMatchesTempo(t *testing.T) {
	// Tempo's own answers for the fixture (trafficshape_test.go), from cumulative buckets.
	for _, c := range []struct{ p, wantMs float64 }{
		{0.5, 14.919109664819664}, {0.95, 97.18366645266424}, {0.99, 266.20304026175673},
	} {
		got, capped := spanMetricQuantile(c.p, cumulative(tempoHistogramFixture, 0))
		if capped || !near(got, c.wantMs, 1e-9) {
			t.Errorf("p%v = %v (capped %v), want Tempo's %v", c.p, got, capped, c.wantMs)
		}
	}
}

func TestSpanMetricQuantileKnownValues(t *testing.T) {
	ms := func(v float64) float64 { return v * 1000 }
	// Span metrics' classic buckets, in seconds: 10 requests in (2ms, 4ms], 10 in (4ms, 8ms].
	b := []promBucket{{0.002, 0}, {0.004, 10}, {0.008, 20}, {0.016, 20}, {math.Inf(1), 20}}
	for _, c := range []struct{ p, wantMs float64 }{
		// The 10th sample is the last of the 4ms bucket: its bound.
		{0.5, 4},
		// The 19th sample, 9/10 into (4, 8]: 4·2^0.9.
		{0.95, 4 * math.Pow(2, 0.9)},
		// The 20th: the 8ms bound, not the empty 16ms bucket after it.
		{0.99, 8},
	} {
		got, capped := spanMetricQuantile(c.p, b)
		if capped || !near(ms(got), c.wantMs, 1e-9) {
			t.Errorf("p%v = %vms (capped %v), want %vms", c.p, ms(got), capped, c.wantMs)
		}
	}
	// Few samples: the rank rounds up (p50 of 3 is the 2nd sample), 2/3 into (8, 16].
	got, _ := spanMetricQuantile(0.5, []promBucket{{0.008, 0}, {0.016, 3}, {math.Inf(1), 3}})
	if want := 8 * math.Pow(2, 2.0/3); !near(ms(got), want, 1e-9) {
		t.Errorf("p50 of 3 = %vms, want %vms", ms(got), want)
	}
	// Empty buckets keep their bounds: the 6th of 8 samples is half-way into (64, 128], not
	// into (8, 128] as when only the buckets with samples are known.
	got, _ = spanMetricQuantile(0.75, []promBucket{{0.008, 4}, {0.016, 4}, {0.032, 4}, {0.064, 4}, {0.128, 8}, {math.Inf(1), 8}})
	if want := 64 * math.Sqrt2; !near(ms(got), want, 1e-9) {
		t.Errorf("p75 across empty buckets = %vms, want %vms", ms(got), want)
	}
	// The first bucket interpolates from half its bound, as Tempo assumes.
	got, _ = spanMetricQuantile(0.5, []promBucket{{0.002, 4}, {math.Inf(1), 4}})
	if want := 2 / math.Sqrt2; !near(ms(got), want, 1e-9) {
		t.Errorf("first bucket p50 = %vms, want %vms", ms(got), want)
	}
	// Past the highest finite bucket: that bound, flagged.
	got, capped := spanMetricQuantile(0.99, []promBucket{{2.05, 50}, {4.1, 98}, {math.Inf(1), 100}})
	if got != 4.1 || !capped {
		t.Errorf("p99 beyond the top bucket = %v (capped %v), want 4.1 capped", got, capped)
	}
	if got, capped := spanMetricQuantile(0.5, []promBucket{{2.05, 50}, {4.1, 98}, {math.Inf(1), 100}}); capped || got != 2.05 {
		t.Errorf("p50 = %v (capped %v), want 2.05", got, capped)
	}
	// increase() noise: a bucket dipping below the one before it, and fractional counts.
	got, _ = spanMetricQuantile(0.5, []promBucket{{0.004, 10.2}, {0.008, 10.1999}, {0.016, 20.4}, {math.Inf(1), 20.4}})
	if got < 0.004 || got > 0.016 || math.IsNaN(got) {
		t.Errorf("noisy p50 = %v", got)
	}
	if got, _ := spanMetricQuantile(1, []promBucket{{0.004, 10.3}, {0.008, 20.7}, {math.Inf(1), 20.7}}); got != 0.008 {
		t.Errorf("p100 of fractional counts = %v, want the last bound", got)
	}
	if got, capped := spanMetricQuantile(0.5, nil); got != 0 || capped {
		t.Error("no buckets: 0")
	}
	if got, _ := spanMetricQuantile(0.5, []promBucket{{0.004, 0}, {math.Inf(1), 0}}); got != 0 {
		t.Error("no samples: 0")
	}
}

func TestPlanSpanMetrics(t *testing.T) {
	to := time.Date(2026, 12, 7, 14, 42, 37, 0, time.UTC)

	p := planSpanMetrics(to.Add(-12*time.Hour), to, false)
	if p.step != time.Hour {
		t.Fatalf("12h step = %v", p.step)
	}
	if !p.first.Equal(time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)) || !p.last.Equal(time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)) {
		t.Errorf("range = %v .. %v", p.first.UTC(), p.last.UTC())
	}
	if p.fullSteps() != 11 {
		t.Errorf("full steps = %d", p.fullSteps())
	}
	if len(p.parts) != 2 || p.parts[0].key != "head" || p.parts[0].dur != 17*time.Minute+23*time.Second ||
		!p.parts[0].end.Equal(time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)) ||
		p.parts[1].key != "tail" || p.parts[1].dur != 42*time.Minute+37*time.Second || !p.parts[1].end.Equal(to) {
		t.Errorf("parts = %+v", p.parts)
	}
	// The parts and whole steps cover the window exactly.
	covered := time.Duration(p.fullSteps()) * p.step
	for _, part := range p.parts {
		covered += part.dur
	}
	if covered != 12*time.Hour {
		t.Errorf("covered %v", covered)
	}

	// Longer windows: whole hours that divide a day, at most 60 points.
	p = planSpanMetrics(to.Add(-14*24*time.Hour), to, false)
	if p.step != 6*time.Hour || p.first.Unix()%21600 != 0 || p.last.Unix()%21600 != 0 || p.fullSteps() != 55 {
		t.Errorf("14d plan = %+v (%d steps)", p, p.fullSteps())
	}

	// Aligned ends need no parts; a part under a minute is left out.
	aligned := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	if p = planSpanMetrics(aligned.Add(-8*time.Hour), aligned, false); len(p.parts) != 0 || p.fullSteps() != 8 {
		t.Errorf("aligned plan = %+v", p)
	}
	if p = planSpanMetrics(aligned.Add(-8*time.Hour), aligned.Add(30*time.Second), false); len(p.parts) != 0 {
		t.Errorf("a 30s tail should be left out: %+v", p.parts)
	}
	if p.anchored {
		t.Error("a plain plan is not anchored")
	}
}

func TestPlanSpanMetricsAnchoredShortWindow(t *testing.T) {
	to := time.Date(2026, 12, 7, 14, 42, 37, 0, time.UTC)
	p := planSpanMetrics(to.Add(-time.Hour), to, true)
	if !p.anchored || p.step != time.Minute {
		t.Fatalf("1h anchored plan: step %v anchored %v", p.step, p.anchored)
	}
	// Points 13:44 .. 14:42 (each counts the minute before it); the 23s head and 37s tail are
	// under a minute.
	if !p.first.Equal(time.Date(2026, 12, 7, 13, 44, 0, 0, time.UTC)) || !p.last.Equal(time.Date(2026, 12, 7, 14, 42, 0, 0, time.UTC)) ||
		p.fullSteps() != 59 || len(p.parts) != 0 {
		t.Errorf("plan = %v .. %v, %d steps, parts %+v", p.first.UTC(), p.last.UTC(), p.fullSteps(), p.parts)
	}
	if got := p.coveredSeconds(); got != 59*60 {
		t.Errorf("covered %v s, want the 59 whole minutes", got)
	}
	// Six hours: 6-minute steps, still on day boundaries.
	if p = planSpanMetrics(to.Add(-6*time.Hour), to, true); p.step != 6*time.Minute || p.first.Unix()%360 != 0 {
		t.Errorf("6h anchored plan = %+v", p)
	}
	// The labels batch reads the window's own steps when they are an hour or finer, whole
	// hours otherwise.
	if l := labelsPlan(planSpanMetrics(to.Add(-time.Hour), to, true)); l.step != time.Minute || !l.anchored {
		t.Errorf("1h labels plan = %+v", l)
	}
	if l := labelsPlan(planSpanMetrics(to.Add(-7*24*time.Hour), to, true)); l.step != time.Hour || !l.anchored || l.fullSteps() < 160 {
		t.Errorf("7d labels plan = %+v", l)
	}
}

func TestSpanMetricsWindow(t *testing.T) {
	to := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	plain := queries.Capabilities{SpanMetrics: queries.SpanMetricsCapability{Detected: true, CallsMetric: "calls", DurationMetric: "dur"}}
	anchored := plain
	anchored.SpanMetrics.Anchored = true
	for _, c := range []struct {
		caps   queries.Capabilities
		window time.Duration
		want   bool
	}{
		{plain, time.Hour, false},
		{plain, 7 * time.Hour, true},
		{anchored, time.Hour, true},
		{anchored, 5 * time.Minute, true},
		{anchored, 4 * time.Minute, false},
		{queries.Capabilities{SpanMetrics: queries.SpanMetricsCapability{Anchored: true}}, time.Hour, false},
	} {
		if got := spanMetricsWindow(c.caps, to.Add(-c.window), to); got != c.want {
			t.Errorf("anchored=%v %v: %v, want %v", c.caps.SpanMetrics.Anchored, c.window, got, c.want)
		}
	}
}

func TestSpanMetricsEnd(t *testing.T) {
	now := time.Date(2026, 12, 7, 14, 0, 52, 0, time.UTC)
	from := now.Add(-time.Hour)
	// 30s before now, cut to whole 15 seconds.
	if got := spanMetricsEnd(from, now, now); !got.Equal(time.Date(2026, 12, 7, 14, 0, 15, 0, time.UTC)) {
		t.Errorf("end = %v", got)
	}
	// A window that ends earlier keeps its end.
	if got := spanMetricsEnd(from, now.Add(-time.Minute), now); !got.Equal(now.Add(-time.Minute)) {
		t.Errorf("past end = %v", got)
	}
}

func TestSpanMetricsStep(t *testing.T) {
	for _, c := range []struct{ window, want time.Duration }{
		{7 * time.Hour, time.Hour},
		{60 * time.Hour, time.Hour},
		{72 * time.Hour, 2 * time.Hour},
		{7 * 24 * time.Hour, 3 * time.Hour},
		{14 * 24 * time.Hour, 6 * time.Hour},
		{30 * 24 * time.Hour, 12 * time.Hour},
		{35 * 24 * time.Hour, 24 * time.Hour},
		{90 * 24 * time.Hour, 24 * time.Hour},
	} {
		if got := spanMetricsStep(c.window, false); got != c.want {
			t.Errorf("%v: step %v, want %v", c.window, got, c.want)
		}
		if 24*time.Hour%spanMetricsStep(c.window, false) != 0 {
			t.Errorf("%v: a step must divide a day", c.window)
		}
	}
	// Anchored: down to a minute, still dividing a day, at most 60 whole steps.
	for _, c := range []struct{ window, want time.Duration }{
		{5 * time.Minute, time.Minute},
		{time.Hour, time.Minute},
		{3 * time.Hour, 3 * time.Minute},
		{6 * time.Hour, 6 * time.Minute},
		{12 * time.Hour, 12 * time.Minute},
		{24 * time.Hour, 30 * time.Minute},
		{48 * time.Hour, time.Hour},
		{7 * 24 * time.Hour, 3 * time.Hour},
		{35 * 24 * time.Hour, 24 * time.Hour},
	} {
		got := spanMetricsStep(c.window, true)
		if got != c.want {
			t.Errorf("anchored %v: step %v, want %v", c.window, got, c.want)
		}
		if 24*time.Hour%got != 0 || (c.window/got > spanMetricsMaxPoints && got < 24*time.Hour) {
			t.Errorf("anchored %v: step %v must divide a day and give at most %d steps", c.window, got, spanMetricsMaxPoints)
		}
	}
}

func TestSpanMetricExpressions(t *testing.T) {
	q := smQuery{key: "smCalls", metric: "calls_total", filter: `service_name="api"`, by: []string{"span_name", "status_code"}}
	if got, want := q.rangeExpr(time.Hour, false), `sum by (span_name, status_code) (increase(calls_total{service_name="api"}[3600s]))`; got != want {
		t.Errorf("range = %s", got)
	}
	if got, want := q.rangeExpr(time.Minute, true), `sum by (span_name, status_code) (increase(calls_total{service_name="api"}[60s] anchored))`; got != want {
		t.Errorf("anchored range = %s", got)
	}
	head := smPart{key: "head", end: time.Unix(1_800_000_000, 0), dur: 10 * time.Minute}
	want := `label_replace(sum by (span_name, status_code) (increase(calls_total{service_name="api"}[600s] @ 1800000000)), "apm_part", "head", "", "")`
	if got := q.partExpr(head, false); got != want {
		t.Errorf("part = %s\nwant   %s", got, want)
	}
	want = `label_replace(sum by (span_name, status_code) (increase(calls_total{service_name="api"}[600s] anchored @ 1800000000)), "apm_part", "head", "", "")`
	if got := q.partExpr(head, true); got != want {
		t.Errorf("anchored part = %s\nwant   %s", got, want)
	}

	time2 := smQuery{key: "smTime", batch: "requests", metric: "sum", filter: `service_name="api"`, by: []string{"span_name"}}
	q.batch = "requests"
	other := smQuery{key: "smVersions", batch: "labels", hourly: true, metric: "calls_total", by: []string{"service_version"}}
	batches := batchQueries([]smQuery{q, other, time2})
	if len(batches) != 2 || batches[0].name != "requests" || len(batches[0].queries) != 2 || !batches[1].hourly {
		t.Fatalf("batches = %+v", batches)
	}
	b := batches[0]
	wantRange := `label_replace(sum by (span_name, status_code) (increase(calls_total{service_name="api"}[3600s])), "apm_q", "smCalls", "", "")` +
		` or label_replace(sum by (span_name) (increase(sum{service_name="api"}[3600s])), "apm_q", "smTime", "", "")`
	if got := b.rangeExpr(time.Hour, false); got != wantRange {
		t.Errorf("batch range = %s\nwant          %s", got, wantRange)
	}
	tail := smPart{key: "tail", end: time.Unix(1_800_040_000, 0), dur: time.Hour}
	parts := b.partsExpr([]smPart{head, tail}, false)
	if strings.Count(parts, " or ") != 3 || strings.Count(parts, `"apm_q", "smTime"`) != 2 || strings.Count(parts, `"apm_part", "tail"`) != 2 {
		t.Errorf("batch parts = %s", parts)
	}
}

func TestDaySplits(t *testing.T) {
	to := time.Date(2026, 12, 7, 14, 42, 37, 0, time.UTC)
	for _, c := range []struct {
		window time.Duration
		step   time.Duration
		want   int64
	}{
		{12 * time.Hour, time.Hour, 1},
		{20 * time.Hour, time.Hour, 2},
		// Whole days from the second day on: the first is a partial step.
		{30 * 24 * time.Hour, 24 * time.Hour, 29},
		{30 * 24 * time.Hour, time.Hour, 31},
	} {
		if got := daySplits(planSteps(to.Add(-c.window), to, c.step)); got != c.want {
			t.Errorf("%v in steps of %v: %d splits, want %d", c.window, c.step, got, c.want)
		}
	}
}

func TestSpanMetricQueriesQuoteAndScope(t *testing.T) {
	a := testApp()
	caps := defaultCaps()
	caps.SpanMetrics.DurationMetric = "traces_spanmetrics_latency_bucket"
	qs := a.spanMetricQueries(caps, detailTarget{namespace: "team", service: "api", env: "prod", endpoint: `GET /x/"y"`, kind: "consumer"}, false)
	keys := map[string]smQuery{}
	for _, q := range qs {
		keys[q.key] = q
	}
	// An endpoint's calls out and callers come from the traces; only the whole service's call
	// time is read, for the chart.
	if len(qs) != 7 || keys["smOutCalls"].key != "" || keys["sgCalls"].key != "" || keys["smOutTime"].metric != "traces_spanmetrics_latency_sum" {
		t.Errorf("endpoint scope queries: %v", qs)
	}
	f := keys["smCalls"].filter
	for _, want := range []string{`service_name="api"`, `service_namespace="team"`, `k8s_cluster_name="prod"`, `span_name="GET /x/\"y\""`, `span_kind="SPAN_KIND_CONSUMER"`} {
		if !strings.Contains(f, want) {
			t.Errorf("filter %s lacks %s", f, want)
		}
	}
	if keys["smTime"].metric != "traces_spanmetrics_latency_sum" {
		t.Errorf("time metric = %s", keys["smTime"].metric)
	}

	svc := a.spanMetricQueries(caps, detailTarget{namespace: "team", service: "api"}, true)
	keys = map[string]smQuery{}
	for _, q := range svc {
		keys[q.key] = q
	}
	if !strings.Contains(keys["smCalls"].filter, `span_kind=~"SPAN_KIND_SERVER|SPAN_KIND_CONSUMER"`) ||
		!strings.Contains(keys["smOutCalls"].filter, `span_kind=~"SPAN_KIND_CLIENT|SPAN_KIND_PRODUCER"`) {
		t.Errorf("service scope filters: %s / %s", keys["smCalls"].filter, keys["smOutCalls"].filter)
	}
	if sg := keys["sgLatency"]; sg.metric != "traces_service_graph_request_client_seconds_bucket" || sg.filter != `server="api"` {
		t.Errorf("service graph latency = %+v", sg)
	}
	caps.ServiceGraph.Detected = false
	if n := len(a.spanMetricQueries(caps, detailTarget{service: "api"}, true)); n != 9 {
		t.Errorf("without a service graph: %d queries, want 9", n)
	}

	if spanMetricTarget(detailTarget{service: `api"} or vector(1) #`}) || spanMetricTarget(detailTarget{service: "api", env: "prod,x{y}"}) || spanMetricTarget(detailTarget{}) {
		t.Error("unsafe names must not reach PromQL")
	}
	if !spanMetricTarget(detailTarget{service: "api", namespace: "team", env: "prod,prod-b", endpoint: `GET /"anything"`}) {
		t.Error("endpoint names are quoted, not checked")
	}
}

func TestTraceOnlyWindow(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	from, to, ok := traceOnlyWindow(now.Add(-30*24*time.Hour), now, now)
	if !ok || !from.Equal(now.Add(-24*time.Hour)) || !to.Equal(now) {
		t.Errorf("30d window: %v .. %v (%v)", from, to, ok)
	}
	// A window under 24 hours keeps all of it.
	if from, _, _ = traceOnlyWindow(now.Add(-12*time.Hour), now, now); !from.Equal(now.Add(-12 * time.Hour)) {
		t.Errorf("12h window starts %v", from)
	}
	// No further back than the traces are kept.
	end := now.Add(-tracesReach + 6*time.Hour)
	if from, _, ok = traceOnlyWindow(end.Add(-10*24*time.Hour), end, now); !ok || !from.Equal(now.Add(-tracesReach)) {
		t.Errorf("clamped start = %v (%v)", from, ok)
	}
	if _, _, ok = traceOnlyWindow(now.Add(-20*24*time.Hour), now.Add(-10*24*time.Hour), now); ok {
		t.Error("a window older than the traces has no trace window")
	}

	f, tt, narrowed, ok := narrowTraceList(now.Add(-time.Hour), now, now)
	if narrowed || !ok || !f.Equal(now.Add(-time.Hour)) || !tt.Equal(now) {
		t.Error("a short window's trace list is not narrowed")
	}
	if f, _, narrowed, ok = narrowTraceList(now.Add(-7*24*time.Hour), now, now); !narrowed || !ok || !f.Equal(now.Add(-24*time.Hour)) {
		t.Errorf("7d trace list from %v", f)
	}
}

func TestLongRangeIncomplete(t *testing.T) {
	got := longRangeIncomplete([]string{"sgFailed", "smStatus", "smLatency"}, []string{"errSelf", "count"})
	want := []string{"summary", "endpoints", "callers", "calls out", "errors by status", "error groups", "span summary"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("incomplete = %v, want %v", got, want)
	}
	if got := longRangeIncomplete(nil, nil); len(got) != 0 {
		t.Errorf("nothing failed: %v", got)
	}
	if got := traceOnlySections(detailScope{errorGroups: true}); strings.Join(got, ",") != "callers,calls out,error groups,span summary" {
		t.Errorf("endpoint trace sections = %v", got)
	}
	if got := traceOnlySections(detailScope{service: true}); len(got) != 0 {
		t.Errorf("the service overview has no trace sections: %v", got)
	}
}

// ---------------------------------------------------------------------------
// End to end against a fake metrics store
// ---------------------------------------------------------------------------

// fakeSeries is one span-metric series of the fake store: its labels and how much it grows over
// any interval (the exact increase, so totals are checkable).
type fakeSeries struct {
	labels   map[string]string
	increase func(from, to int64) float64
}

// steady grows by rate per second, only after since (unix seconds) and before until (0: no end).
func steady(rate float64, since, until int64) func(from, to int64) float64 {
	return func(from, to int64) float64 {
		lo, hi := max(from, since), to
		if until > 0 {
			hi = min(hi, until)
		}
		if hi <= lo {
			return 0
		}
		return rate * float64(hi-lo)
	}
}

func fakeLabels(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

var (
	fakeRangeLegRe = regexp.MustCompile(`sum by \(([^)]*)\) \(increase\(([a-z_]+)\{[^}]*\}\[\d+s\](?: anchored)?\)\), "apm_q", "(\w+)"`)
	fakePartLegRe  = regexp.MustCompile(`sum by \(([^)]*)\) \(increase\(([a-z_]+)\{[^}]*\}\[(\d+)s\](?: anchored)? @ (\d+)\)\), "apm_part", "(\w+)", "", ""\), "apm_q", "(\w+)"`)
)

type fakePromCall struct {
	path, query          string
	start, end, step, at int64
	// keys are the model keys ("metric|by") of the request's legs.
	keys []string
}

// fakeSpanMetricsStore answers the long-range batches from model, keyed "metric|by labels". It
// fails a request with a leg in fail, answers the first busy requests 429 (queue full), and
// records every request.
func fakeSpanMetricsStore(t *testing.T, model map[string][]fakeSeries, fail map[string]bool, busy int) (*httptest.Server, func() []fakePromCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []fakePromCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		query := q.Get("query")
		num := func(name string) int64 {
			n, _ := strconv.ParseInt(strings.TrimSuffix(q.Get(name), "s"), 10, 64)
			return n
		}
		call := fakePromCall{path: r.URL.Path, query: query, start: num("start"), end: num("end"), step: num("step"), at: num("time")}
		isRange := strings.HasSuffix(r.URL.Path, "/query_range")
		var result []map[string]any
		add := func(labels map[string]string, extra map[string]string, vals any, field string) {
			metric := map[string]string{}
			for k, v := range labels {
				metric[k] = v
			}
			for k, v := range extra {
				metric[k] = v
			}
			result = append(result, map[string]any{"metric": metric, field: vals})
		}
		failed := false
		if isRange {
			for _, leg := range fakeRangeLegRe.FindAllStringSubmatch(query, -1) {
				key := leg[2] + "|" + leg[1]
				call.keys = append(call.keys, key)
				failed = failed || fail[key]
				for _, s := range model[key] {
					var vals [][2]any
					for ts := call.start; ts <= call.end; ts += call.step {
						if v := s.increase(ts-call.step, ts); v > 0 {
							vals = append(vals, [2]any{ts, strconv.FormatFloat(v, 'f', -1, 64)})
						}
					}
					if len(vals) > 0 {
						add(s.labels, map[string]string{"apm_q": leg[3]}, vals, "values")
					}
				}
			}
		} else {
			for _, leg := range fakePartLegRe.FindAllStringSubmatch(query, -1) {
				key := leg[2] + "|" + leg[1]
				call.keys = append(call.keys, key)
				failed = failed || fail[key]
				dur, _ := strconv.ParseInt(leg[3], 10, 64)
				end, _ := strconv.ParseInt(leg[4], 10, 64)
				for _, s := range model[key] {
					if v := s.increase(end-dur, end); v > 0 {
						add(s.labels, map[string]string{"apm_part": leg[5], "apm_q": leg[6]}, [2]any{call.at, strconv.FormatFloat(v, 'f', -1, 64)}, "value")
					}
				}
			}
		}
		mu.Lock()
		calls = append(calls, call)
		refuse := len(calls) <= busy
		mu.Unlock()
		if refuse {
			http.Error(w, `{"status":"error","errorType":"too_many_requests","error":"too many outstanding requests"}`, http.StatusTooManyRequests)
			return
		}
		if failed {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		if result == nil {
			result = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": result}})
	}))
	t.Cleanup(srv.Close)
	return srv, func() []fakePromCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]fakePromCall(nil), calls...)
	}
}

func longRangeCaps() queries.Capabilities {
	return queries.Capabilities{
		SpanMetrics: queries.SpanMetricsCapability{
			Detected: true, Namespace: "traces_spanmetrics",
			CallsMetric:    "traces_spanmetrics_calls_total",
			DurationMetric: "traces_spanmetrics_latency_bucket", DurationUnit: "s",
		},
		ServiceGraph: queries.ServiceGraphCapability{Detected: true, Prefix: "traces_service_graph"},
	}
}

// latencyModel spreads rate requests per second over cumulative buckets: share[i] of them at
// or below les[i].
func latencyModel(labels map[string]string, rate float64, since, until int64, les []string, share []float64) []fakeSeries {
	var out []fakeSeries
	for i, le := range les {
		l := map[string]string{"le": le}
		for k, v := range labels {
			l[k] = v
		}
		out = append(out, fakeSeries{labels: l, increase: steady(rate*share[i], since, until)})
	}
	return out
}

const (
	fakeCalls   = "traces_spanmetrics_calls_total"
	fakeLatency = "traces_spanmetrics_latency_bucket"
	fakeLatSum  = "traces_spanmetrics_latency_sum"
	// fakeStatusBy is the labels the errors by status code are read by.
	fakeStatusBy = "|http_response_status_code, http_status_code, rpc_grpc_status_code, rpc_system, status_code"
)

// serviceModel is a service over a window: "GET /a" answers 2/s (0.1/s failing with HTTP 500),
// a consumer 1/s; it calls one database 5/s; "frontend" calls it 1.5/s and the rest have no
// traced caller. Span metrics carry the version and HTTP status code from labelsSince on.
func serviceModel(labelsSince int64) map[string][]fakeSeries {
	les := []string{"0.002", "0.004", "0.008", "0.016", "+Inf"}
	ep := func(name, kind string) []string { return []string{"span_name", name, "span_kind", kind} }
	get, consumer := ep("GET /a", "SPAN_KIND_SERVER"), ep("consume q", "SPAN_KIND_CONSUMER")
	with := func(base []string, kv ...string) map[string]string {
		return fakeLabels(append(append([]string{}, base...), kv...)...)
	}
	m := map[string][]fakeSeries{
		fakeCalls + "|span_name, span_kind, status_code": {
			{with(get, "status_code", "STATUS_CODE_UNSET"), steady(1.9, 0, 0)},
			{with(get, "status_code", "STATUS_CODE_ERROR"), steady(0.1, 0, 0)},
			{with(consumer, "status_code", "STATUS_CODE_UNSET"), steady(1, 0, 0)},
		},
		fakeLatSum + "|span_name, span_kind": {
			{with(get), steady(0.01, 0, 0)},
			{with(consumer), steady(0.005, 0, 0)},
		},
		fakeCalls + "|service_version, status_code": {
			{fakeLabels("status_code", "STATUS_CODE_UNSET"), steady(2.9, 0, labelsSince)},
			{fakeLabels("status_code", "STATUS_CODE_ERROR"), steady(0.1, 0, labelsSince)},
			{fakeLabels("service_version", "2.0.0", "status_code", "STATUS_CODE_UNSET"), steady(2.9, labelsSince, 0)},
			{fakeLabels("service_version", "2.0.0", "status_code", "STATUS_CODE_ERROR"), steady(0.1, labelsSince, 0)},
		},
		fakeCalls + fakeStatusBy: {
			{fakeLabels("status_code", "STATUS_CODE_UNSET"), steady(2.9, 0, labelsSince)},
			{fakeLabels("status_code", "STATUS_CODE_ERROR"), steady(0.1, 0, labelsSince)},
			{fakeLabels("http_response_status_code", "200", "status_code", "STATUS_CODE_UNSET"), steady(1.9, labelsSince, 0)},
			{fakeLabels("http_response_status_code", "500", "status_code", "STATUS_CODE_ERROR"), steady(0.1, labelsSince, 0)},
			// The consumer has no HTTP status.
			{fakeLabels("status_code", "STATUS_CODE_UNSET"), steady(1, labelsSince, 0)},
		},
		fakeCalls + "|db_system, server_address, messaging_system, status_code": {
			{fakeLabels("db_system", "mysql", "server_address", "db1", "status_code", "STATUS_CODE_UNSET"), steady(4.95, 0, 0)},
			{fakeLabels("db_system", "mysql", "server_address", "db1", "status_code", "STATUS_CODE_ERROR"), steady(0.05, 0, 0)},
			// A background job's HTTP calls, outside any request.
			{fakeLabels("server_address", "api.example.com", "status_code", "STATUS_CODE_UNSET"), steady(0.01, 0, 0)},
		},
		fakeLatSum + "|db_system, server_address, messaging_system": {
			{fakeLabels("db_system", "mysql", "server_address", "db1"), steady(0.004, 0, 0)},
			{fakeLabels("server_address", "api.example.com"), steady(0.002, 0, 0)},
		},
		"traces_service_graph_request_total|client, connection_type": {
			{fakeLabels("client", "frontend"), steady(1.5, 0, 0)},
			{fakeLabels("client", "user", "connection_type", "virtual_node"), steady(1.6, 0, 0)},
		},
		"traces_service_graph_request_failed_total|client, connection_type": {
			{fakeLabels("client", "frontend"), steady(0.015, 0, 0)},
		},
	}
	// GET /a: half within 4ms, all within 8ms; the consumer all in (8ms, 16ms].
	m[fakeLatency+"|span_name, span_kind, le"] = append(
		latencyModel(with(get), 2, 0, 0, les, []float64{0, 0.5, 1, 1, 1}),
		latencyModel(with(consumer), 1, 0, 0, les, []float64{0, 0, 0, 1, 1})...)
	m[fakeLatency+"|service_version, le"] = append(
		latencyModel(fakeLabels(), 3, 0, labelsSince, les, []float64{0, 1.0 / 3, 2.0 / 3, 1, 1}),
		latencyModel(fakeLabels("service_version", "2.0.0"), 3, labelsSince, 0, les, []float64{0, 1.0 / 3, 2.0 / 3, 1, 1})...)
	m[fakeLatency+"|db_system, server_address, messaging_system, le"] = latencyModel(fakeLabels("db_system", "mysql", "server_address", "db1"), 5, 0, 0, les, []float64{0.5, 1, 1, 1, 1})
	m["traces_service_graph_request_client_seconds_bucket|client, connection_type, le"] = latencyModel(fakeLabels("client", "frontend"), 1.5, 0, 0, les, []float64{0, 0, 1, 1, 1})
	return m
}

func longRangeApp(t *testing.T, promURL string) (*App, detailSources) {
	t.Helper()
	// A fake store's port can come round again: answers from another test must not be shared.
	spanMetricsAnswers = &spanMetricsMemo{entries: map[string]*spanMetricsMemoEntry{}}
	a := newTestApp(t, promURL, longRangeCaps())
	return a, detailSources{prom: queries.NewPrometheusClient(promURL, "").WithMaxResponseBytes(spanMetricsMaxResponse)}
}

func TestServiceOverviewFromSpanMetrics(t *testing.T) {
	to := time.Now().Truncate(time.Hour).Add(-17*time.Minute - 23*time.Second)
	from := to.Add(-12 * time.Hour)
	labelsSince := from.Add(5*time.Hour + 30*time.Minute).Unix()
	srv, recorded := fakeSpanMetricsStore(t, serviceModel(labelsSince), nil, 0)
	a, src := longRangeApp(t, srv.URL)

	resp := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)

	secs := to.Sub(from).Seconds()
	if resp.Mode != "traceql" || resp.Source != "spanmetrics" || resp.MetricsStepMs != time.Hour.Milliseconds() {
		t.Fatalf("mode %q source %q step %d (note %q)", resp.Mode, resp.Source, resp.MetricsStepMs, resp.Note)
	}
	if len(resp.Incomplete) != 0 || resp.uncacheable() {
		t.Errorf("incomplete = %v", resp.Incomplete)
	}
	s := resp.Summary
	approx(t, "requests", s.Requests, 3*secs)
	approx(t, "errors", s.Errors, 0.1*secs)
	approx(t, "rate", s.Rate, 3)
	approx(t, "error rate", s.ErrorRate, 0.1/3*100)
	// A third of the requests in each of (2,4], (4,8] (GET /a) and (8,16] (the consumer). The
	// rank is the 50th or 99th percent of them, rounded up to a whole request as Tempo does.
	third := secs
	rank := func(pct, n float64) float64 { return math.Ceil(pct * n / 100) }
	approx(t, "p50", s.P50Ms, 4*math.Pow(2, (rank(50, 3*third)-third)/third))
	approx(t, "p99", s.P99Ms, 8*math.Pow(2, (rank(99, 3*third)-2*third)/third))
	approx(t, "latency cap", resp.LatencyCapMs, 16)
	approx(t, "untraced rate", s.UntracedRate, 1.5)

	if len(resp.Endpoints) != 2 {
		t.Fatalf("endpoints = %+v", resp.Endpoints)
	}
	e := resp.Endpoints[0]
	if e.Name != "GET /a" || e.Kind != "server" {
		t.Errorf("busiest endpoint = %+v", e)
	}
	approx(t, "GET /a requests", e.Requests, 2*secs)
	approx(t, "GET /a error rate", e.ErrorRate, 5)
	approx(t, "GET /a p50", e.P50Ms, 4)
	approx(t, "GET /a total", e.TotalSec, 0.01*secs)
	if c := resp.Endpoints[1]; c.Kind != "consumer" || !near(c.P95Ms, 8*math.Pow(2, rank(95, secs)/secs), 1e-9) {
		t.Errorf("consumer = %+v", c)
	}
	checkServiceDependencies(t, resp, secs)
	// Versions and status codes only from the hour the labels appeared in.
	checkLabelCoverage(t, resp, labelsSince, to)
	// The overview has no trace sections; its trace list covers the trace window, here all 12h.
	if len(resp.TraceSections) != 0 || resp.TraceFrom != from.UnixMilli() || resp.TraceTo != to.UnixMilli() {
		t.Errorf("trace sections %v over %d..%d", resp.TraceSections, resp.TraceFrom, resp.TraceTo)
	}
	checkHourlyQueries(t, recorded(), to)
}

func checkServiceDependencies(t *testing.T, resp EndpointDetailResponse, secs float64) {
	t.Helper()
	rank := func(pct, n float64) float64 { return math.Ceil(pct * n / 100) }
	// Span metrics cannot tell calls inside requests from a background job's: each peer's share
	// is of all the time spent in calls out, and calls per request are unknown.
	if len(resp.Downstreams) != 2 || !resp.CallShares {
		t.Fatalf("downstreams = %+v (call shares %v)", resp.Downstreams, resp.CallShares)
	}
	d := resp.Downstreams[0]
	if d.Name != "mysql · db1" || d.Type != "database" || resp.Downstreams[1].Name != "api.example.com" {
		t.Errorf("downstreams = %+v", resp.Downstreams)
	}
	approx(t, "db rate", d.Rate, 5)
	approx(t, "db error rate", d.ErrorRate, 1)
	approx(t, "db per request", d.PerRequest, 0)
	approx(t, "db share of call time", d.TimeShare, 0.004/0.006)
	approx(t, "http share of call time", resp.Downstreams[1].TimeShare, 0.002/0.006)
	half := 2.5 * secs
	approx(t, "db p95", d.P95Ms, 2*math.Pow(2, (rank(95, 2*half)-half)/half))

	if len(resp.Upstreams) != 1 || resp.Upstreams[0].Name != "frontend" || resp.Upstreams[0].Key != "up:frontend|client" {
		t.Fatalf("upstreams = %+v", resp.Upstreams)
	}
	approx(t, "caller rate", resp.Upstreams[0].Rate, 1.5)
	approx(t, "caller error rate", resp.Upstreams[0].ErrorRate, 1)
}

func checkLabelCoverage(t *testing.T, resp EndpointDetailResponse, labelsSince int64, to time.Time) {
	t.Helper()
	coverage := time.Unix(labelsSince, 0).Truncate(time.Hour).UnixMilli()
	if resp.VersionsFrom != coverage || resp.StatusCodesFrom != coverage {
		t.Errorf("coverage from %d / %d, want %d", resp.VersionsFrom, resp.StatusCodesFrom, coverage)
	}
	if len(resp.Versions) != 1 {
		t.Fatalf("versions = %+v", resp.Versions)
	}
	v := resp.Versions[0]
	approx(t, "version requests", v.Requests, 3*float64(to.Unix()-labelsSince))
	approx(t, "version error rate", v.ErrorRate, 0.1/3*100)
	if v.Version != "2.0.0" || !v.Active || v.FirstSeen != coverage || v.LastSeen != to.UnixMilli() {
		t.Errorf("version = %+v", v)
	}
	approx(t, "version rate", v.Rate, v.Requests/(float64(to.UnixMilli()-coverage)/1000))
	if len(resp.ErrorsByStatus) != 1 || resp.ErrorsByStatus[0].StatusCode != "500" || resp.ErrorsByStatus[0].Protocol != "http" {
		t.Fatalf("errors by status = %+v", resp.ErrorsByStatus)
	}
	st := resp.ErrorsByStatus[0]
	approx(t, "500s", st.Count, 0.1*float64(to.Unix()-labelsSince))
	// Whole hours from the one the code appeared in (part of that hour has 500s) to the last
	// whole hour.
	firstHour := float64(time.UnixMilli(coverage).Add(time.Hour).Unix() - labelsSince)
	if len(st.Buckets) != 6 || !near(st.Buckets[0], 0.1*firstHour, 1e-9) || !near(st.Buckets[5], 0.1*3600, 1e-9) {
		t.Errorf("500 buckets = %v", st.Buckets)
	}
}

// checkHourlyQueries checks the queries are few and cacheable: one range query per batch on
// hour boundaries with increase over the step, the partial hours of a batch in one instant
// query.
func checkHourlyQueries(t *testing.T, recorded []fakePromCall, to time.Time) {
	t.Helper()
	var ranges, instants, legs int
	for _, c := range recorded {
		switch {
		case strings.HasSuffix(c.path, "/query_range"):
			ranges++
			legs += len(c.keys)
			if c.step != 3600 || c.start%3600 != 0 || c.end%3600 != 0 || strings.Count(c.query, "[3600s]") != len(c.keys) {
				t.Errorf("range query not aligned: %+v", c)
			}
		default:
			instants++
			// A head and a tail leg per query.
			if n := strings.Count(c.query, `"apm_part"`); n != len(c.keys) || n%2 != 0 || c.at != to.Unix() {
				t.Errorf("parts query = %+v", c)
			}
		}
		if len(c.keys) == 0 || strings.Count(c.query, `"apm_q"`) != len(c.keys) {
			t.Errorf("unexpected query %q", c.query)
		}
	}
	if ranges != 4 || instants != 4 || legs != 12 {
		t.Errorf("%d range and %d instant requests with %d queries, want 4, 4 and 12", ranges, instants, legs)
	}
}

// fortnightEnd is where the 14-day tests end their window: half past an hour, a few hours ago.
// Versions and status codes are read by the hour and a trailing part under spanMetricsMinPart
// is left out, so a window ending in the first minute of an hour (the old "3 hours ago, to the
// second") made the totals come out short whenever the test ran then.
func fortnightEnd() time.Time {
	return time.Now().Add(-3 * time.Hour).Truncate(time.Hour).Add(30 * time.Minute)
}

func TestSpanMetricsDailyWindow(t *testing.T) {
	to := fortnightEnd()
	from := to.Add(-14 * 24 * time.Hour)
	srv, recorded := fakeSpanMetricsStore(t, serviceModel(from.Unix()-1), nil, 0)
	a, src := longRangeApp(t, srv.URL)

	resp := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)
	if resp.MetricsStepMs != (6 * time.Hour).Milliseconds() {
		t.Fatalf("step = %d", resp.MetricsStepMs)
	}
	approx(t, "requests", resp.Summary.Requests, 3*to.Sub(from).Seconds())
	// The labels cover the whole window: no coverage start, and no "unknown" version.
	if resp.VersionsFrom != 0 || resp.StatusCodesFrom != 0 || len(resp.Versions) != 1 {
		t.Errorf("versions from %d, status from %d, versions %+v", resp.VersionsFrom, resp.StatusCodesFrom, resp.Versions)
	}
	for _, c := range recorded() {
		if !strings.HasSuffix(c.path, "/query_range") {
			continue
		}
		// Versions and status codes are read by the hour, the rest in the window's 6-hour steps.
		step := int64(21600)
		if strings.HasSuffix(c.keys[0], "|service_version, status_code") || strings.HasSuffix(c.keys[0], fakeStatusBy) {
			step = 3600
		}
		if c.step != step || c.start%step != 0 || c.end%step != 0 {
			t.Errorf("range query not on whole steps of %ds: %+v", step, c)
		}
	}
}

func TestSpanMetricsDailyWindowLabelStartsToTheHour(t *testing.T) {
	to := fortnightEnd()
	from := to.Add(-14 * 24 * time.Hour)
	labelsSince := from.Add(9*24*time.Hour + 5*time.Hour + 30*time.Minute).Unix()
	srv, _ := fakeSpanMetricsStore(t, serviceModel(labelsSince), nil, 0)
	a, src := longRangeApp(t, srv.URL)

	resp := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)
	hour := time.Unix(labelsSince, 0).Truncate(time.Hour).UnixMilli()
	if resp.VersionsFrom != hour || resp.StatusCodesFrom != hour {
		t.Fatalf("labels from %d / %d, want the hour %d", resp.VersionsFrom, resp.StatusCodesFrom, hour)
	}
	if len(resp.Versions) != 1 || resp.Versions[0].FirstSeen != hour {
		t.Fatalf("versions = %+v", resp.Versions)
	}
	v := resp.Versions[0]
	approx(t, "version requests", v.Requests, 3*float64(to.Unix()-labelsSince))
	approx(t, "version rate", v.Rate, v.Requests/(float64(to.UnixMilli()-hour)/1000))
	if len(resp.ErrorsByStatus) != 1 {
		t.Fatalf("errors by status = %+v", resp.ErrorsByStatus)
	}
	// Sparkline buckets of the window's 6-hour steps, from the one the code starts in to the
	// last whole one.
	st := resp.ErrorsByStatus[0]
	const six = 6 * 3600
	first := time.Unix(labelsSince/six*six, 0)
	last := time.Unix(to.Unix()/six*six, 0)
	if want := int(last.Sub(first) / (6 * time.Hour)); len(st.Buckets) != want {
		t.Fatalf("%d buckets, want %d: %v", len(st.Buckets), want, st.Buckets)
	}
	approx(t, "first step's 500s", st.Buckets[0], 0.1*float64(first.Unix()+six-labelsSince))
	approx(t, "a whole step's 500s", st.Buckets[len(st.Buckets)-1], 0.1*six)
	approx(t, "500s", st.Count, 0.1*float64(to.Unix()-labelsSince))
}

func TestSpanMetricsPartialAndFailedAnswers(t *testing.T) {
	to := time.Now().Truncate(time.Hour).Add(-20 * time.Minute)
	from := to.Add(-48 * time.Hour)
	model := serviceModel(from.Unix())
	srv, _ := fakeSpanMetricsStore(t, model, map[string]bool{"traces_service_graph_request_failed_total|client, connection_type": true, fakeCalls + fakeStatusBy: true}, 0)
	a, src := longRangeApp(t, srv.URL)
	resp := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)
	// A failed query takes the rest of its batch with it: the status codes the versions.
	if strings.Join(resp.Incomplete, ",") != "callers,versions,errors by status" || !resp.uncacheable() || !strings.Contains(resp.Note, "callers") {
		t.Errorf("incomplete = %v, note %q", resp.Incomplete, resp.Note)
	}
	approx(t, "requests still there", resp.Summary.Requests, 3*to.Sub(from).Seconds())

	// Everything failing is no answer at all.
	failAll := map[string]bool{}
	for k := range model {
		failAll[k] = true
	}
	dead, _ := fakeSpanMetricsStore(t, model, failAll, 0)
	a, src = longRangeApp(t, dead.URL)
	resp = a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)
	if resp.Mode != "unavailable" || !strings.Contains(resp.Note, "metrics store") {
		t.Errorf("all failed: mode %q note %q", resp.Mode, resp.Note)
	}
}

// tempoInstantJSON renders instant series (a value each) as Tempo's metrics response.
func tempoInstantJSON(series []tmSeries) string {
	type kv struct {
		Key   string            `json:"key"`
		Value map[string]string `json:"value"`
	}
	type ser struct {
		Labels []kv    `json:"labels"`
		Value  float64 `json:"value"`
	}
	out := struct {
		Series []ser `json:"series"`
	}{Series: []ser{}}
	for _, s := range series {
		x := ser{Value: s.Value, Labels: []kv{}}
		for k, v := range s.Labels {
			x.Labels = append(x.Labels, kv{Key: k, Value: map[string]string{"stringValue": v}})
		}
		out.Series = append(out.Series, x)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// weekWindowEnd is where the week-long tests end their window: 30 seconds past a step boundary
// of a week's plan, a few steps before now (span metrics stop spanMetricsLag before now, and
// traces are kept tracesReach back). A trailing partial step that short is left out of the
// read (spanMetricsMinPart), so the totals cover the week less its last 30 seconds and the
// rates divide by that (coveredSeconds). The tests used to end a minute before now and failed
// whenever that landed in the first minute after a boundary.
func weekWindowEnd(t *testing.T) (from, to time.Time) {
	t.Helper()
	now := time.Now()
	step := int64(planSpanMetrics(now.Add(-7*24*time.Hour), now, false).step / time.Second)
	to = time.Unix(now.Unix()/step*step-2*step+30, 0)
	from = to.Add(-7 * 24 * time.Hour)
	if p := planSpanMetrics(from, to, false); p.coveredSeconds() != to.Sub(from).Seconds()-30 {
		t.Fatalf("the plan of %v..%v covers %v s, want the week less its 30 s tail", from, to, p.coveredSeconds())
	}
	return from, to
}

func TestEndpointFromSpanMetricsWithTraceWindow(t *testing.T) {
	from, to := weekWindowEnd(t)
	model := serviceModel(from.Unix())
	srv, recorded := fakeSpanMetricsStore(t, model, nil, 0)
	a, src := longRangeApp(t, srv.URL)

	var mu sync.Mutex
	var windows [][2]int64
	var traceQueries []string
	tempoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
		end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
		mu.Lock()
		windows = append(windows, [2]int64{start, end})
		traceQueries = append(traceQueries, q.Get("q"))
		mu.Unlock()
		query := q.Get("q")
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/search"):
			_, _ = fmt.Fprint(w, `{"traces":[]}`)
		case strings.Contains(query, "status=error"):
			_, _ = fmt.Fprint(w, `{"series":[]}`)
		case strings.Contains(query, "} < {} | count_over_time()"):
			_, _ = fmt.Fprint(w, tempoInstantJSON([]tmSeries{{Labels: map[string]string{"resource.service.name": "frontend", "kind": "client"}, Value: 600}}))
		case strings.Contains(query, ">> {") && strings.Contains(query, "count_over_time() by (span.db.system"):
			_, _ = fmt.Fprint(w, tempoInstantJSON([]tmSeries{{Labels: map[string]string{"span.db.system": "mysql", "span.server.address": "db1"}, Value: 3000}}))
		case strings.Contains(query, ">> {") && strings.Contains(query, "sum_over_time(span:duration) by (span.db.system"):
			_, _ = fmt.Fprint(w, tempoInstantJSON([]tmSeries{{Labels: map[string]string{"span.db.system": "mysql", "span.server.address": "db1"}, Value: 50}}))
		case strings.HasSuffix(query, "| count_over_time()"):
			_, _ = fmt.Fprint(w, tempoInstantJSON([]tmSeries{{Value: 1000}}))
		case strings.HasSuffix(query, "| sum_over_time(span:duration)"):
			_, _ = fmt.Fprint(w, tempoInstantJSON([]tmSeries{{Value: 200}}))
		default:
			_, _ = fmt.Fprint(w, `{"series":[]}`)
		}
	}))
	t.Cleanup(tempoSrv.Close)
	src.tempo = &tempoAPI{base: tempoSrv.URL, client: tempoSrv.Client()}

	target := detailTarget{service: "api", endpoint: "GET /a", kind: "server"}
	resp := a.detail(context.Background(), src, target, detailScope{errorGroups: true}, from, to, log.DefaultLogger)

	if resp.Source != "spanmetrics" || resp.Kind != "server" || resp.Endpoint != "GET /a" || len(resp.Incomplete) != 0 {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Endpoints != nil {
		t.Errorf("an endpoint has no endpoints table: %v", resp.Endpoints)
	}
	// The model answers for the whole service; the filter is the fake's business. What counts
	// here is that the summary comes from span metrics over the whole week (less the 30 s tail
	// too short to read), and the rate over what was read.
	approx(t, "requests", resp.Summary.Requests, 3*(to.Sub(from).Seconds()-30))
	approx(t, "rate", resp.Summary.Rate, 3)
	if strings.Join(resp.TraceSections, ",") != "callers,calls out,error groups,span summary" {
		t.Errorf("trace sections = %v", resp.TraceSections)
	}
	if resp.TraceTo != to.UnixMilli() || resp.TraceFrom != to.Add(-24*time.Hour).UnixMilli() {
		t.Errorf("trace window %d..%d", resp.TraceFrom, resp.TraceTo)
	}
	// Callers and calls out over the last day, relative to that day's requests.
	day := (24 * time.Hour).Seconds()
	if len(resp.Upstreams) != 1 || !near(resp.Upstreams[0].Rate, 600/day, 1e-9) {
		t.Errorf("upstreams = %+v", resp.Upstreams)
	}
	approx(t, "untraced", resp.Summary.UntracedRate, 400/day)
	if len(resp.Downstreams) != 1 || !near(resp.Downstreams[0].PerRequest, 3, 1e-9) || !near(resp.Downstreams[0].TimeShare, 0.25, 1e-9) {
		t.Errorf("downstreams = %+v", resp.Downstreams)
	}
	mu.Lock()
	defer mu.Unlock()
	for i, w := range windows {
		if w[0] != to.Add(-24*time.Hour).Unix() || w[1] != to.Unix() {
			t.Errorf("Tempo asked for %d..%d (%s), want the last day", w[0], w[1], traceQueries[i])
		}
	}
	for _, q := range traceQueries {
		if strings.Contains(q, "quantile_over_time(span:duration, .5, .95, .99)") || strings.Contains(q, "by (resource.service.version)") {
			t.Errorf("span metrics cover %q", q)
		}
	}
	for _, c := range recorded() {
		for _, k := range c.keys {
			if strings.HasPrefix(k, "traces_service_graph") || strings.HasPrefix(k, fakeCalls+"|db_system") || strings.HasPrefix(k, fakeLatency+"|db_system") {
				t.Errorf("an endpoint reads its callers and calls from the traces, not %q", k)
			}
		}
	}
}

func TestShortWindowStaysOnTraceQL(t *testing.T) {
	srv, recorded := fakeSpanMetricsStore(t, nil, nil, 0)
	a, src := longRangeApp(t, srv.URL)
	tempo, seen := fakeTempo(t, func(string, time.Time, time.Time, time.Duration) []tmSeries { return nil })
	src.tempo = tempo
	to := time.Now()
	resp := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, to.Add(-longRangeThreshold), to, log.DefaultLogger)
	if resp.Source != "traceql" || len(recorded()) != 0 || len(*seen) == 0 {
		t.Errorf("source %q, %d metrics queries, %d Tempo queries", resp.Source, len(recorded()), len(*seen))
	}
	// A long window without span metrics falls back to TraceQL.
	a.capCache.caps = queries.Capabilities{}
	resp = a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, to.Add(-48*time.Hour), to, log.DefaultLogger)
	if resp.Source != "traceql" || len(recorded()) != 0 {
		t.Errorf("without span metrics: source %q", resp.Source)
	}
}

func TestFormatRequestDetailFromSpanMetrics(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	r := emptyEndpointDetail("api", "service", "")
	r.Mode, r.Source, r.MetricsStepMs = "traceql", "spanmetrics", (24 * time.Hour).Milliseconds()
	r.TraceSections = []string{"error groups"}
	r.TraceFrom, r.TraceTo = now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli()
	r.VersionsFrom = now.Add(-5 * time.Hour).UnixMilli()
	r.LatencyCapMs = 4100
	r.ErrorsByStatus = []EndpointStatusErrors{
		{StatusCode: "500", Protocol: "http", Count: 12},
		{StatusCode: "13", Protocol: "grpc", Count: 5},
		{Protocol: "grpc", Count: 4},
		{Count: 3},
	}
	r.StatusCodesFrom = r.VersionsFrom
	r.Incomplete = []string{"callers"}
	out := formatRequestDetail("Service api", r, now.Add(-14*24*time.Hour), now)
	for _, want := range []string{
		"from span metrics (every request, daily totals",
		"A percentile of 4.10s means at least 4.10s",
		"From the traces of 2026-12-06T12:00:00Z to 2026-12-07T12:00:00Z only: error groups.",
		"Versions cover only 2026-12-07T07:00:00Z onwards",
		"INCOMPLETE: no answer for callers.",
		"Failed requests by status code (from 2026-12-07T07:00:00Z on only): HTTP 500 12, gRPC 13 INTERNAL 5, gRPC without a status code 4, no status 3",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	r.TraceFrom, r.TraceTo = 0, 0
	if out = formatRequestDetail("Service api", r, now.Add(-30*24*time.Hour), now.Add(-20*24*time.Hour)); !strings.Contains(out, "No traces are kept this far back") {
		t.Errorf("no trace window:\n%s", out)
	}
}

func TestSpanMetricsAskAgainWhenTheQueueIsFull(t *testing.T) {
	defer func(d time.Duration) { spanMetricsRetryDelay = d }(spanMetricsRetryDelay)
	spanMetricsRetryDelay = time.Millisecond
	to := time.Now().Truncate(time.Hour).Add(-20 * time.Minute)
	from := to.Add(-48 * time.Hour)
	// Mimir's query frontend refuses the first requests: its queue is full.
	srv, recorded := fakeSpanMetricsStore(t, serviceModel(from.Unix()), nil, 5)
	a, src := longRangeApp(t, srv.URL)
	resp := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)
	if len(resp.Incomplete) != 0 || resp.Source != "spanmetrics" {
		t.Errorf("incomplete after retries: %v (%q)", resp.Incomplete, resp.Note)
	}
	approx(t, "requests", resp.Summary.Requests, 3*to.Sub(from).Seconds())
	if n := len(recorded()); n != 8+5 {
		t.Errorf("%d requests, want the 8 and 5 asked again", n)
	}
}

// Clients with different response caps must not share span-metric answers: the traffic shape's
// 10 MB client shared the overview's memo, so its "too large" failure reached the overview.
func TestSpanMetricsMemoKeySeparatesResponseCaps(t *testing.T) {
	ctx := context.Background()
	small := queries.NewPrometheusClient("http://metrics.example", "")
	large := small.WithMaxResponseBytes(spanMetricsMaxResponse)
	if spanMetricsMemoKey(ctx, small) == spanMetricsMemoKey(ctx, large) {
		t.Error("clients with different caps share a memo key")
	}
	if spanMetricsMemoKey(ctx, large) != spanMetricsMemoKey(ctx, small.WithMaxResponseBytes(spanMetricsMaxResponse)) {
		t.Error("clients with the same cap must share a memo key")
	}
}

// The versions table's rate is over the window the version label covers, not from the first
// request: a service that served 3600 requests in the last hour of a day served 1/24 req/s, as
// the summary says, not 1 req/s.
func TestSpanMetricVersionsRateCoversTheWindow(t *testing.T) {
	a := testApp()
	l := a.otelCfg.Labels
	to := time.Unix(1797033600, 0) // a UTC midnight
	plan := planSpanMetrics(to.Add(-24*time.Hour), to, true)
	var pts []smPoint
	for t0 := to.Add(-time.Hour); t0.Before(to); t0 = t0.Add(30 * time.Minute) {
		pts = append(pts, smPoint{startMs: t0.UnixMilli(), endMs: t0.Add(30 * time.Minute).UnixMilli(), value: 1800})
	}
	calls := []smSeries{{labels: map[string]string{l.ServiceVersion: "v1", l.StatusCode: "STATUS_CODE_UNSET"}, points: pts}}
	out, fromMs := a.spanMetricVersions(calls, nil, plan, "s")
	if len(out) != 1 || fromMs != 0 {
		t.Fatalf("versions = %+v from %d", out, fromMs)
	}
	if want := 3600 / plan.coveredSeconds(); math.Abs(out[0].Rate-want) > 1e-9 {
		t.Errorf("rate = %v req/s, want %v (the window's)", out[0].Rate, want)
	}

	// The label starting mid-window: the rate covers the part it covers.
	unlabelled := smSeries{labels: map[string]string{l.StatusCode: "STATUS_CODE_UNSET"},
		points: []smPoint{{startMs: to.Add(-20 * time.Hour).UnixMilli(), endMs: to.Add(-20*time.Hour + 30*time.Minute).UnixMilli(), value: 10}}}
	out, fromMs = a.spanMetricVersions(append(calls, unlabelled), nil, plan, "s")
	if fromMs != to.Add(-time.Hour).UnixMilli() || len(out) != 1 || math.Abs(out[0].Rate-1) > 1e-9 {
		t.Errorf("partial label: versions = %+v from %d, want 1 req/s from the label's start", out, fromMs)
	}
}
