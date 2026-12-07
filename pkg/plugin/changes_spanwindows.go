package plugin

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Span-metric windows: a service's requests, errors and latency over several time windows
// (this window, the same hours last week, the hour before a deploy, ...), read in two PromQL
// queries whatever the number of windows: one for counts, one for latency. Each window is one
// leg of an `or`, evaluated with the @ modifier at its own end and tagged with a label naming
// it. Span metrics count every request (nothing is sampled), and the metrics store keeps them
// longer than Tempo keeps traces, so week-over-week comparisons come from here.

// spanWindowLabel tags each leg's series with the window it belongs to.
const spanWindowLabel = "apm_window"

// spanWindow is the dur before end.
type spanWindow struct {
	key string
	end time.Time
	dur time.Duration
}

func (w spanWindow) start() time.Time { return w.end.Add(-w.dur) }

// spanEndpointStats is one endpoint (server or consumer span name) in one window.
type spanEndpointStats struct {
	Name     string
	Kind     string // server | consumer
	Requests float64
	Errors   float64
	P95Ms    float64
	HasP95   bool
}

func (e *spanEndpointStats) errorRate() float64 { return pct(e.Errors, e.Requests) }

// spanWindowStats is the requests a service answered in one window.
type spanWindowStats struct {
	Requests   float64
	Errors     float64
	P50Ms      float64
	P95Ms      float64
	P99Ms      float64
	HasLatency bool
	Endpoints  map[string]*spanEndpointStats
}

func (s *spanWindowStats) errorRate() float64 { return pct(s.Errors, s.Requests) }

func newSpanWindowStats() *spanWindowStats {
	return &spanWindowStats{Endpoints: map[string]*spanEndpointStats{}}
}

// spanWindowResult holds every window's numbers; failed names the parts the metrics store did
// not answer ("requests", "latency").
type spanWindowResult struct {
	windows map[string]*spanWindowStats
	failed  []string
}

// get returns a window's numbers, or nil when it has none (no traffic, or its query failed).
func (r spanWindowResult) get(key string) *spanWindowStats {
	return r.windows[key]
}

// spanRequestFilter matches the requests a service answers (its server and consumer spans),
// optionally in some environments.
func (a *App) spanRequestFilter(namespace, service, env string) string {
	l := a.otelCfg.Labels
	f := a.otelCfg.ServiceFilter(service, namespace) +
		fmt.Sprintf(`, %s=~"%s|%s"`, l.SpanKind, a.otelCfg.SpanKinds.Server, a.otelCfg.SpanKinds.Consumer)
	if m := envMatcher(l.DeploymentEnv, env); m != "" {
		f += ", " + m
	}
	return f
}

// promWindowRange renders `metric{filter}[dur] @ end`, the dur at least a minute.
func promWindowRange(w spanWindow, metric, filter string) string {
	secs := int64(w.dur / time.Second)
	if secs < 60 {
		secs = 60
	}
	return fmt.Sprintf(`%s{%s}[%ds] @ %d`, metric, filter, secs, w.end.Unix())
}

func tagWindow(expr, key string) string {
	return fmt.Sprintf(`label_replace(%s, "%s", "%s", "", "")`, expr, spanWindowLabel, key)
}

// spanCallsQuery counts requests per endpoint and status in every window.
func (a *App) spanCallsQuery(metric, filter string, windows []spanWindow) string {
	l := a.otelCfg.Labels
	by := strings.Join([]string{l.SpanName, l.SpanKind, l.StatusCode}, ", ")
	legs := make([]string, 0, len(windows))
	for _, w := range windows {
		legs = append(legs, tagWindow(fmt.Sprintf(`sum by (%s) (increase(%s))`, by, promWindowRange(w, metric, filter)), w.key))
	}
	return strings.Join(legs, " or ")
}

// spanLatencyQuery gives, in every window, each endpoint's p95 and the service's whole
// histogram (its quantiles are computed here, so p50, p95 and p99 cost one leg).
func (a *App) spanLatencyQuery(metric, filter string, windows []spanWindow) string {
	l := a.otelCfg.Labels
	legs := make([]string, 0, 2*len(windows))
	for _, w := range windows {
		sel := promWindowRange(w, metric, filter)
		legs = append(legs,
			tagWindow(fmt.Sprintf(`histogram_quantile(0.95, sum by (%s, %s, %s) (increase(%s)))`, l.SpanName, l.SpanKind, l.Le, sel), w.key),
			tagWindow(fmt.Sprintf(`sum by (%s) (increase(%s))`, l.Le, sel), w.key),
		)
	}
	return strings.Join(legs, " or ")
}

