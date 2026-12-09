package plugin

import (
	"context"
	"errors"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Week-over-week numbers and deploys for a long window, from span metrics: the same day-aligned
// range queries the overview runs (spanMetricsAnswers shares the answers between the handlers
// of one page), instead of instant queries that read days of samples uncached.

// weekOffset is how far back "the same window last week" is.
const weekOffset = 7 * 24 * time.Hour

// weekCoveragePartial is the rule for not comparing two weeks: this week's window is well
// covered by span metrics and last week's clearly less (they started, or stopped, inside it).
func weekCoveragePartial(this, last float64) bool {
	return this >= weekCoverageJudged && last < this-weekCoverageGap
}

// requestsBatch is the overview's "requests" queries for a target: its answers are the ones
// the overview asked for.
func (a *App) requestsBatch(caps queries.Capabilities, t detailTarget, serviceScope bool) []smQuery {
	var out []smQuery
	for _, q := range a.spanMetricQueries(caps, t, serviceScope) {
		if q.batch == "requests" {
			out = append(out, q)
		}
	}
	return out
}

// requestStats reads one window's requests from the requests batch: totals, per endpoint and
// latency, and the share (0..1) of the window's buckets that have any requests. Pure.
func (a *App) requestStats(d spanMetricsData, plan smPlan, unit string) (*spanWindowStats, float64) {
	l := a.otelCfg.Labels
	stats := newSpanWindowStats()
	grid := timelineGrid(plan.buckets())
	hit := map[int]bool{}
	endpoint := func(m map[string]string) *spanEndpointStats {
		name, kind := m[l.SpanName], a.endpointKindOf(m[l.SpanKind])
		k := name + "\x00" + kind
		e, ok := stats.Endpoints[k]
		if !ok {
			e = &spanEndpointStats{Name: name, Kind: kind}
			stats.Endpoints[k] = e
		}
		return e
	}
	for _, s := range d["smCalls"] {
		v := s.total()
		if v <= 0 {
			continue
		}
		for _, p := range s.points {
			if i := grid.at(p); i >= 0 {
				hit[i] = true
			}
		}
		e := endpoint(s.labels)
		e.Requests += v
		stats.Requests += v
		if s.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error {
			e.Errors += v
			stats.Errors += v
		}
	}
	all := histogram{}
	perEndpoint := map[*spanEndpointStats]histogram{}
	for _, s := range d["smLatency"] {
		v := s.total()
		all.add(s.labels[l.Le], v)
		e := endpoint(s.labels)
		if perEndpoint[e] == nil {
			perEndpoint[e] = histogram{}
		}
		perEndpoint[e].add(s.labels[l.Le], v)
	}
	if len(all) > 0 && stats.Requests > 0 {
		stats.P50Ms, stats.P95Ms, stats.P99Ms = all.quantiles(unit)
		stats.HasLatency = true
	}
	for e, h := range perEndpoint {
		if e.Requests > 0 {
			_, e.P95Ms, _ = h.quantiles(unit)
			e.HasP95 = true
		}
	}
	coverage := 0.0
	if len(grid) > 0 {
		coverage = float64(len(hit)) / float64(len(grid))
	}
	return stats, coverage
}

// weekStats is a window and the same window a week earlier, from span metrics.
type weekStats struct {
	cur, last       *spanWindowStats
	curCov, lastCov float64
}

// longWindowWeeks reads a long window and the same window last week. ok is false when the
// metrics store did not answer.
func (a *App) longWindowWeeks(ctx context.Context, prom promQuerier, caps queries.Capabilities, t detailTarget, serviceScope bool, from, to time.Time, logger log.Logger) (weekStats, bool) {
	qs := a.requestsBatch(caps, t, serviceScope)
	unit := caps.SpanMetrics.DurationUnit
	anchored := caps.SpanMetrics.Anchored
	to = spanMetricsEnd(from, to, time.Now())
	curPlan, lastPlan := planSpanMetrics(from, to, anchored), planSpanMetrics(from.Add(-weekOffset), to.Add(-weekOffset), anchored)
	var curD, lastD spanMetricsData
	var curF, lastF []string
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); curD, curF = runSpanMetricQueries(ctx, prom, qs, curPlan, logger) }()
	go func() { defer wg.Done(); lastD, lastF = runSpanMetricQueries(ctx, prom, qs, lastPlan, logger) }()
	wg.Wait()
	if len(curF) > 0 || len(lastF) > 0 {
		return weekStats{}, false
	}
	var w weekStats
	w.cur, w.curCov = a.requestStats(curD, curPlan, unit)
	w.last, w.lastCov = a.requestStats(lastD, lastPlan, unit)
	return w, true
}

// spanMetrics says whether a long window can be read from span metrics for a target.
func (s changeSources) spanMetrics(t detailTarget) bool {
	return s.prom != nil && spanMetricsDetected(s.caps) && spanMetricTarget(t)
}

