package plugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
	"golang.org/x/sync/semaphore"
)

// Span-metric mode: the service overview and the endpoint page from the span metrics Tempo's
// metrics-generator writes from every span, instead of TraceQL metrics, which read every raw
// span in the window: seconds for an hour of a busy service, tens of seconds over days, and
// nothing past the trace retention. Span metrics are request counts and latency histograms per
// step, which the metrics store keeps longer and its query cache answers from memory. They
// count every request too; only the percentiles become bucket estimates, interpolated the way
// TraceQL interpolates its own buckets (log2Quantile).
//
// Which windows: every window of at least spanMetricsMinWindow when the metrics store takes the
// `anchored` range modifier (caps.SpanMetrics.Anchored), in steps down to a minute; otherwise
// only windows longer than longRangeThreshold, in whole hours. Plain increase() extrapolates at
// each step's edges, which over minute steps miscounts sparse series badly; anchored increase()
// counts exactly what each step holds, so the steps add up to the window's total.
//
// What span metrics cannot say needs the traces: error groups with their examples, the span
// summary, which calls happen inside one endpoint's requests, who calls one endpoint, and the
// trace lists. Those cover the last longRangeTraceWindow of the window only (and nothing older
// than the trace retention), and the response says which window that is.
//
// The queries are range queries of `sum by (...) (increase(metric[step]))` with start and end
// on step boundaries, so the query frontend splits and caches them by day; the partial steps
// at either end of the window are one small instant query per metric (`@` evaluated at the
// end of each part). The points are summed here for the tables and kept per step for the
// charts (the timeline), so a long window's charts send no queries of their own. The handlers
// of one page (the overview, the change flags, the traffic shape) ask for the same windows at
// once; spanMetricsAnswers lets them share the answers.

const (
	// longRangeThreshold: longer windows read span metrics instead of TraceQL metrics even
	// when the metrics store cannot count exactly per step, and their trace lists and pods are
	// narrowed to the trace window.
	longRangeThreshold = 6 * time.Hour
	// spanMetricsMinWindow: shorter windows stay on TraceQL (a few minute steps say little).
	spanMetricsMinWindow = 5 * time.Minute
	// spanMetricsLag is how far behind now span metrics are complete: the metrics-generator
	// writes every 15 seconds or so, and a step it has not written yet would read low.
	spanMetricsLag = 30 * time.Second
	// longRangeTraceWindow is how much of a long window the trace-only parts cover, from its end.
	longRangeTraceWindow = 24 * time.Hour
	// spanMetricsMaxPoints caps the whole steps of a window: the charts' points.
	spanMetricsMaxPoints = 60
	// spanMetricsMinPart: a partial step shorter than this at either end of the window is left
	// out (increase() over less than a scrape interval or two is noise).
	spanMetricsMinPart = time.Minute
	// spanMetricsQueueBudget caps the requests a page has waiting in the query frontend at
	// once (a range query counts once per day it splits into). Mimir refuses a tenant's
	// requests past its queue limit (100 by default), and other panels share that queue.
	spanMetricsQueueBudget = 48
	// spanMetricsMaxResponse bounds one answer: per-endpoint latency buckets of a service with
	// thousands of span names run to several megabytes.
	spanMetricsMaxResponse = 64 << 20
	// spanPartLabel tags the instant query's series with the partial step they count.
	spanPartLabel = "apm_part"
	// spanMetricStatusRows caps the errors-by-status table.
	spanMetricStatusRows = 20
)

// isLongRange says whether a window is long: read from span metrics whatever the metrics
// store, with the trace-only parts narrowed to its end (traceOnlyWindow, narrowTraceList).
func isLongRange(from, to time.Time) bool { return to.Sub(from) > longRangeThreshold }

// spanMetricsWindow says whether a window is read from span metrics, given what the metrics
// store has: any window from spanMetricsMinWindow when it counts exactly per step, else long
// windows only. The target's names must also fit into PromQL (spanMetricTarget).
func spanMetricsWindow(caps queries.Capabilities, from, to time.Time) bool {
	if !spanMetricsDetected(caps) {
		return false
	}
	return isLongRange(from, to) || (caps.SpanMetrics.Anchored && to.Sub(from) >= spanMetricsMinWindow)
}

// spanMetricsSteps are the bucket widths a window can be read in: whole hours that divide a
// day, so every step boundary is also on the query frontend's day boundaries.
var spanMetricsSteps = []time.Duration{time.Hour, 2 * time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour}

// spanMetricsMinuteSteps are the finer widths an anchored read can use: whole minutes that
// divide a day, for the same reason.
var spanMetricsMinuteSteps = []time.Duration{
	time.Minute, 2 * time.Minute, 3 * time.Minute, 4 * time.Minute, 5 * time.Minute, 6 * time.Minute,
	10 * time.Minute, 12 * time.Minute, 15 * time.Minute, 20 * time.Minute, 30 * time.Minute,
}

// spanMetricsStep is the bucket width for a window: the finest step that gives at most
// spanMetricsMaxPoints whole steps. Anchored reads go down to a minute (a minute up to an
// hour, 6 minutes over 6 hours, 30 over a day); plain ones take whole hours only (hourly up to
// 60 hours, 3 hours over a week, 12 over 30 days), since plain increase() over short steps
// miscounts.
func spanMetricsStep(window time.Duration, anchored bool) time.Duration {
	steps := spanMetricsSteps
	if anchored {
		steps = append(append([]time.Duration(nil), spanMetricsMinuteSteps...), spanMetricsSteps...)
	}
	for _, s := range steps {
		if window/s <= spanMetricsMaxPoints {
			return s
		}
	}
	return steps[len(steps)-1]
}

// traceOnlyWindow is the part of a long window the trace-only sections cover: its last
// longRangeTraceWindow, no further back than Tempo keeps traces (tracesReach). ok is false when
// the traces cover none of it.
func traceOnlyWindow(from, to, now time.Time) (time.Time, time.Time, bool) {
	start := to.Add(-longRangeTraceWindow)
	if start.Before(from) {
		start = from
	}
	if oldest := now.Add(-tracesReach); start.Before(oldest) {
		start = oldest
	}
	if to.Sub(start) < time.Minute {
		return time.Time{}, time.Time{}, false
	}
	return start, to, true
}

// narrowTraceList is the window a trace list covers: the page's window, or for a long window
// the part traceOnlyWindow keeps (narrowed). ok is false when traces cover none of it.
func narrowTraceList(from, to, now time.Time) (tFrom, tTo time.Time, narrowed, ok bool) {
	if !isLongRange(from, to) {
		return from, to, false, true
	}
	tFrom, tTo, ok = traceOnlyWindow(from, to, now)
	return tFrom, tTo, true, ok
}

