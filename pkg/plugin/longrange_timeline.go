package plugin

import (
	"math"
	"sort"
	"strconv"
)

// The charts of a long window, from the span-metric answers the tables are built from: the
// page draws them without querying anything itself, so a cold first load reads every series
// once.

// ChartSeries is one line or bar series of a long-window chart: a value per timeline bucket, null where
// the bucket has no data.
type ChartSeries struct {
	Name   string     `json:"name"`
	Values []*float64 `json:"values"`
}

// SpanMetricsTimeline is a span-metric answer per bucket, for the charts of a long window.
type SpanMetricsTimeline struct {
	// Times are the buckets' starts (unix ms) and Seconds their lengths: the whole steps, and
	// the partial steps at the window's ends.
	Times   []int64   `json:"times"`
	Seconds []float64 `json:"seconds"`
	// Requests (those that did not fail) and Errors are per second.
	Requests []float64 `json:"requests"`
	Errors   []float64 `json:"errors"`
	// Latency are p50, p75, p90, p95 and p99 in milliseconds, named "0.5" to "0.99".
	Latency []ChartSeries `json:"latency"`
	// ErrorsByStatus are failed requests per second by status code, named by statusName ("500",
	// "13 INTERNAL", "no status code (gRPC)", "" for none), from the response's statusCodesFrom
	// on.
	ErrorsByStatus []ChartSeries `json:"errorsByStatus"`
	// CallTime is the seconds the whole service spent in calls out per bucket, by peer: every
	// client and producer span, background jobs included.
	CallTime []ChartSeries `json:"callTime"`
	// Requests and failed requests per second and p95 in ms by version, from versionsFrom on.
	VersionRequests []ChartSeries `json:"versionRequests"`
	VersionErrors   []ChartSeries `json:"versionErrors"`
	VersionP95      []ChartSeries `json:"versionP95"`
	// The service's endpoints the endpoints table ranks first: by requests, by p95 and by
	// errors (service overview only).
	TopRequests []ChartSeries `json:"topRequests,omitempty"`
	TopP95      []ChartSeries `json:"topP95,omitempty"`
	TopErrors   []ChartSeries `json:"topErrors,omitempty"`
}

// timelinePercentiles are the latency chart's lines.
var timelinePercentiles = []float64{0.5, 0.75, 0.9, 0.95, 0.99}

const timelineTop = 5

// smBucket is one timeline bucket: (startMs, endMs].
type smBucket struct{ startMs, endMs int64 }

// buckets lists the plan's buckets in time order: the head part, the whole steps, the tail.
func (p smPlan) buckets() []smBucket {
	var head, tail []smBucket
	for _, part := range p.parts {
		b := smBucket{part.end.Add(-part.dur).UnixMilli(), part.end.UnixMilli()}
		if part.key == "head" {
			head = append(head, b)
		} else {
			tail = append(tail, b)
		}
	}
	out := head
	if !p.first.IsZero() {
		stepMs := p.step.Milliseconds()
		for t := p.first.UnixMilli(); t <= p.last.UnixMilli(); t += stepMs {
			out = append(out, smBucket{t - stepMs, t})
		}
	}
	return append(out, tail...)
}

// timelineGrid finds the bucket a point falls in.
type timelineGrid []smBucket

// at is the index of the bucket holding the point's start, -1 when none does.
func (g timelineGrid) at(p smPoint) int {
	i := sort.Search(len(g), func(i int) bool { return g[i].startMs > p.startMs }) - 1
	if i < 0 || p.startMs >= g[i].endMs {
		return -1
	}
	return i
}

func (g timelineGrid) seconds() []float64 {
	out := make([]float64, len(g))
	for i, b := range g {
		out[i] = math.Max(1, float64(b.endMs-b.startMs)/1000)
	}
	return out
}

// seriesBuilder sums points per bucket for named series, in first-seen order.
type seriesBuilder struct {
	grid  timelineGrid
	names []string
	sums  map[string][]float64
}

func newSeriesBuilder(grid timelineGrid) *seriesBuilder {
	return &seriesBuilder{grid: grid, sums: map[string][]float64{}}
}

func (b *seriesBuilder) add(name string, p smPoint) {
	i := b.grid.at(p)
	if i < 0 {
		return
	}
	if _, ok := b.sums[name]; !ok {
		b.names = append(b.names, name)
		b.sums[name] = make([]float64, len(b.grid))
	}
	b.sums[name][i] += p.value
}

// series renders every series, each value divided by div[i] (nil: as is), 0 in buckets without
// data. Busiest first.
func (b *seriesBuilder) series(div []float64) []ChartSeries {
	out := make([]ChartSeries, 0, len(b.names))
	totals := map[string]float64{}
	for _, name := range b.names {
		s := ChartSeries{Name: name, Values: make([]*float64, len(b.grid))}
		for i, v := range b.sums[name] {
			totals[name] += v
			if div != nil {
				v /= div[i]
			}
			s.Values[i] = &v
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return totals[out[i].Name] > totals[out[j].Name] })
	return out
}