func spanMetricsDetected(caps queries.Capabilities) bool {
	sm := caps.SpanMetrics
	return sm.Detected && sm.CallsMetric != "" && sm.DurationMetric != ""
}

// errSpanMetrics is a span-metric read that did not answer.
var errSpanMetrics = errors.New("the metrics store did not answer")

func sortPoints(p []tmPoint) {
	sort.Slice(p, func(i, j int) bool { return p[i].TimeMs < p[j].TimeMs })
}

// weekNumbers turns a window's stats into the traffic shape's week numbers.
func weekNumbers(s *spanWindowStats, coverage, secs float64) WeekNumbers {
	if secs <= 0 {
		secs = 1
	}
	return WeekNumbers{
		Coverage: math.Min(1, coverage), Requests: s.Requests, Errors: s.Errors,
		Rate: s.Requests / secs, ErrorRate: s.errorRate(),
		P50Ms: s.P50Ms, P95Ms: s.P95Ms, P99Ms: s.P99Ms,
	}
}

// longWeekOverWeek is the traffic shape's week comparison for a long window.
func (a *App) longWeekOverWeek(ctx context.Context, prom promQuerier, caps queries.Capabilities, scope trafficScope, from, to time.Time, logger log.Logger) *WeekOverWeek {
	t := detailTarget{namespace: scope.namespace, service: scope.service, env: scope.env, endpoint: scope.endpoint, kind: scope.kind}
	w, ok := a.longWindowWeeks(ctx, prom, caps, t, scope.endpoint == "", from, to, logger)
	if !ok {
		return &WeekOverWeek{Source: "span metrics", Failed: true, Note: "The metrics store did not answer."}
	}
	secs := to.Sub(from).Seconds()
	out := WeekOverWeek{Source: "span metrics", ThisWeek: weekNumbers(w.cur, w.curCov, secs), LastWeek: weekNumbers(w.last, w.lastCov, secs)}
	markPartialWeek(&out)
	return &out
}

// markPartialWeek applies weekCoveragePartial to a comparison and says why.
func markPartialWeek(w *WeekOverWeek) {
	if weekCoveragePartial(w.ThisWeek.Coverage, w.LastWeek.Coverage) {
		w.Partial = true
		w.Note = spanCoverageNote(w.ThisWeek.Coverage, w.LastWeek.Coverage)
	}
}

// smPresences is what span metrics say about versions over a window: requests by version per
// step (only versioned requests: before span metrics carried the version every request has
// none, which is not a deploy), the step, and the start of the first step with any request,
// versioned or not (unix ms, 0 for none): the traces begin no later, being where span metrics
// come from.
type smPresences struct {
	presences []versionPresence
	step      time.Duration
	firstMs   int64
}

// spanMetricVersionPresences is versionTimeline from span metrics: requests by version per
// step (hourly over long windows), read with the overview's labels batch (shared when the
// windows are the same).
func (a *App) spanMetricVersionPresences(ctx context.Context, prom promQuerier, caps queries.Capabilities, t detailTarget, from, to time.Time, logger log.Logger) (smPresences, error) {
	var qs []smQuery
	for _, q := range a.spanMetricQueries(caps, t, true) {
		if q.batch == "labels" {
			qs = append(qs, q)
		}
	}
	plan := planSpanMetrics(from, spanMetricsEnd(from, to, time.Now()), caps.SpanMetrics.Anchored)
	data, failed := runSpanMetricQueries(ctx, prom, qs, plan, logger)
	if len(failed) > 0 {
		return smPresences{}, errSpanMetrics
	}
	out := smPresences{presences: a.presencesFromSeries(data["smVersions"]), step: labelsPlan(plan).step}
	for _, s := range data["smVersions"] {
		for _, p := range s.points {
			if p.value > 0 && (out.firstMs == 0 || p.startMs < out.firstMs) {
				out.firstMs = p.startMs
			}
		}
	}
	return out, nil
}

// presencesFromSeries folds requests by version and status into version presences, stamped
// with their buckets' starts. Pure.
func (a *App) presencesFromSeries(series []smSeries) []versionPresence {
	l := a.otelCfg.Labels
	by := map[string]map[int64]float64{}
	for _, s := range series {
		v := s.labels[l.ServiceVersion]
		if v == "" {
			continue
		}
		if by[v] == nil {
			by[v] = map[int64]float64{}
		}
		for _, p := range s.points {
			by[v][p.startMs] += p.value
		}
	}
	var out []versionPresence
	for v, pts := range by {
		p := versionPresence{Version: v}
		for ms, n := range pts {
			p.Points = append(p.Points, tmPoint{TimeMs: ms, Value: n})
			p.Requests += n
			if p.FirstMs == 0 || ms < p.FirstMs {
				p.FirstMs = ms
			}
			if ms > p.LastMs {
				p.LastMs = ms
			}
		}
		sortPoints(p.Points)
		out = append(out, p)
	}
	return out
}