// smPart is a partial step at one end of the window: the dur before end.
type smPart struct {
	key string
	end time.Time
	dur time.Duration
}

// smPlan is how a window is cut into cacheable steps and partial ends.
type smPlan struct {
	from, to time.Time
	step     time.Duration
	// anchored reads every step with the `anchored` range modifier: exact counts.
	anchored bool
	// first and last are the range query's first and last points, on step boundaries; each
	// point counts the step before it. Zero when no whole step fits in the window.
	first, last time.Time
	parts       []smPart
}

// planSpanMetrics cuts [from, to] into whole steps of the window's step (spanMetricsStep),
// read anchored when the metrics store takes it.
func planSpanMetrics(from, to time.Time, anchored bool) smPlan {
	p := planSteps(from, to, spanMetricsStep(to.Sub(from), anchored))
	p.anchored = anchored
	return p
}

// spanMetricsEnd is where a span-metric read of [from, to] stops: spanMetricsLag before now at
// the latest, where the metrics are complete (the window's own end when that would leave
// nothing). It is cut to whole 15 seconds, so the handlers of one page load stop at the same
// time and share their answers (spanMetricsAnswers).
func spanMetricsEnd(from, to, now time.Time) time.Time {
	if end := now.Add(-spanMetricsLag).Truncate(15 * time.Second); to.After(end) && end.After(from) {
		return end
	}
	return to
}

// labelsPlan is the plan an hourly batch reads (smQuery.hourly): the window's own when its
// step is an hour or finer, else whole hours over the same window.
func labelsPlan(p smPlan) smPlan {
	if p.step <= time.Hour {
		return p
	}
	h := planSteps(p.from, p.to, time.Hour)
	h.anchored = p.anchored
	return h
}

// coveredSeconds is how much of the window the plan reads: its whole steps and the partial
// steps it keeps (one shorter than spanMetricsMinPart is left out). The window's length when
// the plan reads nothing.
func (p smPlan) coveredSeconds() float64 {
	var ms int64
	for _, b := range p.buckets() {
		ms += b.endMs - b.startMs
	}
	if ms <= 0 {
		return math.Max(1, p.to.Sub(p.from).Seconds())
	}
	return float64(ms) / 1000
}

// planSteps cuts [from, to] into whole steps on step boundaries (one range query) and the
// partial steps before the first and after the last boundary. Pure.
func planSteps(from, to time.Time, step time.Duration) smPlan {
	p := smPlan{from: from, to: to, step: step}
	s := int64(p.step / time.Second)
	f, t := from.Unix(), to.Unix()
	a0 := (f + s - 1) / s * s // first boundary at or after from
	aN := t / s * s           // last boundary at or before to
	if aN <= a0 {
		if to.Sub(from) >= spanMetricsMinPart {
			p.parts = []smPart{{key: "tail", end: to, dur: to.Sub(from)}}
		}
		return p
	}
	p.first, p.last = time.Unix(a0+s, 0), time.Unix(aN, 0)
	if head := time.Unix(a0, 0).Sub(from); head >= spanMetricsMinPart {
		p.parts = append(p.parts, smPart{key: "head", end: time.Unix(a0, 0), dur: head})
	}
	if tail := to.Sub(time.Unix(aN, 0)); tail >= spanMetricsMinPart {
		p.parts = append(p.parts, smPart{key: "tail", end: to, dur: tail})
	}
	return p
}

// fullSteps is how many whole steps the range query covers.
func (p smPlan) fullSteps() int {
	if p.first.IsZero() {
		return 0
	}
	return int(p.last.Sub(p.first)/p.step) + 1
}

// smQuery is one span-metric (or service-graph) query: metric{filter} summed by labels.
type smQuery struct {
	key    string
	metric string
	filter string
	by     []string
	// batch names the request the query is read in, with the other queries of that batch.
	batch string
	// hourly reads the query in hourly steps when the window's step is longer (labelsPlan):
	// for the few series whose time matters to the hour (when a label starts, a version's
	// first and last hour). Every query of a batch has the same hourly.
	hourly bool
}

// rangeSel is a range selector of d, anchored (exact per step) when asked.
func rangeSel(d time.Duration, anchored bool) string {
	if anchored {
		return fmt.Sprintf("[%ds] anchored", int64(d/time.Second))
	}
	return fmt.Sprintf("[%ds]", int64(d/time.Second))
}

func (q smQuery) rangeExpr(step time.Duration, anchored bool) string {
	return fmt.Sprintf(`sum by (%s) (increase(%s{%s}%s))`, strings.Join(q.by, ", "), q.metric, q.filter, rangeSel(step, anchored))
}

// partExpr counts one partial step, evaluated at its end and tagged with spanPartLabel.
func (q smQuery) partExpr(p smPart, anchored bool) string {
	return tagSeries(fmt.Sprintf(`sum by (%s) (increase(%s{%s}%s @ %d))`,
		strings.Join(q.by, ", "), q.metric, q.filter, rangeSel(p.dur, anchored), p.end.Unix()), spanPartLabel, p.key)
}

func tagSeries(expr, label, value string) string {
	return fmt.Sprintf(`label_replace(%s, "%s", "%s", "", "")`, expr, label, value)
}

// smBatch is the queries read in one request: each query's series tagged with its key
// (spanQueryLabel), the queries joined with `or`. Few requests keep the query frontend's queue
// short: it splits every range query into one request per day.
type smBatch struct {
	name    string
	hourly  bool
	queries []smQuery
}

// spanQueryLabel tags a batch's series with the key of the query they answer.
const spanQueryLabel = "apm_q"

func (b smBatch) rangeExpr(step time.Duration, anchored bool) string {
	legs := make([]string, 0, len(b.queries))
	for _, q := range b.queries {
		legs = append(legs, tagSeries(q.rangeExpr(step, anchored), spanQueryLabel, q.key))
	}
	return strings.Join(legs, " or ")
}

// partsExpr counts every partial step of every query in one instant query.
func (b smBatch) partsExpr(parts []smPart, anchored bool) string {
	legs := make([]string, 0, len(b.queries)*len(parts))
	for _, q := range b.queries {
		for _, p := range parts {
			legs = append(legs, tagSeries(q.partExpr(p, anchored), spanQueryLabel, q.key))
		}
	}
	return strings.Join(legs, " or ")
}

