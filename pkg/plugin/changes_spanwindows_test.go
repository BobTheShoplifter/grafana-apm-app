package plugin

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func TestBucketQuantile(t *testing.T) {
	inf := math.Inf(1)
	// 100 requests: 50 under 0.1s, 40 more under 0.2s, 9 under 0.4s, 1 above.
	h := []promBucket{{0.4, 99}, {0.1, 50}, {inf, 100}, {0.2, 90}}
	cases := []struct {
		q, want float64
	}{
		{0.5, 0.1},    // rank 50 ends the first bucket
		{0.7, 0.15},   // rank 70: 20 of the 40 in (0.1, 0.2]
		{0.95, 0.311}, // rank 95: 5 of the 9 in (0.2, 0.4] → 0.2 + 0.2*5/9
		{0.995, 0.4},  // rank 99.5 is in +Inf: the highest finite bound
	}
	for _, c := range cases {
		got := bucketQuantile(c.q, h)
		if math.Abs(got-c.want) > 0.001 {
			t.Errorf("q%.3f = %.4f, want ≈ %.4f", c.q, got, c.want)
		}
	}
	if got := bucketQuantile(0.25, h); math.Abs(got-0.05) > 1e-9 {
		t.Errorf("first bucket interpolates from 0: got %v", got)
	}
	if !math.IsNaN(bucketQuantile(0.5, []promBucket{{0.1, 1}, {0.2, 2}})) {
		t.Error("no +Inf bucket must be NaN")
	}
	if !math.IsNaN(bucketQuantile(0.5, []promBucket{{0.1, 0}, {inf, 0}})) {
		t.Error("no observations must be NaN")
	}
	// Float noise from increase(): a higher bucket a hair below a lower one.
	noisy := []promBucket{{0.1, 10}, {0.2, 9.9999}, {inf, 20}}
	if got := bucketQuantile(0.5, noisy); math.IsNaN(got) || got > 0.2 {
		t.Errorf("noisy histogram: got %v", got)
	}
}

func TestSpanWindowQueries(t *testing.T) {
	app := &App{otelCfg: otelconfig.Default()}
	to := time.Unix(1_700_000_000, 0)
	windows := []spanWindow{
		{key: "current", end: to, dur: time.Hour},
		{key: "last_week", end: to.Add(-7 * 24 * time.Hour), dur: time.Hour},
		{key: "before_deploy", end: to.Add(-20 * time.Minute), dur: 30 * time.Second},
	}
	filter := app.spanRequestFilter("shop", "checkout", "prod")
	for _, want := range []string{`service_name="checkout"`, `service_namespace="shop"`, `span_kind=~"SPAN_KIND_SERVER|SPAN_KIND_CONSUMER"`, `k8s_cluster_name="prod"`} {
		if !strings.Contains(filter, want) {
			t.Errorf("filter %q lacks %q", filter, want)
		}
	}
	calls := app.spanCallsQuery("traces_spanmetrics_calls_total", filter, windows)
	if n := strings.Count(calls, " or "); n != 2 {
		t.Errorf("calls query has %d ors, want 2: %s", n, calls)
	}
	for _, want := range []string{
		`[3600s] @ 1700000000`,
		`[3600s] @ 1699395200`,
		`[60s] @ 1699998800`, // short windows are at least a minute
		`"apm_window", "last_week"`,
		`sum by (span_name, span_kind, status_code)`,
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("calls query lacks %q: %s", want, calls)
		}
	}
	lat := app.spanLatencyQuery("traces_spanmetrics_latency_bucket", filter, windows)
	if n := strings.Count(lat, " or "); n != 5 {
		t.Errorf("latency query has %d ors, want 5", n)
	}
	if !strings.Contains(lat, `histogram_quantile(0.95, sum by (span_name, span_kind, le)`) || !strings.Contains(lat, `sum by (le) (increase(`) {
		t.Errorf("latency query: %s", lat)
	}

	// Label overrides (e.g. a metrics generator writing "service") reach the queries.
	custom := &App{otelCfg: otelconfig.Default()}
	custom.otelCfg.Labels.ServiceName = "service"
	if f := custom.spanRequestFilter("", "checkout", ""); !strings.HasPrefix(f, `service="checkout"`) || strings.Contains(f, "service_namespace") {
		t.Errorf("override filter: %s", f)
	}
}

func promResult(v float64, labels ...string) queries.PromResult {
	m := map[string]string{}
	for i := 0; i+1 < len(labels); i += 2 {
		m[labels[i]] = labels[i+1]
	}
	return queries.PromResult{Metric: m, Value: queries.NewPromValue(0, formatFloat(v))}
}

func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func TestParseSpanWindows(t *testing.T) {
	app := &App{otelCfg: otelconfig.Default()}
	const errStatus = "STATUS_CODE_ERROR"
	calls := []queries.PromResult{
		promResult(90, "apm_window", "current", "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"),
		promResult(10, "apm_window", "current", "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", errStatus),
		promResult(50, "apm_window", "current", "span_name", "orders", "span_kind", "SPAN_KIND_CONSUMER", "status_code", "STATUS_CODE_UNSET"),
		promResult(0, "apm_window", "current", "span_name", "GET /idle", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"),
		promResult(200, "apm_window", "last_week", "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"),
	}
	latency := []queries.PromResult{
		promResult(0.25, "apm_window", "current", "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER"),
		promResult(math.NaN(), "apm_window", "current", "span_name", "orders", "span_kind", "SPAN_KIND_CONSUMER"),
		promResult(100, "apm_window", "current", "le", "0.1"),
		promResult(150, "apm_window", "current", "le", "+Inf"),
		promResult(0, "apm_window", "last_week", "le", "0.1"),
		promResult(0, "apm_window", "last_week", "le", "+Inf"),
	}
	w := app.parseSpanWindows(calls, latency, "s")
	cur := w["current"]
	if cur == nil || cur.Requests != 150 || cur.Errors != 10 {
		t.Fatalf("current = %+v", cur)
	}
	a := cur.Endpoints["GET /a\x00server"]
	if a == nil || a.Requests != 100 || a.errorRate() != 10 || !a.HasP95 || a.P95Ms != 250 {
		t.Errorf("GET /a = %+v", a)
	}
	if c := cur.Endpoints["orders\x00consumer"]; c == nil || c.HasP95 {
		t.Errorf("a NaN p95 must stay unknown: %+v", c)
	}
	if _, ok := cur.Endpoints["GET /idle\x00server"]; ok {
		t.Error("endpoints without requests are left out")
	}
	// p50 falls in the first bucket; p95 and p99 in +Inf, which reads as the highest finite bound.
	if !cur.HasLatency || math.Abs(cur.P50Ms-75) > 1e-6 || cur.P95Ms != 100 || cur.P99Ms != 100 {
		t.Errorf("service quantiles: p50 %v p95 %v p99 %v", cur.P50Ms, cur.P95Ms, cur.P99Ms)
	}
	if lw := w["last_week"]; lw == nil || lw.Requests != 200 || lw.HasLatency {
		t.Errorf("last week = %+v (an empty histogram has no latency)", lw)
	}
}