// histogramSeries keeps a histogram per bucket and renders percentiles.
type histogramSeries struct {
	grid  timelineGrid
	hists []histogram
}

func newHistogramSeries(grid timelineGrid) *histogramSeries {
	return &histogramSeries{grid: grid, hists: make([]histogram, len(grid))}
}

func (h *histogramSeries) add(le string, p smPoint) {
	i := h.grid.at(p)
	if i < 0 {
		return
	}
	if h.hists[i] == nil {
		h.hists[i] = histogram{}
	}
	h.hists[i].add(le, p.value)
}

// percentile renders the q-quantile per bucket in milliseconds, null without data.
func (h *histogramSeries) percentile(name string, q float64, unit string) ChartSeries {
	s := ChartSeries{Name: name, Values: make([]*float64, len(h.grid))}
	for i, hist := range h.hists {
		if hist == nil {
			continue
		}
		bs := make([]promBucket, 0, len(hist))
		for le, c := range hist {
			bs = append(bs, promBucket{le: le, count: c})
		}
		if v, _ := spanMetricQuantile(q, bs); v > 0 {
			ms := toMs(v, unit)
			s.Values[i] = &ms
		}
	}
	return s
}

// spanMetricsTimeline builds the charts' series. rows are the endpoints table (service
// overview), for the top-endpoint charts. Pure, for tests.
func (a *App) spanMetricsTimeline(d spanMetricsData, plan smPlan, unit string, rows []ServiceEndpointRow) *SpanMetricsTimeline {
	l := a.otelCfg.Labels
	grid := timelineGrid(plan.buckets())
	secs := grid.seconds()
	t := &SpanMetricsTimeline{Seconds: secs}
	for _, b := range grid {
		t.Times = append(t.Times, b.startMs)
	}
	isErr := func(m map[string]string) bool { return m[l.StatusCode] == a.otelCfg.StatusCodes.Error }

	requests, errs := make([]float64, len(grid)), make([]float64, len(grid))
	for _, s := range d["smCalls"] {
		for _, p := range s.points {
			if i := grid.at(p); i >= 0 {
				if isErr(s.labels) {
					errs[i] += p.value
				} else {
					requests[i] += p.value
				}
			}
		}
	}
	for i := range grid {
		requests[i] /= secs[i]
		errs[i] /= secs[i]
	}
	t.Requests, t.Errors = requests, errs

	all := newHistogramSeries(grid)
	for _, s := range d["smLatency"] {
		for _, p := range s.points {
			all.add(s.labels[l.Le], p)
		}
	}
	for _, q := range timelinePercentiles {
		t.Latency = append(t.Latency, all.percentile(strconv.FormatFloat(q, 'f', -1, 64), q, unit))
	}

	t.ErrorsByStatus = a.timelineStatusErrors(d["smStatus"], grid, secs)
	t.CallTime = a.timelineCallTime(d["smOutTime"], grid, unit)
	t.VersionRequests, t.VersionErrors, t.VersionP95 = a.timelineVersions(d["smVersions"], d["smVersionLatency"], grid, secs, unit)
	if rows != nil {
		t.TopRequests, t.TopP95, t.TopErrors = a.timelineTopEndpoints(d, grid, secs, unit, rows)
	}
	return t
}

// timelineStatusErrors charts the failed requests by status code like the table
// (spanMetricStatusErrors), each series named by statusName.
func (a *App) timelineStatusErrors(series []smSeries, grid timelineGrid, secs []float64) []ChartSeries {
	l := a.otelCfg.Labels
	b := newSeriesBuilder(grid)
	coverage, _, ok := coverageOf(series, a.hasStatus)
	if !ok {
		coverage = math.MinInt64 // no status code anywhere: every failed request is "no status code"
	}
	for _, s := range series {
		if s.labels[l.StatusCode] != a.otelCfg.StatusCodes.Error {
			continue
		}
		code, protocol := a.spanStatus(s.labels)
		for _, p := range s.points {
			if countsFor(code != "" || protocol != "", p, coverage) {
				b.add(statusName(code, protocol), p)
			}
		}
	}
	return b.series(secs)
}

func (a *App) timelineCallTime(series []smSeries, grid timelineGrid, unit string) []ChartSeries {
	l := a.otelCfg.Labels
	b := newSeriesBuilder(grid)
	for _, s := range series {
		_, name, _ := peerIdentity(map[string]string{
			"span.db.system": s.labels[l.DBSystem], "span.server.address": s.labels[l.ServerAddress], "span.messaging.system": s.labels[l.MessagingSystem],
		})
		for _, p := range s.points {
			b.add(name, smPoint{startMs: p.startMs, endMs: p.endMs, value: toMs(p.value, unit) / 1000})
		}
	}
	return b.series(nil)
}