// batchQueries groups queries by batch, in the order the batches first appear. Pure.
func batchQueries(qs []smQuery) []smBatch {
	var out []smBatch
	index := map[string]int{}
	for _, q := range qs {
		i, ok := index[q.batch]
		if !ok {
			i = len(out)
			index[q.batch] = i
			out = append(out, smBatch{name: q.batch, hourly: q.hourly})
		}
		out[i].queries = append(out[i].queries, q)
	}
	return out
}

// smPoint is one bucket of a span-metric series: the count in (startMs, endMs].
type smPoint struct {
	startMs, endMs int64
	value          float64
}

type smSeries struct {
	labels map[string]string
	points []smPoint
}

// total is the series' sum over the window.
func (s smSeries) total() float64 {
	var v float64
	for _, p := range s.points {
		v += p.value
	}
	return v
}

// spanMetricsData holds each query's series, by query key.
type spanMetricsData map[string][]smSeries

func seriesLabels(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		if k != "__name__" && k != spanPartLabel && k != spanQueryLabel {
			out[k] = v
		}
	}
	return out
}

// rangeSeries reads a batch's range answer by query key: the point at T counts (T-step, T].
// Empty and invalid points are dropped.
func rangeSeries(res []queries.PromResult, step time.Duration) map[string][]smSeries {
	out := map[string][]smSeries{}
	stepMs := step.Milliseconds()
	for _, r := range res {
		s := smSeries{labels: seriesLabels(r.Metric)}
		for _, v := range r.Values {
			val := v.Float()
			if !isValidMetricValue(val) || val <= 0 {
				continue
			}
			end := v.Timestamp() * 1000
			s.points = append(s.points, smPoint{startMs: end - stepMs, endMs: end, value: val})
		}
		key := r.Metric[spanQueryLabel]
		out[key] = append(out[key], s)
	}
	return out
}

// partSeries reads a batch's partsExpr answer by query key.
func partSeries(res []queries.PromResult, parts []smPart) map[string][]smSeries {
	byKey := make(map[string]smPart, len(parts))
	for _, p := range parts {
		byKey[p.key] = p
	}
	out := map[string][]smSeries{}
	for _, r := range res {
		p, ok := byKey[r.Metric[spanPartLabel]]
		val := r.Value.Float()
		if !ok || !isValidMetricValue(val) || val <= 0 {
			continue
		}
		key := r.Metric[spanQueryLabel]
		out[key] = append(out[key], smSeries{
			labels: seriesLabels(r.Metric),
			points: []smPoint{{startMs: p.end.Add(-p.dur).UnixMilli(), endMs: p.end.UnixMilli(), value: val}},
		})
	}
	return out
}

func labelsKey(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(m[k])
		b.WriteByte(0)
	}
	return b.String()
}

// mergeSeries joins the range and partial answers of one query into one series per label set,
// points in time order.
func mergeSeries(in []smSeries) []smSeries {
	index := map[string]int{}
	var out []smSeries
	for _, s := range in {
		k := labelsKey(s.labels)
		i, ok := index[k]
		if !ok {
			index[k] = len(out)
			out = append(out, smSeries{labels: s.labels, points: append([]smPoint(nil), s.points...)})
			continue
		}
		out[i].points = append(out[i].points, s.points...)
	}
	for i := range out {
		pts := out[i].points
		sort.Slice(pts, func(a, b int) bool { return pts[a].startMs < pts[b].startMs })
	}
	return out
}

// spanMetricsMemo shares answers between the handlers of one page load, which ask for the same
// windows at once: a request waits for the same one already in flight, and an answer is kept
// for spanMetricsMemoTTL. A failed answer is not kept. The fetch runs detached from the request
// that started it (detachedContext), so its cancellation reaches no other caller.
type spanMetricsMemo struct {
	mu      sync.Mutex
	entries map[string]*spanMetricsMemoEntry
}

type spanMetricsMemoEntry struct {
	done chan struct{}
	res  []queries.PromResult
	err  error
	at   time.Time
}

const (
	spanMetricsMemoTTL  = time.Minute
	spanMetricsMemoSize = 256
)

var spanMetricsAnswers = &spanMetricsMemo{entries: map[string]*spanMetricsMemoEntry{}}

