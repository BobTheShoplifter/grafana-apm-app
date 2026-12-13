package plugin

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"golang.org/x/sync/semaphore"
)

// The weekly report's new error types: exception types that occurred in the period and not in
// the 7 days before it, from the traces (TraceQL metrics over every error span, by service and
// exception type). Tempo takes at most 168 hours per query, so the 8 to 14 days are read one UTC
// day at a time; a finished day never changes, so its answer is kept and shared by every report
// that covers it. A type is new by the change flags' rule (newErrorTypes): at least
// changeNewErrorMinCount occurrences in the period, none before.
//
// The traces may not reach back the whole 7 days (retention, or a new trace store). Before
// calling a type new the report checks where they start: a count of the namespace's spans over
// the first minutes of each day before the period, which reads little. History shorter than
// changeNewErrorHistory is no history: nothing is called new.

const (
	// reportErrorStep is the bucket width of the error-type reads: the hour a type first
	// occurred.
	reportErrorStep = time.Hour
	// reportProbe is how much of each history day the trace-coverage probe reads.
	reportProbe = 15 * time.Minute
	// reportTempoConcurrency caps the report's Tempo queries in flight.
	reportTempoConcurrency = 6
)

// ReportErrorType is an error type new in the period.
type ReportErrorType struct {
	Service string  `json:"service"`
	Type    string  `json:"type"`
	Count   float64 `json:"count"`
	// FirstSeen is the start of the hour it first occurred (unix ms).
	FirstSeen int64 `json:"firstSeen"`
}

// ReportErrorTypes says how new error types were looked for.
type ReportErrorTypes struct {
	// Checked is false when the traces do not reach far enough before the period, or did not
	// answer: no type is called new then.
	Checked bool `json:"checked"`
	// HistoryFrom is how far back before the period the traces were read (unix ms): the start of
	// the 7 days before it, or later when the traces start later.
	HistoryFrom int64  `json:"historyFrom,omitempty"`
	Total       int    `json:"total"`
	Note        string `json:"note,omitempty"`
	Failed      bool   `json:"failed,omitempty"`
	// TookMs is how long the traces took to answer, kept answers included.
	TookMs int64 `json:"tookMs"`
}

type reportErrorResult struct {
	info      ReportErrorTypes
	byService map[string][]ReportErrorType
}

// reportDayPieces cuts [from, to) at UTC midnights. Pure.
func reportDayPieces(from, to time.Time) [][2]time.Time {
	var out [][2]time.Time
	for start := from; start.Before(to); {
		end := start.Truncate(reportDay).Add(reportDay)
		if end.After(to) {
			end = to
		}
		out = append(out, [2]time.Time{start, end})
		start = end
	}
	return out
}

var reportTempoAnswers = newChangeMemo[[]tmSeries]()

// reportErrorSelector is the TraceQL selector (without braces) of the report's spans; ok is false
// when there is nothing to select by (no namespace, no service).
func (a *App) reportErrorSelector(namespace, service string) (string, bool) {
	if service != "" {
		return a.serviceSelectors(namespace, service).svc, true
	}
	attr := a.otelCfg.TraceQL.ServiceNamespace
	if namespace == "" || attr == "" {
		return "", false
	}
	return attr + "=" + traceQLQuote(namespace), true
}