// querySpanWindows runs the two queries in parallel, evaluated at the latest window end.
func (a *App) querySpanWindows(ctx context.Context, prom *queries.PrometheusClient, caps queries.Capabilities, filter string, windows []spanWindow) spanWindowResult {
	res := spanWindowResult{windows: map[string]*spanWindowStats{}}
	if prom == nil || !caps.SpanMetrics.Detected || len(windows) == 0 {
		res.failed = []string{"requests", "latency"}
		return res
	}
	at := windows[0].end
	for _, w := range windows {
		if w.end.After(at) {
			at = w.end
		}
	}
	callsQ := a.spanCallsQuery(caps.SpanMetrics.CallsMetric, filter, windows)
	latQ := a.spanLatencyQuery(caps.SpanMetrics.DurationMetric, filter, windows)

	var calls, lat []queries.PromResult
	var callsErr, latErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); calls, callsErr = prom.InstantQuery(ctx, callsQ, at) }()
	go func() { defer wg.Done(); lat, latErr = prom.InstantQuery(ctx, latQ, at) }()
	wg.Wait()
	if callsErr != nil {
		res.failed = append(res.failed, "requests")
		calls = nil
	}
	if latErr != nil {
		res.failed = append(res.failed, "latency")
		lat = nil
	}
	res.windows = a.parseSpanWindows(calls, lat, caps.SpanMetrics.DurationUnit)
	return res
}

// endpointKindOf maps a span kind label value to the endpoint kinds the pages use.
func (a *App) endpointKindOf(raw string) string {
	if raw == a.otelCfg.SpanKinds.Consumer {
		return "consumer"
	}
	return "server"
}

// parseSpanWindows turns the two queries' series into per-window numbers. Pure, for tests.
func (a *App) parseSpanWindows(calls, latency []queries.PromResult, durationUnit string) map[string]*spanWindowStats {
	l := a.otelCfg.Labels
	out := map[string]*spanWindowStats{}
	window := func(m map[string]string) *spanWindowStats {
		k := m[spanWindowLabel]
		w, ok := out[k]
		if !ok {
			w = newSpanWindowStats()
			out[k] = w
		}
		return w
	}
	endpoint := func(w *spanWindowStats, m map[string]string) *spanEndpointStats {
		name, kind := m[l.SpanName], a.endpointKindOf(m[l.SpanKind])
		k := name + "\x00" + kind
		e, ok := w.Endpoints[k]
		if !ok {
			e = &spanEndpointStats{Name: name, Kind: kind}
			w.Endpoints[k] = e
		}
		return e
	}
	for _, r := range calls {
		v := safeFloat(r.Value.Float())
		if v <= 0 {
			continue
		}
		w := window(r.Metric)
		e := endpoint(w, r.Metric)
		w.Requests += v
		e.Requests += v
		if r.Metric[l.StatusCode] == a.otelCfg.StatusCodes.Error {
			w.Errors += v
			e.Errors += v
		}
	}
	buckets := map[string][]promBucket{}
	for _, r := range latency {
		v := r.Value.Float()
		if le, ok := r.Metric[l.Le]; ok {
			b, err := strconv.ParseFloat(le, 64)
			if err != nil {
				continue
			}
			buckets[r.Metric[spanWindowLabel]] = append(buckets[r.Metric[spanWindowLabel]], promBucket{le: b, count: safeFloat(v)})
			continue
		}
		if !isValidMetricValue(v) {
			continue
		}
		w := window(r.Metric)
		e := endpoint(w, r.Metric)
		e.P95Ms = toMs(v, durationUnit)
		e.HasP95 = true
	}
	for key, bs := range buckets {
		w := window(map[string]string{spanWindowLabel: key})
		p50, p95, p99 := bucketQuantile(0.5, bs), bucketQuantile(0.95, bs), bucketQuantile(0.99, bs)
		if math.IsNaN(p95) {
			continue
		}
		w.P50Ms, w.P95Ms, w.P99Ms = toMs(safeFloat(p50), durationUnit), toMs(p95, durationUnit), toMs(safeFloat(p99), durationUnit)
		w.HasLatency = true
	}
	return out
}

// promBucket is one cumulative histogram bucket: count observations at or below le.
type promBucket struct {
	le    float64
	count float64
}

// bucketQuantile is PromQL's histogram_quantile over one histogram: linear interpolation in
// the bucket the rank falls in, the highest finite bound when it falls in the +Inf bucket.
// NaN when there is no +Inf bucket or no observations.
func bucketQuantile(q float64, in []promBucket) float64 {
	if len(in) < 2 || q < 0 || q > 1 {
		return math.NaN()
	}
	bs := append([]promBucket(nil), in...)
	sort.Slice(bs, func(i, j int) bool { return bs[i].le < bs[j].le })
	if !math.IsInf(bs[len(bs)-1].le, 1) {
		return math.NaN()
	}
	// Counts from increase() can dip by float noise; a histogram is never decreasing.
	for i := 1; i < len(bs); i++ {
		if bs[i].count < bs[i-1].count {
			bs[i].count = bs[i-1].count
		}
	}
	total := bs[len(bs)-1].count
	if total <= 0 {
		return math.NaN()
	}
	rank := q * total
	b := sort.Search(len(bs)-1, func(i int) bool { return bs[i].count >= rank })
	if b == len(bs)-1 {
		return bs[len(bs)-2].le
	}
	if b == 0 && bs[0].le <= 0 {
		return bs[0].le
	}
	start, end, count := 0.0, bs[b].le, bs[b].count
	if b > 0 {
		start = bs[b-1].le
		count -= bs[b-1].count
		rank -= bs[b-1].count
	}
	if count <= 0 {
		return end
	}
	return start + (end-start)*(rank/count)
}