// do answers key from the memo, or runs fetch. An empty key is never shared.
func (m *spanMetricsMemo) do(ctx context.Context, key string, fetch func(ctx context.Context) ([]queries.PromResult, error)) ([]queries.PromResult, error) {
	if key == "" {
		return fetch(ctx)
	}
	m.mu.Lock()
	if e, ok := m.entries[key]; ok && time.Since(e.at) < spanMetricsMemoTTL {
		m.mu.Unlock()
		select {
		case <-e.done:
			return e.res, e.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if len(m.entries) >= spanMetricsMemoSize {
		for k, e := range m.entries {
			if time.Since(e.at) >= spanMetricsMemoTTL {
				delete(m.entries, k)
			}
		}
	}
	e := &spanMetricsMemoEntry{done: make(chan struct{}), at: time.Now()}
	if len(m.entries) < spanMetricsMemoSize {
		m.entries[key] = e
	}
	m.mu.Unlock()
	fctx, cancel := detachedContext(ctx)
	e.res, e.err = fetch(fctx)
	cancel()
	close(e.done)
	if e.err != nil {
		m.mu.Lock()
		if m.entries[key] == e {
			delete(m.entries, key)
		}
		m.mu.Unlock()
	}
	return e.res, e.err
}

// spanMetricsMemoKey names the metrics store, org and response cap a request's answers may be
// shared within; "" (no sharing) when the client cannot say which store it is. The cap is part
// of it: an answer too large for one client's cap fails there, and must not reach a client with
// a larger one as that failure (nor the other way round).
func spanMetricsMemoKey(ctx context.Context, prom promQuerier) string {
	id, ok := prom.(interface{ Identity() string })
	if !ok || id.Identity() == "" {
		return ""
	}
	key := id.Identity() + "|" + httpHeaders(ctx).Get("X-Grafana-Org-Id")
	if c, ok := prom.(interface{ MaxResponseBytes() int64 }); ok {
		key += "|" + strconv.FormatInt(c.MaxResponseBytes(), 10)
	}
	return key
}

// spanMetricsRetryDelay is the first wait before asking again after the metrics store said its
// queue is full (it doubles each time).
var spanMetricsRetryDelay = time.Second

// querySpanMetrics runs one request, asking again up to twice when the query frontend's queue
// is full (429) or it is briefly unavailable (503).
func querySpanMetrics(ctx context.Context, run func() ([]queries.PromResult, error)) ([]queries.PromResult, error) {
	delay := spanMetricsRetryDelay
	for attempt := 1; ; attempt++ {
		res, err := run()
		var se *queries.HTTPStatusError
		if err == nil || attempt == 3 || !errors.As(err, &se) || (se.Status != http.StatusTooManyRequests && se.Status != http.StatusServiceUnavailable) {
			return res, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(delay):
		}
		delay *= 2
	}
}

// daySplits is how many requests the query frontend splits the plan's range query into (one
// per UTC day its points fall on): what the query costs of spanMetricsQueueBudget.
func daySplits(p smPlan) int64 {
	if p.first.IsZero() {
		return 1
	}
	const day = 24 * 60 * 60
	return p.last.Unix()/day - p.first.Unix()/day + 1
}

// runSpanMetricQueries reads every batch: one range query over the plan's whole steps (or
// hours, for an hourly batch: labelsPlan) and one instant query for the partial steps, in parallel within
// spanMetricsQueueBudget. failed holds the keys of the queries of the batches with a request
// that did not answer (their series are dropped).
func runSpanMetricQueries(ctx context.Context, prom promQuerier, qs []smQuery, windowPlan smPlan, logger log.Logger) (spanMetricsData, []string) {
	memo := spanMetricsMemoKey(ctx, prom)
	shared := func(parts ...string) string {
		if memo == "" {
			return ""
		}
		return memo + "|" + strings.Join(parts, "|")
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	budget := semaphore.NewWeighted(spanMetricsQueueBudget)
	collected := map[string][]smSeries{}
	failed := map[string]bool{}
	run := func(b smBatch, cost int64, fetch func() (map[string][]smSeries, error)) {
		defer wg.Done()
		if err := budget.Acquire(ctx, min(cost, spanMetricsQueueBudget)); err != nil {
			mu.Lock()
			failed[b.name] = true
			mu.Unlock()
			return
		}
		defer budget.Release(min(cost, spanMetricsQueueBudget))
		s, err := fetch()
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			logger.Warn("span metric query failed", "batch", b.name, "error", err)
			failed[b.name] = true
			return
		}
		for key, series := range s {
			collected[key] = append(collected[key], series...)
		}
	}
	hourly := labelsPlan(windowPlan)
	for _, b := range batchQueries(qs) {
		plan := windowPlan
		if b.hourly {
			plan = hourly
		}
		if !plan.first.IsZero() {
			wg.Add(1)
			go run(b, daySplits(plan), func() (map[string][]smSeries, error) {
				expr := b.rangeExpr(plan.step, plan.anchored)
				key := shared("range", expr, plan.first.Format(time.RFC3339), plan.last.Format(time.RFC3339), plan.step.String())
				res, err := spanMetricsAnswers.do(ctx, key, func(ctx context.Context) ([]queries.PromResult, error) {
					return querySpanMetrics(ctx, func() ([]queries.PromResult, error) {
						return prom.RangeQuery(ctx, expr, plan.first, plan.last, plan.step)
					})
				})
				if err != nil {
					return nil, err
				}
				return rangeSeries(res, plan.step), nil
			})
		}
		if len(plan.parts) > 0 {
			wg.Add(1)
			go run(b, 1, func() (map[string][]smSeries, error) {
				expr := b.partsExpr(plan.parts, plan.anchored)
				res, err := spanMetricsAnswers.do(ctx, shared("instant", expr, plan.to.Format(time.RFC3339)), func(ctx context.Context) ([]queries.PromResult, error) {
					return querySpanMetrics(ctx, func() ([]queries.PromResult, error) {
						return prom.InstantQuery(ctx, expr, plan.to)
					})
				})
				if err != nil {
					return nil, err
				}
				return partSeries(res, plan.parts), nil
			})
		}
	}
	wg.Wait()
	data := spanMetricsData{}
	var failedKeys []string
	for _, q := range qs {
		if failed[q.batch] {
			failedKeys = append(failedKeys, q.key)
			continue
		}
		data[q.key] = mergeSeries(collected[q.key])
	}
	return data, failedKeys
}

// spanMetricSections names the page sections each span-metric query feeds.
var spanMetricSections = map[string][]string{
	"smCalls":          {"summary", "endpoints"},
	"smLatency":        {"summary", "endpoints"},
	"smTime":           {"endpoints", "calls out"},
	"smVersions":       {"versions"},
	"smVersionLatency": {"versions"},
	"smStatus":         {"errors by status"},
	"smOutCalls":       {"calls out"},
	"smOutLatency":     {"calls out"},
	"smOutTime":        {"calls out"},
	"sgCalls":          {"callers"},
	"sgFailed":         {"callers"},
	"sgLatency":        {"callers"},
}

// sectionOrder is the page order of the sections, for Incomplete.
var sectionOrder = []string{"summary", "endpoints", "callers", "calls out", "versions", "errors by status", "error groups", "span summary"}

// orderSections lists the sections in hit in page order. Pure.
func orderSections(hit map[string]bool) []string {
	var out []string
	for _, s := range sectionOrder {
		if hit[s] {
			out = append(out, s)
		}
	}
	return out
}

// longRangeIncomplete names the sections left incomplete by failed span-metric queries and
// failed trace-window queries. In a long window the trace queries' request count and total
// time only scale the trace-only sections. Pure.
func longRangeIncomplete(smFailed, traceFailed []string) []string {
	hit := map[string]bool{}
	for _, k := range smFailed {
		for _, s := range spanMetricSections[k] {
			hit[s] = true
		}
	}
	for _, k := range traceFailed {
		switch k {
		case "count":
			hit["callers"], hit["calls out"], hit["span summary"] = true, true, true
		case "totalTime":
			hit["calls out"], hit["span summary"] = true, true
		default:
			for _, s := range incompleteSections([]string{k}) {
				hit[s] = true
			}
		}
	}
	return orderSections(hit)
}

// traceOnlyKeys are the TraceQL queries a long window still runs, over the trace window: the
// error groups when asked for, and for one endpoint its callers, its calls out and the span
// summary (span metrics cannot tell which calls happen inside which endpoint's requests), with
// the request count and total time they are relative to.
func traceOnlyKeys(scope detailScope) map[string]bool {
	keys := map[string]bool{}
	if scope.errorGroups {
		for k := range errorGroupQueries {
			keys[k] = true
		}
	}
	if !scope.service {
		for _, k := range []string{"count", "totalTime", "upCount", "upErrors", "upP95", "downCount", "downErrors", "downP95", "downTime",
			"spDownCount", "spDownTime", "spDownErrors", "spUpCount", "spUpTime", "spUpErrors"} {
			keys[k] = true
		}
	}
	return keys
}

// traceOnlySections names the sections traceOnlyKeys fill, in page order.
func traceOnlySections(scope detailScope) []string {
	hit := map[string]bool{}
	if scope.errorGroups {
		hit["error groups"] = true
	}
	if !scope.service {
		hit["callers"], hit["calls out"], hit["span summary"] = true, true, true
	}
	return orderSections(hit)
}

// spanMetricTarget checks that the target's names can go into PromQL matchers.
func spanMetricTarget(t detailTarget) bool {
	if t.service == "" {
		return false
	}
	for _, v := range append([]string{t.service, t.namespace}, strings.Split(t.env, ",")...) {
		if _, err := queries.SanitizeLabel(strings.TrimSpace(v)); err != nil {
			return false
		}
	}
	return true
}

// spanMetricQueries lists the queries for a target: its requests by endpoint, version and
// status code (HTTP or gRPC); for the whole service also its calls out and its callers
// (service graph).
func (a *App) spanMetricQueries(caps queries.Capabilities, t detailTarget, serviceScope bool) []smQuery {
	l, kinds := a.otelCfg.Labels, a.otelCfg.SpanKinds
	sm := caps.SpanMetrics
	calls, buckets := sm.CallsMetric, sm.DurationMetric
	sums := strings.TrimSuffix(buckets, "_bucket") + "_sum"
	env := ""
	if m := envMatcher(l.DeploymentEnv, t.env); m != "" {
		env = ", " + m
	}
	base := a.otelCfg.ServiceFilter(t.service, t.namespace) + env
	req := base
	if serviceScope {
		req += fmt.Sprintf(`, %s=~"%s|%s"`, l.SpanKind, kinds.Server, kinds.Consumer)
	} else {
		kind := kinds.Server
		if t.kind == "consumer" {
			kind = kinds.Consumer
		}
		// PromQL string literals take Go's escapes.
		req += fmt.Sprintf(`, %s=%s, %s="%s"`, l.SpanName, strconv.Quote(t.endpoint), l.SpanKind, kind)
	}
	by := func(labels ...string) []string { return labels }
	qs := []smQuery{
		{key: "smCalls", batch: "requests", metric: calls, filter: req, by: by(l.SpanName, l.SpanKind, l.StatusCode)},
		{key: "smLatency", batch: "requests", metric: buckets, filter: req, by: by(l.SpanName, l.SpanKind, l.Le)},
		{key: "smTime", batch: "requests", metric: sums, filter: req, by: by(l.SpanName, l.SpanKind)},
		{key: "smVersionLatency", batch: "requests", metric: buckets, filter: req, by: by(l.ServiceVersion, l.Le)},
		{key: "smVersions", batch: "labels", hourly: true, metric: calls, filter: req, by: by(l.ServiceVersion, l.StatusCode)},
		{key: "smStatus", batch: "labels", hourly: true, metric: calls, filter: req, by: by(l.HTTPStatusCode, l.HTTPStatusCodeOld, l.RPCGRPCStatusCode, l.RPCSystem, l.StatusCode)},
	}
	out := base + fmt.Sprintf(`, %s=~"%s|%s"`, l.SpanKind, kinds.Client, kinds.Producer)
	if !serviceScope {
		// The whole service's call time, for the chart (an endpoint's own calls come from the traces).
		return append(qs, smQuery{key: "smOutTime", batch: "calls out", metric: sums, filter: out, by: by(l.DBSystem, l.ServerAddress, l.MessagingSystem)})
	}
	qs = append(qs,
		smQuery{key: "smOutCalls", batch: "calls out", metric: calls, filter: out, by: by(l.DBSystem, l.ServerAddress, l.MessagingSystem, l.StatusCode)},
		smQuery{key: "smOutLatency", batch: "calls out", metric: buckets, filter: out, by: by(l.DBSystem, l.ServerAddress, l.MessagingSystem, l.Le)},
		smQuery{key: "smOutTime", batch: "calls out", metric: sums, filter: out, by: by(l.DBSystem, l.ServerAddress, l.MessagingSystem)},
	)
	if !caps.ServiceGraph.Detected {
		return qs
	}
	// The service graph has no reliable namespace (an edge's dimensions come from whichever of
	// its two spans arrived last), so callers match the service by name, as connected.go does.
	sg, sgCfg := caps.ServiceGraph.Prefix, a.otelCfg.ServiceGraph
	if sg == "" {
		sg = a.serviceGraphPrefix()
	}
	server := fmt.Sprintf(`%s="%s"`, l.Server, t.service) + env
	return append(qs,
		smQuery{key: "sgCalls", batch: "callers", metric: sg + sgCfg.RequestTotal, filter: server, by: by(l.Client, l.ConnectionType)},
		smQuery{key: "sgFailed", batch: "callers", metric: sg + sgCfg.RequestFailedTotal, filter: server, by: by(l.Client, l.ConnectionType)},
		smQuery{key: "sgLatency", batch: "callers", metric: sg + sgCfg.RequestClientBucket, filter: server, by: by(l.Client, l.ConnectionType, l.Le)},
	)
}

// spanMetricsDetail is requestDetail from span metrics (spanMetricsWindow): the numbers from
// span metrics, the trace-only sections from TraceQL over traceOnlyWindow.
func (a *App) spanMetricsDetail(ctx context.Context, src detailSources, caps queries.Capabilities, t detailTarget, sel endpointSelectors, name, kind string, scope detailScope, from, to time.Time, logger log.Logger) EndpointDetailResponse {
	now := time.Now()
	if to.After(now) {
		to = now
	}
	plan := planSpanMetrics(from, spanMetricsEnd(from, to, now), caps.SpanMetrics.Anchored)
	qs := a.spanMetricQueries(caps, t, scope.service)
	tFrom, tTo, traceOK := traceOnlyWindow(from, to, now)
	var traceQs []endpointQuery
	if traceOK && src.tempo != nil {
		keep := traceOnlyKeys(scope)
		for _, q := range buildEndpointQueries(sel, scope.service) {
			if keep[q.key] {
				traceQs = append(traceQs, q)
			}
		}
	}

	var data spanMetricsData
	var smFailed []string
	trace := endpointResults{series: map[string][]tmSeries{}}
	tStep := metricsStep(tFrom, tTo)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		data, smFailed = runSpanMetricQueries(ctx, src.prom, qs, plan, logger)
	}()
	if len(traceQs) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			trace = runEndpointQueries(ctx, src.tempo, traceQs, tFrom, tTo, tStep, logger)
		}()
	}
	wg.Wait()
	if len(smFailed) == len(qs) {
		return emptyEndpointDetail(name, kind, "The metrics store did not answer the span-metric queries")
	}

	resp := a.assembleSpanMetricsDetail(name, kind, data, plan, caps.SpanMetrics.DurationUnit, scope.service)
	resp.TraceSections = traceOnlySections(scope)
	if traceOK {
		resp.TraceFrom, resp.TraceTo = tFrom.UnixMilli(), tTo.UnixMilli()
		resp.BucketMs = tStep.Milliseconds()
		applyTraceOnly(&resp, trace.series, tFrom, tTo, tStep, scope)
	}
	resp.Incomplete = longRangeIncomplete(smFailed, trace.failed)
	if len(resp.Incomplete) > 0 {
		resp.Note = "No answer for: " + strings.Join(resp.Incomplete, ", ")
	}
	if traceOK && scope.errorGroups && src.tempo != nil {
		a.attachErrorExamples(ctx, src.tempo, sel, &resp, scope.service, tFrom, tTo, logger)
	}
	return resp
}