// reportErrorTypes reads the error types of the period and the 7 days before it, and how far
// back the traces reach.
func (a *App) reportErrorTypes(ctx context.Context, api *tempoAPI, namespace, service string, w reportWindow, now time.Time, logger log.Logger) reportErrorResult {
	started := time.Now()
	out := reportErrorResult{byService: map[string][]ReportErrorType{}}
	sel, ok := a.reportErrorSelector(namespace, service)
	if !ok {
		out.info.Note = "New error types need a namespace or a service to look for."
		return out
	}
	svcAttr := a.otelCfg.TraceQL.ServiceName
	errQuery := "{" + sel + " && status=error} | count_over_time() by (" + svcAttr + ", event.exception.type)"
	probeQuery := "{" + sel + "} | count_over_time()"
	histFrom := w.from.Add(-reportWeek)
	pieces := reportDayPieces(histFrom, w.to)

	sem := semaphore.NewWeighted(reportTempoConcurrency)
	var mu sync.Mutex
	var wg sync.WaitGroup
	failed := false
	parts := make([]tmPart, len(pieces))
	probes := make([]bool, int(w.from.Sub(histFrom)/reportDay))
	run := func(key string, to time.Time, fetch func(context.Context) ([]tmSeries, error), done func([]tmSeries)) {
		defer wg.Done()
		if err := sem.Acquire(ctx, 1); err != nil {
			mu.Lock()
			failed = true
			mu.Unlock()
			return
		}
		defer sem.Release(1)
		series, err := reportTempoAnswers.do(ctx, key, reportKeep(to, now), fetch)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			logger.Warn("weekly report error types failed", "error", err)
			failed = true
			return
		}
		done(series)
	}
	for i, p := range pieces {
		wg.Add(1)
		key := tempoMemoKey(api, "report-errors", errQuery, strconv.FormatInt(p[0].Unix(), 10), strconv.FormatInt(p[1].Unix(), 10))
		// Tempo stamps a bucket at its end: a day's last hour is the next day's first stamp, read
		// by the next piece. The last piece has no next one, so it keeps everything it got, or
		// the period's last hour would be dropped (as in errorTypesRange).
		toMs := p[1].UnixMilli()
		if i == len(pieces)-1 {
			toMs = math.MaxInt64
		}
		go run(key, p[1], func(ctx context.Context) ([]tmSeries, error) {
			return api.metricsRange(ctx, errQuery, p[0], p[1], reportErrorStep)
		}, func(s []tmSeries) {
			parts[i] = tmPart{series: s, fromMs: p[0].UnixMilli(), toMs: toMs}
		})
	}
	for i := range probes {
		wg.Add(1)
		at := histFrom.Add(time.Duration(i) * reportDay)
		key := tempoMemoKey(api, "report-probe", probeQuery, strconv.FormatInt(at.Unix(), 10))
		go run(key, at.Add(reportProbe), func(ctx context.Context) ([]tmSeries, error) {
			return api.metricsInstant(ctx, probeQuery, at, at.Add(reportProbe))
		}, func(s []tmSeries) {
			probes[i] = anySpans(s)
		})
	}
	wg.Wait()
	out.info.TookMs = time.Since(started).Milliseconds()
	if failed {
		out.info.Failed = true
		out.info.Note = "New error types: the traces did not answer, so none are listed."
		return out
	}
	merged := mergeTMSeries(parts...)
	coverage := traceCoverage(probes, histFrom, merged, w.from)
	if coverage.IsZero() || w.from.Sub(coverage) < changeNewErrorHistory {
		out.info.Note = "New error types: not checked, the traces do not reach far enough before this period."
		if !coverage.IsZero() {
			out.info.Note = fmt.Sprintf("New error types: not checked, the traces start %s.", coverage.UTC().Format("2006-01-02 15:04 MST"))
		}
		return out
	}
	out.info.Checked = true
	out.info.HistoryFrom = coverage.UnixMilli()
	if coverage.After(histFrom) {
		out.info.Note = fmt.Sprintf("New error types: checked against %s of traces before this period (they start %s).",
			fmtHours(w.from.Sub(coverage)), coverage.UTC().Format("2006-01-02 15:04 MST"))
	}
	byService := map[string][]tmSeries{}
	for _, s := range merged {
		byService[s.Labels[svcAttr]] = append(byService[s.Labels[svcAttr]], s)
	}
	for svc, series := range byService {
		for _, e := range newErrorTypes(series, w.from) {
			out.byService[svc] = append(out.byService[svc], ReportErrorType{Service: svc, Type: e.Type, Count: e.Count, FirstSeen: e.FirstMs})
			out.info.Total++
		}
	}
	return out
}

// anySpans says whether a count has any span.
func anySpans(series []tmSeries) bool {
	for _, s := range series {
		if finite(s.Value) > 0 {
			return true
		}
		for _, p := range s.Points {
			if finite(p.Value) > 0 {
				return true
			}
		}
	}
	return false
}

// traceCoverage is where the traces start, as far as the report can tell: the first history day
// whose first minutes have spans, else the first error before the period; zero when nothing
// says. Pure.
func traceCoverage(probes []bool, histFrom time.Time, series []tmSeries, periodFrom time.Time) time.Time {
	for i, ok := range probes {
		if ok {
			return histFrom.Add(time.Duration(i) * reportDay)
		}
	}
	var first int64
	for _, s := range series {
		for _, p := range s.Points {
			if finite(p.Value) > 0 && p.TimeMs < periodFrom.UnixMilli() && (first == 0 || p.TimeMs < first) {
				first = p.TimeMs
			}
		}
	}
	if first == 0 {
		return time.Time{}
	}
	return time.UnixMilli(first)
}
