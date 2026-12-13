package plugin

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The same window a week earlier, for the dashed lines on a span-metric summary's charts. The
// page asks for it after the overview has answered, with the overview's own window and step
// (its timeline's), so it never slows the overview, and every bucket of last week lines up
// with one of this week's: a step divides a day, so 7 days later its boundaries are still
// step boundaries.

// LastWeekTimeline is a span-metric summary's window 7 days earlier, bucket for bucket.
type LastWeekTimeline struct {
	// Times are this week's bucket starts (unix ms); every value is that bucket's a week
	// earlier. Null outside the part of last week span metrics cover.
	Times []int64 `json:"times"`
	// Requests (all of them, failed ones too) and Errors are per second; P95 is in ms.
	Requests []*float64 `json:"requests"`
	Errors   []*float64 `json:"errors"`
	P95      []*float64 `json:"p95"`
	// Coverage is the share (0..1) of the buckets that have span metrics a week earlier: less
	// than 1 when they started (or stopped, or reach past retention) inside last week's window.
	Coverage float64 `json:"coverage"`
	// Failed is true when the metrics store did not answer.
	Failed bool   `json:"failed,omitempty"`
	Note   string `json:"note,omitempty"`
}

func (r LastWeekTimeline) uncacheable() bool { return r.Failed }

// lastWeekBatch is a short window's last-week read: every request by status and every latency
// bucket, nothing per endpoint.
func (a *App) lastWeekBatch(caps queries.Capabilities, t detailTarget, serviceScope bool) []smQuery {
	l := a.otelCfg.Labels
	var out []smQuery
	for _, q := range a.requestsBatch(caps, t, serviceScope) {
		switch q.key {
		case "smCalls":
			q.by = []string{l.StatusCode}
		case "smLatency":
			q.by = []string{l.Le}
		default:
			continue
		}
		q.batch = "last week"
		out = append(out, q)
	}
	return out
}

// validSpanMetricsStep is a step a span-metric plan can have (spanMetricsStep).
func validSpanMetricsStep(step time.Duration) bool {
	for _, s := range append(append([]time.Duration(nil), spanMetricsMinuteSteps...), spanMetricsSteps...) {
		if s == step {
			return true
		}
	}
	return false
}

// handleLastWeek serves GET /services/{namespace}/{service}/last-week?from=&to=&step=&environment=[&name=&kind=]
// from and to are the overview's span-metric window (its timeline's first bucket's start window
// and last bucket's end, unix seconds), step its metricsStepMs in seconds.
func (a *App) handleLastWeek(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	t := detailTarget{namespace: namespace, service: service, env: parseEnvironment(req)}
	if req.URL.Query().Get("name") != "" {
		name, kind, ok := parseEndpointParams(req)
		if !ok {
			http.Error(w, `{"error":"name is too long"}`, http.StatusBadRequest)
			return
		}
		t.endpoint, t.kind = name, kind
	}
	from, to := parseTimeRange(req)
	step := parseDurationParam(req, "step", 0)
	if !validSpanMetricsStep(step) || !to.After(from) || to.Sub(from)/step > 4*spanMetricsMaxPoints {
		http.Error(w, `{"error":"step must be a span-metric step and the window at most a few hundred of them"}`, http.StatusBadRequest)
		return
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("lastweek", orgID, strconv.FormatInt(from.Unix(), 10), strconv.FormatInt(to.Unix(), 10), step.String(),
		namespace, service, t.endpoint, t.kind, t.env)
	a.writeCached(ctx, w, ck, "querying last week failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "last-week", "service", service)
		caps := a.cachedOrDetectCapabilities(ctx)
		var prom promQuerier
		if c := a.prom(ctx); c != nil {
			prom = c.WithMaxResponseBytes(spanMetricsMaxResponse)
		}
		return a.lastWeekTimeline(ctx, prom, caps, t, t.endpoint == "", from, to, step, logger), nil
	})
}

// lastWeekTimeline reads [from, to] 7 days earlier in the given step, the overview's plan
// shifted by a week. A long window reads the overview's own requests batch, which the change
// flags and the traffic shape read for last week too (spanMetricsAnswers shares it); a short
// one reads just the totals and latency buckets.
func (a *App) lastWeekTimeline(ctx context.Context, prom promQuerier, caps queries.Capabilities, t detailTarget, serviceScope bool, from, to time.Time, step time.Duration, logger log.Logger) LastWeekTimeline {
	if prom == nil || !spanMetricsDetected(caps) || !spanMetricTarget(t) {
		return LastWeekTimeline{Failed: true, Note: "No span metrics to compare with."}
	}
	plan := planSteps(from.Add(-weekOffset), to.Add(-weekOffset), step)
	plan.anchored = caps.SpanMetrics.Anchored
	qs := a.lastWeekBatch(caps, t, serviceScope)
	if isLongRange(from, to) {
		qs = a.requestsBatch(caps, t, serviceScope)
	}
	data, failed := runSpanMetricQueries(ctx, prom, qs, plan, logger)
	if len(failed) > 0 {
		return LastWeekTimeline{Failed: true, Note: "The metrics store did not answer."}
	}
	return a.assembleLastWeek(data, plan, caps.SpanMetrics.DurationUnit)
}

// assembleLastWeek turns last week's answers into this week's buckets. Pure, for tests.
func (a *App) assembleLastWeek(d spanMetricsData, plan smPlan, unit string) LastWeekTimeline {
	l := a.otelCfg.Labels
	grid := timelineGrid(plan.buckets())
	secs := grid.seconds()
	n := len(grid)
	out := LastWeekTimeline{Times: make([]int64, n), Requests: make([]*float64, n), Errors: make([]*float64, n), P95: make([]*float64, n)}
	for i, b := range grid {
		out.Times[i] = b.startMs + weekOffset.Milliseconds()
	}
	if n == 0 {
		return out
	}
	requests, errs := make([]float64, n), make([]float64, n)
	has := make([]bool, n)
	for _, s := range d["smCalls"] {
		failed := s.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error
		for _, p := range s.points {
			i := grid.at(p)
			if i < 0 {
				continue
			}
			has[i] = true
			requests[i] += p.value
			if failed {
				errs[i] += p.value
			}
		}
	}
	lat := newHistogramSeries(grid)
	for _, s := range d["smLatency"] {
		for _, p := range s.points {
			lat.add(s.labels[l.Le], p)
		}
	}
	p95 := lat.percentile("p95", 0.95, unit)
	// Between the first and last bucket with data a missing one had no requests; outside them
	// span metrics did not cover last week.
	first, last := -1, -1
	for i, ok := range has {
		if ok {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	covered := 0
	for i := range grid {
		if first < 0 || i < first || i > last {
			continue
		}
		if has[i] {
			covered++
		}
		r, e := requests[i]/secs[i], errs[i]/secs[i]
		out.Requests[i], out.Errors[i] = &r, &e
		out.P95[i] = p95.Values[i]
	}
	out.Coverage = float64(covered) / float64(n)
	return out
}