// applyTraceOnly fills the trace-only sections from the trace-window queries over [from, to]
// (step: the range queries'). Callers' and calls' rates are over that window, and calls per
// request and shares of time are relative to the requests in it. Pure.
func applyTraceOnly(resp *EndpointDetailResponse, r map[string][]tmSeries, from, to time.Time, step time.Duration, scope detailScope) {
	secs := to.Sub(from).Seconds()
	if secs <= 0 {
		secs = 1
	}
	if scope.errorGroups {
		resp.Errors = buildErrorGroups(
			windowPoints(r["errSelf"], from, to, step), windowPoints(r["errInner"], from, to, step),
			exactTotals(r, "errSelfTotal"), exactTotals(r, "errInnerTotal"), to)
	}
	if scope.service {
		return
	}
	count, totalTime := firstValue(r["count"]), firstValue(r["totalTime"])
	resp.Upstreams = buildUpstreams(r, secs)
	var traced float64
	for _, u := range resp.Upstreams {
		traced += u.Calls
	}
	if count > traced {
		resp.Summary.UntracedRate = (count - traced) / secs
	}
	resp.Downstreams = buildDownstreams(r, count, totalTime, secs)
	resp.SpansDownstream = buildSpanRows(r["spDownCount"], r["spDownTime"], r["spDownErrors"], count, totalTime, false)
	resp.SpansUpstream = buildSpanRows(r["spUpCount"], r["spUpTime"], r["spUpErrors"], count, totalTime, true)
}