// timelineVersions charts the versions like the table: from the hour span metrics carry the
// version on, a missing version before that left out.
func (a *App) timelineVersions(calls, latency []smSeries, grid timelineGrid, secs []float64, unit string) (requests, errs, p95 []ChartSeries) {
	l := a.otelCfg.Labels
	coverage, _, ok := labelCoverage(calls, l.ServiceVersion)
	if !ok {
		return []ChartSeries{}, []ChartSeries{}, []ChartSeries{}
	}
	name := func(v string) string {
		if v == "" {
			return "unknown"
		}
		return v
	}
	req, errB := newSeriesBuilder(grid), newSeriesBuilder(grid)
	for _, s := range calls {
		raw := s.labels[l.ServiceVersion]
		for _, p := range s.points {
			if !countsFor(raw != "", p, coverage) {
				continue
			}
			req.add(name(raw), p)
			if s.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error {
				errB.add(name(raw), p)
			}
		}
	}
	hists := map[string]*histogramSeries{}
	for _, s := range latency {
		raw := s.labels[l.ServiceVersion]
		h := hists[name(raw)]
		if h == nil {
			h = newHistogramSeries(grid)
			hists[name(raw)] = h
		}
		for _, p := range s.points {
			if countsFor(raw != "", p, coverage) {
				h.add(s.labels[l.Le], p)
			}
		}
	}
	requests, errs = req.series(secs), errB.series(secs)
	for _, r := range requests {
		if h := hists[r.Name]; h != nil {
			p95 = append(p95, h.percentile(r.Name, 0.95, unit))
		}
	}
	if p95 == nil {
		p95 = []ChartSeries{}
	}
	return requests, errs, p95
}

// timelineTopEndpoints charts the endpoints the table ranks first: by requests, by p95 and by
// errors.
func (a *App) timelineTopEndpoints(d spanMetricsData, grid timelineGrid, secs []float64, unit string, rows []ServiceEndpointRow) (requests, p95, errs []ChartSeries) {
	l := a.otelCfg.Labels
	top := func(score func(r ServiceEndpointRow) float64) map[string]bool {
		rs := append([]ServiceEndpointRow(nil), rows...)
		sort.SliceStable(rs, func(i, j int) bool { return score(rs[i]) > score(rs[j]) })
		out := map[string]bool{}
		for _, r := range rs {
			if len(out) == timelineTop || score(r) <= 0 {
				break
			}
			out[r.Name+"\x00"+r.Kind] = true
		}
		return out
	}
	byRequests := top(func(r ServiceEndpointRow) float64 { return r.Requests })
	byP95 := top(func(r ServiceEndpointRow) float64 { return r.P95Ms })
	byErrors := top(func(r ServiceEndpointRow) float64 { return r.Errors })
	key := func(m map[string]string) (string, string) {
		name, kind := m[l.SpanName], a.endpointKindOf(m[l.SpanKind])
		label := name
		if kind == "consumer" {
			label += " (consumer)"
		}
		return name + "\x00" + kind, label
	}
	req, errB := newSeriesBuilder(grid), newSeriesBuilder(grid)
	for _, s := range d["smCalls"] {
		k, label := key(s.labels)
		for _, p := range s.points {
			if byRequests[k] {
				req.add(label, p)
			}
			if byErrors[k] && s.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error {
				errB.add(label, p)
			}
		}
	}
	hists := map[string]*histogramSeries{}
	var order []string
	for _, s := range d["smLatency"] {
		k, label := key(s.labels)
		if !byP95[k] {
			continue
		}
		h := hists[label]
		if h == nil {
			h = newHistogramSeries(grid)
			hists[label] = h
			order = append(order, label)
		}
		for _, p := range s.points {
			h.add(s.labels[l.Le], p)
		}
	}
	sort.Strings(order)
	p95 = []ChartSeries{}
	for _, label := range order {
		p95 = append(p95, hists[label].percentile(label, 0.95, unit))
	}
	return req.series(secs), p95, errB.series(secs)
}

// distribution is the window's latency distribution: requests per power-of-two bucket (from
// the first bucket with requests to the last), those past the highest bucket as Overflow, and
// the percentiles the summary shows.
func (h histogram) distribution(unit string) *LatencyDistribution {
	out := &LatencyDistribution{Buckets: []LatencyBucket{}}
	if len(h) == 0 {
		return out
	}
	les := make([]float64, 0, len(h))
	for le := range h {
		les = append(les, le)
	}
	sort.Float64s(les)
	var prev float64
	for _, le := range les {
		c := math.Max(safeFloat(h[le]), prev)
		n := c - prev
		prev = c
		if math.IsInf(le, 1) {
			out.Overflow += n
			continue
		}
		out.Buckets = append(out.Buckets, LatencyBucket{LeMs: toMs(le, unit), Count: n})
	}
	out.Total = prev
	for len(out.Buckets) > 0 && out.Buckets[0].Count <= 0 {
		out.Buckets = out.Buckets[1:]
	}
	for len(out.Buckets) > 0 && out.Buckets[len(out.Buckets)-1].Count <= 0 {
		out.Buckets = out.Buckets[:len(out.Buckets)-1]
	}
	if out.Overflow > 0 {
		out.OverflowMs = h.highestFiniteMs(unit)
	}
	out.P50Ms, out.P95Ms, out.P99Ms = h.quantiles(unit)
	return out
}