// histogram accumulates latency buckets (le → count over the window).
type histogram map[float64]float64

func (h histogram) add(leLabel string, v float64) {
	le, err := strconv.ParseFloat(leLabel, 64)
	if err != nil || math.IsNaN(le) {
		return
	}
	h[le] += v
}

// quantiles returns p50, p95 and p99 in milliseconds. One past the highest finite bucket reads
// as that bucket's bound (see LatencyCapMs).
func (h histogram) quantiles(unit string) (p50, p95, p99 float64) {
	if len(h) == 0 {
		return 0, 0, 0
	}
	bs := make([]promBucket, 0, len(h))
	for le, c := range h {
		bs = append(bs, promBucket{le: le, count: c})
	}
	out := [3]float64{}
	for i, q := range []float64{0.5, 0.95, 0.99} {
		v, _ := spanMetricQuantile(q, bs)
		out[i] = toMs(v, unit)
	}
	return out[0], out[1], out[2]
}

// spanMetricQuantile is log2Quantile (Tempo's TraceQL quantile: the rank rounded up to a whole
// sample, exponential interpolation inside power-of-two buckets) over cumulative Prometheus
// buckets such as span metrics' latency histogram, in the histogram's unit. Every bucket takes
// part, empty ones too, so a value is interpolated between its own bucket's bounds. A
// quantile past the highest finite bucket answers that bucket's bound, as PromQL's
// histogram_quantile does, and capped says the true value is higher. Pure.
func spanMetricQuantile(q float64, cumulative []promBucket) (v float64, capped bool) {
	if len(cumulative) == 0 || math.IsNaN(q) || q < 0 || q > 1 {
		return 0, false
	}
	b := append([]promBucket(nil), cumulative...)
	sort.Slice(b, func(i, j int) bool { return b[i].le < b[j].le })
	per := make([]LatencyBucket, 0, len(b))
	var prev, beyond, highest float64
	for _, x := range b {
		// Counts from increase() can dip by float noise; a cumulative histogram never decreases.
		c := math.Max(safeFloat(x.count), prev)
		n := c - prev
		prev = c
		if math.IsInf(x.le, 1) {
			beyond += n
			continue
		}
		if x.le <= 0 || math.IsNaN(x.le) {
			continue
		}
		highest = x.le
		per = append(per, LatencyBucket{LeMs: x.le, Count: n})
	}
	// Trailing empty buckets would leave the rank search nothing to land in.
	for len(per) > 0 && per[len(per)-1].Count <= 0 {
		per = per[:len(per)-1]
	}
	finite := sumBuckets(per)
	total := finite + beyond
	if total <= 0 {
		return 0, false
	}
	rank := math.Max(1, math.Ceil(q*total))
	if beyond > 0 && rank > finite {
		return highest, true
	}
	if len(per) == 0 {
		return 0, false
	}
	// Counts from increase() are not whole: never rank past the last sample.
	return log2QuantileAt(math.Min(rank, finite), per), false
}

// highestFiniteMs is the histogram's highest finite bucket bound, in milliseconds.
func (h histogram) highestFiniteMs(unit string) float64 {
	var hi float64
	for le := range h {
		if !math.IsInf(le, 1) && le > hi {
			hi = le
		}
	}
	return toMs(hi, unit)
}

// assembleSpanMetricsDetail turns the span-metric series into the page payload. Pure, for
// tests.
func (a *App) assembleSpanMetricsDetail(name, kind string, d spanMetricsData, plan smPlan, unit string, serviceScope bool) EndpointDetailResponse {
	l := a.otelCfg.Labels
	resp := emptyEndpointDetail(name, kind, "")
	resp.Mode = "traceql"
	resp.Source = "spanmetrics"
	resp.MetricsStepMs = plan.step.Milliseconds()
	// Rates are over the part of the window the counts cover.
	secs := plan.coveredSeconds()
	toSec := func(v float64) float64 { return toMs(v, unit) / 1000 }

	// The requests, per endpoint and in all.
	type endpointAcc struct {
		row  ServiceEndpointRow
		hist histogram
	}
	endpoints := map[string]*endpointAcc{}
	endpointOf := func(m map[string]string) *endpointAcc {
		n, k := m[l.SpanName], a.endpointKindOf(m[l.SpanKind])
		key := n + "\x00" + k
		e, ok := endpoints[key]
		if !ok {
			e = &endpointAcc{row: ServiceEndpointRow{Name: n, Kind: k}, hist: histogram{}}
			endpoints[key] = e
		}
		return e
	}
	var requests, errs float64
	all := histogram{}
	for _, s := range d["smCalls"] {
		v := s.total()
		e := endpointOf(s.labels)
		e.row.Requests += v
		requests += v
		if s.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error {
			e.row.Errors += v
			errs += v
		}
	}
	for _, s := range d["smLatency"] {
		v := s.total()
		endpointOf(s.labels).hist.add(s.labels[l.Le], v)
		all.add(s.labels[l.Le], v)
	}
	for _, s := range d["smTime"] {
		endpointOf(s.labels).row.TotalSec += toSec(s.total())
	}
	resp.Summary = EndpointSummary{Requests: requests, Errors: errs, Rate: requests / secs, ErrorRate: pct(errs, requests)}
	resp.Summary.P50Ms, resp.Summary.P95Ms, resp.Summary.P99Ms = all.quantiles(unit)
	resp.LatencyCapMs = all.highestFiniteMs(unit)
	resp.Latency = all.distribution(unit)

	if serviceScope {
		rows := make([]ServiceEndpointRow, 0, len(endpoints))
		for _, e := range endpoints {
			if e.row.Requests <= 0 {
				continue
			}
			row := e.row
			row.Rate = row.Requests / secs
			row.ErrorRate = pct(row.Errors, row.Requests)
			row.P50Ms, row.P95Ms, row.P99Ms = e.hist.quantiles(unit)
			rows = append(rows, row)
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].TotalSec != rows[j].TotalSec {
				return rows[i].TotalSec > rows[j].TotalSec
			}
			return rows[i].Name < rows[j].Name
		})
		resp.Endpoints = rows

		// Client spans outside requests (background jobs) count too, so a peer's time is
		// shown as its share of all the time spent in calls out, not of request time.
		peers := a.spanMetricPeers(d, unit)
		var callTime float64
		for _, s := range peers["downTime"] {
			callTime += finite(s.Value)
		}
		resp.Downstreams = buildDownstreams(peers, 0, callTime, secs)
		resp.CallShares = true
		resp.Upstreams = buildUpstreams(a.serviceGraphCallers(d), secs)
		if _, ok := d["sgCalls"]; ok {
			var traced float64
			for _, u := range resp.Upstreams {
				traced += u.Calls
			}
			if requests > traced {
				resp.Summary.UntracedRate = (requests - traced) / secs
			}
		}
	}

	resp.Versions, resp.VersionsFrom = a.spanMetricVersions(d["smVersions"], d["smVersionLatency"], plan, unit)
	resp.ErrorsByStatus, resp.StatusCodesFrom = a.spanMetricStatusErrors(d["smStatus"], plan)
	var rows []ServiceEndpointRow
	if serviceScope {
		rows = resp.Endpoints
	}
	resp.Timeline = a.spanMetricsTimeline(d, plan, unit, rows)
	return resp
}

// spanMetricPeers turns the service's client and producer spans into the downstream series
// buildDownstreams reads (TraceQL's label names, durations in seconds).
func (a *App) spanMetricPeers(d spanMetricsData, unit string) map[string][]tmSeries {
	l := a.otelCfg.Labels
	peer := func(m map[string]string) map[string]string {
		return map[string]string{"span.db.system": m[l.DBSystem], "span.server.address": m[l.ServerAddress], "span.messaging.system": m[l.MessagingSystem]}
	}
	out := map[string][]tmSeries{}
	for _, s := range d["smOutCalls"] {
		ts := tmSeries{Labels: peer(s.labels), Value: s.total()}
		out["downCount"] = append(out["downCount"], ts)
		if s.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error {
			out["downErrors"] = append(out["downErrors"], ts)
		}
	}
	for _, s := range d["smOutTime"] {
		out["downTime"] = append(out["downTime"], tmSeries{Labels: peer(s.labels), Value: toMs(s.total(), unit) / 1000})
	}
	hists := map[string]histogram{}
	labels := map[string]map[string]string{}
	for _, s := range d["smOutLatency"] {
		p := peer(s.labels)
		k, _, _ := peerIdentity(p)
		if hists[k] == nil {
			hists[k], labels[k] = histogram{}, p
		}
		hists[k].add(s.labels[l.Le], s.total())
	}
	for k, h := range hists {
		_, p95, _ := h.quantiles(unit)
		out["downP95"] = append(out["downP95"], tmSeries{Labels: labels[k], Value: p95 / 1000})
	}
	return out
}

// serviceGraphCallers turns the service graph's edges into the upstream series buildUpstreams
// reads. Edges from a virtual node (requests with no traced caller) and to databases are not
// callers; a messaging edge's caller is a producer.
func (a *App) serviceGraphCallers(d spanMetricsData) map[string][]tmSeries {
	l := a.otelCfg.Labels
	caller := func(m map[string]string) (map[string]string, bool) {
		ct := m[l.ConnectionType]
		if m[l.Client] == "" || ct == "virtual_node" || ct == "database" {
			return nil, false
		}
		k := "client"
		if ct == "messaging_system" {
			k = "producer"
		}
		return map[string]string{"resource.service.name": m[l.Client], "kind": k}, true
	}
	out := map[string][]tmSeries{}
	for _, s := range d["sgCalls"] {
		if c, ok := caller(s.labels); ok {
			out["upCount"] = append(out["upCount"], tmSeries{Labels: c, Value: s.total()})
		}
	}
	for _, s := range d["sgFailed"] {
		if c, ok := caller(s.labels); ok {
			out["upErrors"] = append(out["upErrors"], tmSeries{Labels: c, Value: s.total()})
		}
	}
	hists := map[string]histogram{}
	labels := map[string]map[string]string{}
	for _, s := range d["sgLatency"] {
		c, ok := caller(s.labels)
		if !ok {
			continue
		}
		k := upstreamKey(c)
		if hists[k] == nil {
			hists[k], labels[k] = histogram{}, c
		}
		hists[k].add(s.labels[l.Le], s.total())
	}
	for k, h := range hists {
		// The service graph's durations are always in seconds.
		_, p95, _ := h.quantiles("s")
		out["upP95"] = append(out["upP95"], tmSeries{Labels: labels[k], Value: p95 / 1000})
	}
	return out
}

// labelCoverage finds when a label starts in the window: the start of the first bucket where a
// series carries it. partial is true when requests without it came before that (span metrics
// gained the label then); without such requests the label covers the window. ok is false when
// no series carries the label.
func labelCoverage(series []smSeries, label string) (startMs int64, partial, ok bool) {
	return coverageOf(series, func(s smSeries) bool { return s.labels[label] != "" })
}

// coverageOf is labelCoverage for what has tells about a series: whether it carries the
// information the label would (the status, for instance, which several labels hold).
func coverageOf(series []smSeries, has func(smSeries) bool) (startMs int64, partial, ok bool) {
	startMs = math.MaxInt64
	for _, s := range series {
		if !has(s) || len(s.points) == 0 {
			continue
		}
		if s.points[0].startMs < startMs {
			startMs = s.points[0].startMs
		}
	}
	if startMs == math.MaxInt64 {
		return 0, false, false
	}
	for _, s := range series {
		if has(s) {
			continue
		}
		for _, p := range s.points {
			if p.startMs < startMs {
				return startMs, true, true
			}
		}
	}
	return startMs, false, true
}

// countsFor is whether a bucket of a series counts for a label that starts at coverage: every
// bucket of a series with the label, and the buckets of the series without it from the bucket
// after the first covered one on (before, and in the bucket the label started, a missing
// label means the metrics did not have it yet).
func countsFor(hasLabel bool, p smPoint, coverage int64) bool {
	return hasLabel || p.startMs > coverage
}

// spanMetricVersions builds the versions table from requests by service version. It covers
// only the part of the window where span metrics carry the version: fromMs is when that part
// starts, 0 when it is the whole window.
func (a *App) spanMetricVersions(calls, latency []smSeries, plan smPlan, unit string) (out []EndpointVersion, fromMs int64) {
	l := a.otelCfg.Labels
	out = []EndpointVersion{}
	coverage, partial, ok := labelCoverage(calls, l.ServiceVersion)
	if !ok {
		return out, 0
	}
	if partial {
		fromMs = coverage
	}
	versionName := func(v string) string {
		if v == "" {
			return "unknown"
		}
		return v
	}
	byVersion := map[string]*EndpointVersion{}
	errsBy := map[string]float64{}
	var lastEnd int64
	for _, s := range calls {
		raw := s.labels[l.ServiceVersion]
		name := versionName(raw)
		for _, p := range s.points {
			if !countsFor(raw != "", p, coverage) {
				continue
			}
			v, seen := byVersion[name]
			if !seen {
				v = &EndpointVersion{Version: name, FirstSeen: p.startMs, LastSeen: p.endMs}
				byVersion[name] = v
			}
			v.Requests += p.value
			if p.startMs < v.FirstSeen {
				v.FirstSeen = p.startMs
			}
			if p.endMs > v.LastSeen {
				v.LastSeen = p.endMs
			}
			if p.endMs > lastEnd {
				lastEnd = p.endMs
			}
			if s.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error {
				errsBy[name] += p.value
			}
		}
	}
	hists := map[string]histogram{}
	for _, s := range latency {
		raw := s.labels[l.ServiceVersion]
		name := versionName(raw)
		var v float64
		for _, p := range s.points {
			if countsFor(raw != "", p, coverage) {
				v += p.value
			}
		}
		if hists[name] == nil {
			hists[name] = histogram{}
		}
		hists[name].add(s.labels[l.Le], v)
	}
	// The rate is over the part of the window the version label covers: all of it, unless the
	// label started mid-window (partial). The first request is not where that part starts: a
	// service quiet until the last hour of a day did not serve 24 times its rate.
	secs := plan.coveredSeconds()
	if partial {
		secs = float64(plan.to.UnixMilli()-coverage) / 1000
	}
	if secs <= 0 {
		secs = 1
	}
	for name, v := range byVersion {
		if v.Requests <= 0 {
			continue
		}
		v.Rate = v.Requests / secs
		v.ErrorRate = pct(errsBy[name], v.Requests)
		v.Active = v.LastSeen == lastEnd
		if h := hists[name]; h != nil {
			_, v.P95Ms, _ = h.quantiles(unit)
		}
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].Requests > out[j].Requests
	})
	return out, fromMs
}

// spanMetricStatusErrors counts the failed requests by status code, HTTP or gRPC (series read
// in hours), with one bucket per whole step of the window's plan from the step the status code
// starts in. It covers only the part of the window where span metrics carry the status code:
// fromMs is when that part starts, 0 when it is the whole window. Failed requests without a
// status code are the row with an empty code (protocol "grpc" for gRPC requests); when no
// series carries one, that row holds every failed request of the window.
func (a *App) spanMetricStatusErrors(series []smSeries, plan smPlan) (out []EndpointStatusErrors, fromMs int64) {
	l := a.otelCfg.Labels
	coverage, partial, ok := coverageOf(series, a.hasStatus)
	if !ok {
		// No series carries a status code: the failed requests are all "no status code", not
		// "no failed requests".
		coverage = math.MinInt64
	}
	if partial {
		fromMs = coverage
	}
	// Sparkline buckets: the plan's whole steps from the one the status code starts in.
	stepMs := plan.step.Milliseconds()
	firstStart, lastEnd := int64(0), int64(0)
	n := 0
	if steps := plan.fullSteps(); steps > 0 {
		firstStart, lastEnd = plan.first.UnixMilli()-stepMs, plan.last.UnixMilli()
		skip := 0
		if coverage > firstStart {
			skip = int((coverage - firstStart) / stepMs)
		}
		if skip < steps {
			firstStart += int64(skip) * stepMs
			n = steps - skip
		}
	}
	byCode := map[[2]string]*EndpointStatusErrors{}
	for _, s := range series {
		if s.labels[l.StatusCode] != a.otelCfg.StatusCodes.Error {
			continue
		}
		code, protocol := a.spanStatus(s.labels)
		for _, p := range s.points {
			if !countsFor(code != "" || protocol != "", p, coverage) {
				continue
			}
			key := [2]string{protocol, code}
			row, seen := byCode[key]
			if !seen {
				row = &EndpointStatusErrors{StatusCode: code, Protocol: protocol, Buckets: make([]float64, n)}
				byCode[key] = row
			}
			row.Count += p.value
			if n > 0 && p.startMs >= firstStart && p.endMs <= lastEnd {
				row.Buckets[(p.startMs-firstStart)/stepMs] += p.value
			}
		}
	}
	out = []EndpointStatusErrors{}
	for _, row := range byCode {
		if row.Count > 0 {
			out = append(out, *row)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].Protocol != out[j].Protocol {
			return out[i].Protocol < out[j].Protocol
		}
		return out[i].StatusCode < out[j].StatusCode
	})
	if len(out) > spanMetricStatusRows {
		out = out[:spanMetricStatusRows]
	}
	return out, fromMs
}
