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
)

// The weekly report: for a namespace (or one service), what got worse or better in the last 7
// full days (UTC) against the 7 days before, like an APM tool's weekly digest; or the last 24
// hours against the same 24 hours a week earlier. Requests, error rates, p95 and p99 come from
// span metrics (every request) and are flagged with the change flags' rules
// (changes_anomalies.go); so are the endpoints that regressed most. Deploys are the versions
// that started serving, the error budget is the failed requests against an SLO target. New
// error types come from the traces (weeklyreport_errors.go), only when asked for: Tempo is the
// slow part.
//
// Speed. A namespace is read in two day-step range queries over the 14 days (requests by
// endpoint and status with the versions in one, latency buckets by endpoint in the other),
// summed by service here: never one query per service. Their text does not depend on the week
// asked for, so the metrics store's results cache answers every day it has read before, for
// any report that covers it; only a day nobody read yet costs a read of its raw series. A
// report without latency (latency=skip) needs only the small first query, so a page can show
// requests and errors while the latency buckets are still being read. A finished week never
// changes: its report is kept for a day (weeklyReportAnswers).

const (
	reportDay  = 24 * time.Hour
	reportWeek = 7 * reportDay
	// reportEndAlign rounds the end of "the last 24 hours" down, so loads a few minutes apart
	// share their answers.
	reportEndAlign = 5 * time.Minute
	// reportMaxAge is how far back a week may end.
	reportMaxAge = 400 * reportDay

	reportServiceEndpoints         = 5
	reportServiceImprovedEndpoints = 3
	reportNamespaceEndpoints       = 10
	reportMaxVersions              = 5

	// reportKeepSettled is how long a report about settled data is kept; reportKeepRecent a
	// report that still covers the last half hour.
	reportKeepSettled = 24 * time.Hour
	reportKeepRecent  = 2 * time.Minute

	// reportMinSLOSamples is the requests a period needs for its error budget to mean
	// something (MIN_SLO_SAMPLES in the overview's SLO panel).
	reportMinSLOSamples = 1000
	reportDefaultSLO    = 0.999

	reportTimeout = 2 * time.Minute
)

// reportSLOTargets are the SLO targets a report can be read against (the overview's).
var reportSLOTargets = []float64{0.99, 0.995, 0.999, 0.9999}

// Service states, most urgent first.
const (
	reportRegressed = "regressed"
	reportNew       = "new"
	reportImproved  = "improved"
	reportSteady    = "steady"
	reportQuiet     = "quiet"
)

var reportStateOrder = map[string]int{reportRegressed: 0, reportNew: 1, reportImproved: 2, reportSteady: 3, reportQuiet: 4}

// reportDBQueriesNote says why the slowest database queries are not in the report.
const reportDBQueriesNote = "Slowest database queries are not in this report: they come from the traces, one query " +
	"per service (TraceQL groups by five attributes at most), and reading a week of them takes tens of seconds " +
	"per service. Each service's Database tab has them."

// WeeklyReport is the /weekly-report payload.
type WeeklyReport struct {
	Namespace   string `json:"namespace"`
	Service     string `json:"service,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Period is "week" (7 full days, UTC) or "24h" (the last 24 hours).
	Period string `json:"period"`
	// WeekEnding is the last day of a week report (YYYY-MM-DD, UTC).
	WeekEnding string `json:"weekEnding,omitempty"`
	// From and To (unix ms) are this period; PreviousFrom and PreviousTo the same period a week
	// earlier.
	From         int64 `json:"from"`
	To           int64 `json:"to"`
	PreviousFrom int64 `json:"previousFrom"`
	PreviousTo   int64 `json:"previousTo"`
	// SLOTarget is the target the error budgets are read against.
	SLOTarget float64       `json:"sloTarget"`
	Summary   ReportSummary `json:"summary"`
	// Services, the most important regression first; quiet services last.
	Services []ReportService `json:"services"`
	// Endpoints are the biggest endpoint regressions of the whole report, worst first.
	Endpoints []ReportEndpoint `json:"endpoints"`
	// LatencyIncluded is false for a report read without latency (latency=skip): no p95 or p99,
	// no latency flags.
	LatencyIncluded bool `json:"latencyIncluded"`
	// Compared is false when span metrics cover clearly less of last week than of this one
	// (Coverage and PreviousCoverage, 0..1, are the shares of days, or hours, with requests):
	// the numbers are shown, not compared.
	Compared         bool    `json:"compared"`
	Coverage         float64 `json:"coverage"`
	PreviousCoverage float64 `json:"previousCoverage"`
	// ErrorTypes says how new error types were looked for; nil when they were not asked for.
	ErrorTypes *ReportErrorTypes `json:"errorTypes,omitempty"`
	Notes      []string          `json:"notes"`
	// Incomplete names the parts the metrics store did not answer.
	Incomplete  []string `json:"incomplete,omitempty"`
	GeneratedAt int64    `json:"generatedAt"`
}

// ReportSummary counts the services by state.
type ReportSummary struct {
	Services      int `json:"services"`
	Regressed     int `json:"regressed"`
	New           int `json:"new"`
	Improved      int `json:"improved"`
	Steady        int `json:"steady"`
	Quiet         int `json:"quiet"`
	Deploys       int `json:"deploys"`
	NewErrorTypes int `json:"newErrorTypes"`
	// OverBudget counts the services that spent more than their error budget.
	OverBudget int `json:"overBudget"`
}

// ReportNumbers is a service's requests in one period.
type ReportNumbers struct {
	Requests float64 `json:"requests"`
	Errors   float64 `json:"errors"`
	// Rate is requests per second, ErrorRate the failed share in %.
	Rate       float64 `json:"rate"`
	ErrorRate  float64 `json:"errorRate"`
	P95Ms      float64 `json:"p95Ms"`
	P99Ms      float64 `json:"p99Ms"`
	HasLatency bool    `json:"hasLatency"`
}

// ReportService is one service's week.
type ReportService struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	// State is regressed, new (no requests last week), improved, steady or quiet (too few
	// requests to say).
	State    string        `json:"state"`
	Current  ReportNumbers `json:"current"`
	Previous ReportNumbers `json:"previous"`
	// LatencyCapMs is the latency histogram's highest finite bucket: a percentile at it is
	// "at least" that.
	LatencyCapMs float64 `json:"latencyCapMs,omitempty"`
	// Flags are the regressions, most important first (the change flags' rules); Improvements
	// the same rules the other way.
	Flags        []ChangeFlag `json:"flags"`
	Improvements []ChangeFlag `json:"improvements"`
	// Endpoints are its endpoints that regressed most, ImprovedEndpoints those that improved.
	Endpoints         []ReportEndpoint  `json:"endpoints"`
	ImprovedEndpoints []ReportEndpoint  `json:"improvedEndpoints"`
	Deploys           ReportDeploys     `json:"deploys"`
	Budget            ReportBudget      `json:"budget"`
	NewErrorTypes     []ReportErrorType `json:"newErrorTypes"`
	// Note says why the service is not compared, when it is not.
	Note string `json:"note,omitempty"`

	impact float64
}

// ReportEndpoint is one endpoint this period against last.
type ReportEndpoint struct {
	Service           string  `json:"service"`
	Name              string  `json:"name"`
	Kind              string  `json:"kind"`
	Requests          float64 `json:"requests"`
	PreviousRequests  float64 `json:"previousRequests"`
	ErrorRate         float64 `json:"errorRate"`
	PreviousErrorRate float64 `json:"previousErrorRate"`
	P95Ms             float64 `json:"p95Ms"`
	PreviousP95Ms     float64 `json:"previousP95Ms"`
	HasP95            bool    `json:"hasP95"`
	// LatencyChanged and ErrorsChanged say what moved clearly.
	LatencyChanged bool `json:"latencyChanged"`
	ErrorsChanged  bool `json:"errorsChanged"`
	// Significant is true when the change crosses the change flags' endpoint thresholds.
	Significant bool `json:"significant"`

	net, share, nsShare float64
}

// ReportDeploys is the versions that started serving in the period.
type ReportDeploys struct {
	Count    int             `json:"count"`
	Versions []ReportVersion `json:"versions"`
	// Known is false when the service's spans carry no version.
	Known bool `json:"known"`
}

// ReportVersion is one deployed version and the start of the first step it served in (unix ms).
type ReportVersion struct {
	Version   string `json:"version"`
	FirstSeen int64  `json:"firstSeen"`
}

// ReportBudget is the share of the error budget the failed requests used: 1 is all of it.
type ReportBudget struct {
	Target       float64 `json:"target"`
	Used         float64 `json:"used"`
	PreviousUsed float64 `json:"previousUsed"`
	// EnoughData is false under reportMinSLOSamples requests (likewise PreviousEnoughData).
	EnoughData         bool `json:"enoughData"`
	PreviousEnoughData bool `json:"previousEnoughData"`
}

// reportWindow is the period a report covers; the previous one is a week earlier.
type reportWindow struct {
	period   string // week | 24h
	from, to time.Time
}

func (w reportWindow) prevFrom() time.Time { return w.from.Add(-weekOffset) }
func (w reportWindow) prevTo() time.Time   { return w.to.Add(-weekOffset) }

// reportWindowFor resolves the period and week parameters: a week is the 7 days up to the end of
// its last day (UTC), at the latest yesterday; "24h" the 24 hours up to now. Pure.
func reportWindowFor(period, week string, now time.Time) (reportWindow, error) {
	now = now.UTC()
	switch period {
	case "", "week":
	case "24h":
		to := now.Add(-spanMetricsLag).Truncate(reportEndAlign)
		return reportWindow{period: "24h", from: to.Add(-reportDay), to: to}, nil
	default:
		return reportWindow{}, errors.New("period must be week or 24h")
	}
	latest := now.Truncate(reportDay)
	to := latest
	if week != "" {
		day, err := time.Parse("2006-01-02", week)
		if err != nil {
			return reportWindow{}, errors.New("week must be the week's last day, YYYY-MM-DD")
		}
		to = day.Add(reportDay)
		if to.After(latest) {
			to = latest
		}
		if to.Before(latest.Add(-reportMaxAge)) {
			return reportWindow{}, errors.New("week is too far back")
		}
	}
	return reportWindow{period: "week", from: to.Add(-reportWeek), to: to}, nil
}

// reportSLOTarget reads the slo parameter: one of reportSLOTargets, else the default.
func reportSLOTarget(raw string) float64 {
	v, err := strconv.ParseFloat(raw, 64)
	if err == nil {
		for _, t := range reportSLOTargets {
			if math.Abs(v-t) < 1e-9 {
				return t
			}
		}
	}
	return reportDefaultSLO
}

// reportRequest is what a report is asked for.
type reportRequest struct {
	namespace, service, env string
	win                     reportWindow
	latency, errorTypes     bool
	target                  float64
	// errorTypesAllEnvs: env narrows the span metrics, but the traces datasource the error types
	// read is not the environment's own, so they cover every environment (see envTracesNote).
	errorTypesAllEnvs bool
}

// envTracesNote says the new error types are not narrowed to the report's environment.
const envTracesNote = "New error types cover every environment: the traces are not split by environment."

// tracesOnlyFor says whether the traces datasource uid holds env's traces alone: the datasource
// configured for that one environment. Traces carry no environment the queries could narrow to.
func (a *App) tracesOnlyFor(env, uid string) bool {
	ds, ok := a.settings.TracesDataSource.ByEnvironment[env]
	return ok && ds.UID != "" && ds.UID == uid
}

// handleNamespaceWeeklyReport serves GET /namespaces/{namespace}/weekly-report.
func (a *App) handleNamespaceWeeklyReport(w http.ResponseWriter, req *http.Request) {
	ns, err := queries.SanitizeLabel(req.PathValue("namespace"))
	if err != nil || ns == "" || ns == "_" {
		http.Error(w, `{"error":"missing or invalid namespace"}`, http.StatusBadRequest)
		return
	}
	a.serveWeeklyReport(w, req, ns, "")
}

// handleServiceWeeklyReport serves GET /services/{namespace}/{service}/weekly-report.
func (a *App) handleServiceWeeklyReport(w http.ResponseWriter, req *http.Request) {
	ns, svc := parseServiceRef(req)
	if !requireServiceParam(w, svc) {
		return
	}
	a.serveWeeklyReport(w, req, ns, svc)
}

// serveWeeklyReport answers ?period=&week=&environment=&slo=&latency=skip&errors=include&tracesUid=&format=markdown.
func (a *App) serveWeeklyReport(w http.ResponseWriter, req *http.Request, namespace, service string) {
	if !requireGET(w, req) {
		return
	}
	q := req.URL.Query()
	win, err := reportWindowFor(q.Get("period"), q.Get("week"), time.Now())
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadRequest)
		return
	}
	markdown := q.Get("format") == "markdown"
	r := reportRequest{
		namespace: namespace, service: service, env: parseEnvironment(req), win: win,
		latency:    q.Get("latency") != "skip",
		errorTypes: q.Get("errors") == "include" || markdown,
		target:     reportSLOTarget(q.Get("slo")),
	}
	if !spanMetricTarget(detailTarget{namespace: namespace, service: orDefault(service, namespace), env: r.env}) {
		http.Error(w, `{"error":"invalid namespace, service or environment"}`, http.StatusBadRequest)
		return
	}
	ctx := a.requestContext(req)
	src := changeSources{caps: a.cachedOrDetectCapabilities(ctx)}
	if c := a.prom(ctx); c != nil {
		src.prom = c.WithMaxResponseBytes(spanMetricsMaxResponse)
	}
	if src.prom == nil {
		http.Error(w, `{"error":"metrics datasource not configured"}`, http.StatusServiceUnavailable)
		return
	}
	if r.errorTypes {
		uid := sanitizeDatasourceUID(q.Get("tracesUid"))
		if uid == "" || !a.settings.TracesDataSource.Allows(uid) {
			uid = a.settings.TracesDataSource.Resolve(r.env).UID
		}
		if uid != "" {
			src.tempo = a.newTempoAPI(ctx, req.Header, uid)
		}
		r.errorTypesAllEnvs = r.env != "" && !a.tracesOnlyFor(r.env, uid)
	}
	report := a.weeklyReport(ctx, src, req.Header.Get("X-Grafana-Org-Id"), r)
	if markdown {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = w.Write([]byte(renderWeeklyReportMarkdown(report)))
		return
	}
	writeJSON(w, report)
}

var (
	weeklyReportAnswers = newChangeMemo[WeeklyReport]()
	reportErrorAnswers  = newChangeMemo[reportErrorResult]()
	// errReportIncomplete keeps a partial answer out of the memos (it is still served).
	errReportIncomplete = errors.New("partial report")
)

// reportKeep is how long an answer about [.., to] is kept.
func reportKeep(to, now time.Time) time.Duration {
	if to.Before(now.Add(-changeSettled)) {
		return reportKeepSettled
	}
	return reportKeepRecent
}

// weeklyReport builds a report from the kept answers when it can: the span-metric part (by
// namespace, service, environment, window and whether latency is read) and the error types
// (by traces datasource) are kept apart, so asking for the error types after the rest only
// reads the traces.
func (a *App) weeklyReport(ctx context.Context, src changeSources, orgID string, r reportRequest) WeeklyReport {
	ctx, cancel := context.WithTimeout(ctx, reportTimeout)
	defer cancel()
	logger := log.DefaultLogger.With("handler", "weekly-report", "namespace", r.namespace, "service", r.service)
	now := time.Now()
	keep := reportKeep(r.win.to, now)
	key := strings.Join([]string{src.prom.Identity(), orgID, r.namespace, r.service, r.env, r.win.period,
		strconv.FormatInt(r.win.from.Unix(), 10), strconv.FormatInt(r.win.to.Unix(), 10), strconv.FormatBool(r.latency)}, "|")
	var base WeeklyReport
	var errs *reportErrorResult
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		base, _ = weeklyReportAnswers.do(ctx, key, keep, func(ctx context.Context) (WeeklyReport, error) {
			rep := a.weeklySpanReport(ctx, src.prom, src.caps, r, logger)
			if len(rep.Incomplete) > 0 {
				return rep, errReportIncomplete
			}
			return rep, nil
		})
	}()
	if r.errorTypes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := reportErrorResult{info: ReportErrorTypes{Note: "No traces datasource is configured."}}
			if src.tempo != nil {
				ekey := tempoMemoKey(src.tempo, "weekly-report", r.namespace, r.service, r.win.period,
					strconv.FormatInt(r.win.from.Unix(), 10), strconv.FormatInt(r.win.to.Unix(), 10))
				res, _ = reportErrorAnswers.do(ctx, ekey, keep, func(ctx context.Context) (reportErrorResult, error) {
					out := a.reportErrorTypes(ctx, src.tempo, r.namespace, r.service, r.win, time.Now(), logger)
					if out.info.Failed {
						return out, errReportIncomplete
					}
					return out, nil
				})
				// The kept answer is the datasource's, whatever the environment: noted on a copy.
				if r.errorTypesAllEnvs {
					res.info.Note = strings.TrimSpace(res.info.Note + " " + envTracesNote)
				}
			}
			errs = &res
		}()
	}
	wg.Wait()
	return finishWeeklyReport(base, errs, r.target, now)
}

// reportQueries are the report's span-metric queries over the requests the services answer
// (server and consumer spans): requests by service, endpoint and status, with the versions,
// in one batch; latency buckets by service and endpoint in another (left out without latency).
// Their text depends on nothing but the scope, so their answers are shared by every report
// over the same days.
func (a *App) reportQueries(caps queries.Capabilities, namespace, service, env string, latency bool) []smQuery {
	l, kinds := a.otelCfg.Labels, a.otelCfg.SpanKinds
	sm := caps.SpanMetrics
	filter := fmt.Sprintf(`%s="%s"`, l.ServiceNamespace, namespace)
	if service != "" {
		filter = a.otelCfg.ServiceFilter(service, namespace)
	}
	filter += fmt.Sprintf(`, %s=~"%s|%s"`, l.SpanKind, kinds.Server, kinds.Consumer)
	if m := envMatcher(l.DeploymentEnv, env); m != "" {
		filter += ", " + m
	}
	qs := []smQuery{
		{key: "wrCalls", batch: "report requests", metric: sm.CallsMetric, filter: filter, by: []string{l.ServiceName, l.SpanName, l.SpanKind, l.StatusCode}},
		{key: "wrVersions", batch: "report requests", metric: sm.CallsMetric, filter: filter, by: []string{l.ServiceName, l.ServiceVersion}},
	}
	if latency {
		qs = append(qs, smQuery{key: "wrLatency", batch: "report latency", metric: sm.DurationMetric, filter: filter, by: []string{l.ServiceName, l.SpanName, l.SpanKind, l.Le}})
	}
	return qs
}

// reportSide is one period's requests per service.
type reportSide struct {
	services map[string]*reportServiceStats
	// coverage is the share (0..1) of the period's steps with any request.
	coverage float64
}

type reportServiceStats struct {
	stats *spanWindowStats
	hist  histogram
}

// weeklySpanReport reads both periods from span metrics and assembles the report. A week is
// one range query per batch over the 14 days in day steps (on UTC midnights, so every step is
// one of the query frontend's day splits); the last 24 hours and the same hours a week earlier
// are two reads in hour steps.
func (a *App) weeklySpanReport(ctx context.Context, prom promQuerier, caps queries.Capabilities, r reportRequest, logger log.Logger) WeeklyReport {
	in := reportInputs{namespace: r.namespace, service: r.service, env: r.env, win: r.win, latency: r.latency, unit: caps.SpanMetrics.DurationUnit}
	if !spanMetricsDetected(caps) {
		in.failed = []string{"requests"}
		in.cur, in.prev = &reportSide{}, &reportSide{}
		rep := a.assembleWeeklyReport(in)
		rep.Notes = append(rep.Notes, "No span metrics were found in the metrics store.")
		return rep
	}
	qs := a.reportQueries(caps, r.namespace, r.service, r.env, r.latency)
	anchored := caps.SpanMetrics.Anchored
	unit := caps.SpanMetrics.DurationUnit
	var failed []string
	if r.win.period == "week" {
		plan := planSteps(r.win.prevFrom(), r.win.to, reportDay)
		plan.anchored = anchored
		data, f := runSpanMetricQueries(ctx, prom, qs, plan, logger)
		failed = f
		var cur, prev timelineGrid
		for _, b := range plan.buckets() {
			if b.startMs >= r.win.from.UnixMilli() {
				cur = append(cur, b)
			} else {
				prev = append(prev, b)
			}
		}
		in.cur, in.prev = a.reportSide(data, cur, unit), a.reportSide(data, prev, unit)
		in.versions = data["wrVersions"]
	} else {
		curPlan := planSteps(r.win.from, r.win.to, time.Hour)
		prevPlan := planSteps(r.win.prevFrom(), r.win.prevTo(), time.Hour)
		curPlan.anchored, prevPlan.anchored = anchored, anchored
		var prevQs []smQuery
		for _, q := range qs {
			if q.key != "wrVersions" {
				prevQs = append(prevQs, q)
			}
		}
		var curData, prevData spanMetricsData
		var curF, prevF []string
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); curData, curF = runSpanMetricQueries(ctx, prom, qs, curPlan, logger) }()
		go func() { defer wg.Done(); prevData, prevF = runSpanMetricQueries(ctx, prom, prevQs, prevPlan, logger) }()
		wg.Wait()
		failed = appendMissing(curF, prevF...)
		in.cur = a.reportSide(curData, timelineGrid(curPlan.buckets()), unit)
		in.prev = a.reportSide(prevData, timelineGrid(prevPlan.buckets()), unit)
		in.versions = curData["wrVersions"]
	}
	for _, k := range failed {
		switch k {
		case "wrCalls":
			in.failed = appendMissing(in.failed, "requests")
		case "wrVersions":
			in.failed = appendMissing(in.failed, "deploys")
		case "wrLatency":
			in.failed = appendMissing(in.failed, "latency")
		}
	}
	if len(in.failed) > 0 {
		logger.Warn("weekly report queries failed", "parts", in.failed)
	}
	return a.assembleWeeklyReport(in)
}

// reportSide sums one period's series (the points in grid) by service and endpoint. Pure.
func (a *App) reportSide(d spanMetricsData, grid timelineGrid, unit string) *reportSide {
	l := a.otelCfg.Labels
	side := &reportSide{services: map[string]*reportServiceStats{}}
	service := func(name string) *reportServiceStats {
		s, ok := side.services[name]
		if !ok {
			s = &reportServiceStats{stats: newSpanWindowStats(), hist: histogram{}}
			side.services[name] = s
		}
		return s
	}
	endpoint := func(s *spanWindowStats, m map[string]string) *spanEndpointStats {
		name, kind := m[l.SpanName], a.endpointKindOf(m[l.SpanKind])
		k := name + "\x00" + kind
		e, ok := s.Endpoints[k]
		if !ok {
			e = &spanEndpointStats{Name: name, Kind: kind}
			s.Endpoints[k] = e
		}
		return e
	}
	inPeriod := func(s smSeries) float64 {
		var v float64
		for _, p := range s.points {
			if grid.at(p) >= 0 {
				v += p.value
			}
		}
		return v
	}
	hit := map[int]bool{}
	for _, s := range d["wrCalls"] {
		v := inPeriod(s)
		if v <= 0 {
			continue
		}
		for _, p := range s.points {
			if i := grid.at(p); i >= 0 {
				hit[i] = true
			}
		}
		st := service(s.labels[l.ServiceName]).stats
		e := endpoint(st, s.labels)
		st.Requests += v
		e.Requests += v
		if s.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error {
			st.Errors += v
			e.Errors += v
		}
	}
	perEndpoint := map[*spanEndpointStats]histogram{}
	for _, s := range d["wrLatency"] {
		v := inPeriod(s)
		if v <= 0 {
			continue
		}
		svc := service(s.labels[l.ServiceName])
		svc.hist.add(s.labels[l.Le], v)
		e := endpoint(svc.stats, s.labels)
		if perEndpoint[e] == nil {
			perEndpoint[e] = histogram{}
		}
		perEndpoint[e].add(s.labels[l.Le], v)
	}
	for _, svc := range side.services {
		if len(svc.hist) > 0 && svc.stats.Requests > 0 {
			svc.stats.P50Ms, svc.stats.P95Ms, svc.stats.P99Ms = svc.hist.quantiles(unit)
			svc.stats.HasLatency = true
		}
	}
	for e, h := range perEndpoint {
		if e.Requests > 0 {
			_, e.P95Ms, _ = h.quantiles(unit)
			e.HasP95 = true
		}
	}
	if len(grid) > 0 {
		side.coverage = float64(len(hit)) / float64(len(grid))
	}
	return side
}

// reportInputs is everything a report is assembled from.
type reportInputs struct {
	namespace, service, env string
	win                     reportWindow
	cur, prev               *reportSide
	versions                []smSeries
	latency                 bool
	unit                    string
	failed                  []string
}

// assembleWeeklyReport compares each service's periods with the change flags' rules. Pure, for
// tests. The error budgets, the error types and the order come later (finishWeeklyReport).
func (a *App) assembleWeeklyReport(in reportInputs) WeeklyReport {
	w := in.win
	rep := WeeklyReport{
		Namespace: in.namespace, Service: in.service, Environment: in.env, Period: w.period,
		From: w.from.UnixMilli(), To: w.to.UnixMilli(), PreviousFrom: w.prevFrom().UnixMilli(), PreviousTo: w.prevTo().UnixMilli(),
		Services: []ReportService{}, Endpoints: []ReportEndpoint{}, Notes: []string{},
		LatencyIncluded: in.latency, Incomplete: in.failed,
		Coverage: in.cur.coverage, PreviousCoverage: in.prev.coverage,
	}
	if w.period == "week" {
		rep.WeekEnding = w.to.Add(-reportDay).UTC().Format("2006-01-02")
	}
	rep.Compared = !weekCoveragePartial(in.cur.coverage, in.prev.coverage)
	was := "last week"
	if w.period == "24h" {
		was = "the same hours last week"
	}
	secs := w.to.Sub(w.from).Seconds()
	deploys := a.reportDeploys(in.versions, w.from.UnixMilli())

	names := map[string]bool{}
	for _, side := range []*reportSide{in.cur, in.prev} {
		for n := range side.services {
			// A service's report is that service only, whatever the store answered.
			if in.service == "" || n == in.service {
				names[n] = true
			}
		}
	}
	var nsRequests float64
	for _, s := range in.cur.services {
		nsRequests += s.stats.Requests
	}
	var allEndpoints []ReportEndpoint
	for name := range names {
		cur, prev := in.cur.services[name], in.prev.services[name]
		if cur == nil {
			cur = &reportServiceStats{stats: newSpanWindowStats(), hist: histogram{}}
		}
		if prev == nil {
			prev = &reportServiceStats{stats: newSpanWindowStats(), hist: histogram{}}
		}
		rs := ReportService{
			Name: name, Namespace: in.namespace,
			Current: reportNumbers(cur.stats, secs), Previous: reportNumbers(prev.stats, secs),
			Flags: []ChangeFlag{}, Improvements: []ChangeFlag{}, Endpoints: []ReportEndpoint{}, ImprovedEndpoints: []ReportEndpoint{},
			NewErrorTypes: []ReportErrorType{}, Deploys: deploys[name],
		}
		if rs.Deploys.Versions == nil {
			rs.Deploys.Versions = []ReportVersion{}
		}
		if cur.stats.HasLatency {
			rs.LatencyCapMs = cur.hist.highestFiniteMs(in.unit)
		}
		c, p := cur.stats, prev.stats
		switch {
		case !rep.Compared:
			rs.State = reportSteady
			if c.Requests < changeMinRequests {
				rs.State = reportQuiet
			}
		case c.Requests < changeMinRequests:
			rs.State = reportQuiet
			if f, ok := trafficFlag(c, p); ok && f.Severity != "info" {
				f.Detail = fmt.Sprintf("%s requests, %s %s", fmtCount(c.Requests), fmtCount(p.Requests), was)
				rs.Flags = append(rs.Flags, f)
				rs.State = reportRegressed
			}
		case p.Requests == 0:
			rs.State = reportNew
		case p.Requests < changeMinRequests:
			rs.State = reportSteady
			rs.Note = fmt.Sprintf("Not compared: %s requests %s.", fmtCount(p.Requests), was)
		default:
			rs.Flags = reportFlags(c, p, was)
			rs.Improvements = improvementFlags(c, p, was)
			regs, imps := reportEndpointChanges(name, p, c, nsRequests)
			allEndpoints = append(allEndpoints, regs...)
			rs.Endpoints = limitEndpoints(regs, reportServiceEndpoints)
			rs.ImprovedEndpoints = limitEndpoints(imps, reportServiceImprovedEndpoints)
			switch {
			case hasRegression(rs.Flags):
				rs.State = reportRegressed
			case len(rs.Improvements) > 0:
				rs.State = reportImproved
			default:
				rs.State = reportSteady
			}
		}
		rep.Services = append(rep.Services, rs)
	}
	sort.SliceStable(allEndpoints, func(i, j int) bool { return endpointBefore(allEndpoints[i], allEndpoints[j], true) })
	rep.Endpoints = limitEndpoints(allEndpoints, reportNamespaceEndpoints)

	if !rep.Compared {
		rep.Notes = append(rep.Notes, fmt.Sprintf("Not compared with %s: span metrics cover only %s of it (%s of this period).",
			was, fmtShare(in.prev.coverage), fmtShare(in.cur.coverage)))
	}
	if !in.latency {
		rep.Notes = append(rep.Notes, "Latency was not read: no p95, p99 or latency regressions.")
	}
	rep.Notes = append(rep.Notes, reportDBQueriesNote)
	return rep
}

// reportNumbers is a period's stats as the report shows them.
func reportNumbers(s *spanWindowStats, secs float64) ReportNumbers {
	if secs <= 0 {
		secs = 1
	}
	return ReportNumbers{
		Requests: s.Requests, Errors: s.Errors, Rate: s.Requests / secs, ErrorRate: s.errorRate(),
		P95Ms: s.P95Ms, P99Ms: s.P99Ms, HasLatency: s.HasLatency,
	}
}

// reportFlags applies the change flags' rules (detectChanges) to two periods: the service's p95
// and errors, its traffic, and its endpoints whose p95 or errors grew most.
func reportFlags(cur, prev *spanWindowStats, was string) []ChangeFlag {
	b := changeBaseline{key: "last_week", since: "vs last week", was: was, current: cur, base: prev}
	flags := []ChangeFlag{}
	kinds := map[string]bool{}
	for _, f := range serviceFlags(b) {
		kinds[f.Kind] = true
		flags = append(flags, f)
	}
	if f, ok := trafficFlag(cur, prev); ok {
		f.Detail = fmt.Sprintf("%s requests, %s %s", fmtCount(cur.Requests), fmtCount(prev.Requests), was)
		flags = append(flags, f)
	}
	flags = append(flags, endpointFlags([]changeBaseline{b}, kinds)...)
	sortChangeFlags(flags)
	return flags
}

// improvementFlags is the service rules of serviceFlags the other way: p95 at most 1/1.5 of last
// week's and 50 ms lower, or the error rate down by a point and to at most half, from at least
// ten failed requests.
func improvementFlags(cur, prev *spanWindowStats, was string) []ChangeFlag {
	out := []ChangeFlag{}
	if cur.HasLatency && prev.HasLatency && cur.P95Ms > 0 {
		ratio := prev.P95Ms / cur.P95Ms
		if ratio >= changeLatencyRatio && prev.P95Ms-cur.P95Ms >= changeLatencyMinDeltaMs {
			out = append(out, ChangeFlag{
				Kind: "latency", Scope: "service", Baseline: "last_week", Severity: "info",
				Title:   fmt.Sprintf("p95 is %s× faster than last week", fmtRatio(ratio)),
				Detail:  fmt.Sprintf("%s now, %s %s", fmtLatency(cur.P95Ms), fmtLatency(prev.P95Ms), was),
				Current: cur.P95Ms, Previous: prev.P95Ms, score: ratio,
			})
		}
	}
	cr, pr := cur.errorRate(), prev.errorRate()
	if prev.Errors >= changeErrorMinCount && pr-cr >= changeErrorMinDeltaPts && (cr == 0 || pr/cr >= changeErrorRatio) {
		out = append(out, ChangeFlag{
			Kind: "errors", Scope: "service", Baseline: "last_week", Severity: "info",
			Title:   "Errors down vs last week",
			Detail:  fmt.Sprintf("%s of requests failed, %s %s", fmtPct(cr), fmtPct(pr), was),
			Current: cr, Previous: pr, score: pr - cr,
		})
	}
	return out
}

func hasRegression(flags []ChangeFlag) bool {
	for _, f := range flags {
		if f.Severity == "critical" || f.Severity == "warning" {
			return true
		}
	}
	return false
}

// reportEndpointChanges lists a service's endpoints that got worse and better, scored like the
// deployment comparison's (endpointChanges): a clear move of p95 or of the error rate, the moves
// added up (a doubled p95 weighs like 5 more points of errors), weighted by the endpoint's share
// of the traffic. Only endpoints the change flags look at count: enough requests in both
// periods and enough of the service's, no static assets. Significant marks the changes the
// change flags would flag. Pure.
func reportEndpointChanges(service string, prev, cur *spanWindowStats, nsRequests float64) (regressions, improvements []ReportEndpoint) {
	for key, e := range cur.Endpoints {
		p, ok := prev.Endpoints[key]
		if !ok || e.Requests < changeEndpointMinRequests || p.Requests < changeEndpointMinRequests || cur.Requests <= 0 {
			continue
		}
		share := e.Requests / cur.Requests
		if share < changeEndpointMinShare || isStaticEndpoint(e.Name) {
			continue
		}
		row := ReportEndpoint{
			Service: service, Name: e.Name, Kind: e.Kind,
			Requests: e.Requests, PreviousRequests: p.Requests,
			ErrorRate: e.errorRate(), PreviousErrorRate: p.errorRate(),
			P95Ms: e.P95Ms, PreviousP95Ms: p.P95Ms, HasP95: e.HasP95 && p.HasP95,
			share: share, nsShare: e.Requests / math.Max(nsRequests, e.Requests),
		}
		latRel, latDelta := 0.0, 0.0
		if row.HasP95 && p.P95Ms > 0 && e.P95Ms > 0 {
			latDelta = e.P95Ms - p.P95Ms
			latRel = math.Log2(e.P95Ms / p.P95Ms)
		}
		errDelta := row.ErrorRate - row.PreviousErrorRate
		slower := latDelta >= compareLatencyMinDeltaMs && e.P95Ms/p.P95Ms >= compareLatencyMinRatio
		faster := -latDelta >= compareLatencyMinDeltaMs && p.P95Ms/e.P95Ms >= compareLatencyMinRatio
		moreErrors := errDelta >= compareErrorMinDeltaPts && e.Errors >= compareErrorMinCount
		fewerErrors := -errDelta >= compareErrorMinDeltaPts && p.Errors >= compareErrorMinCount
		row.net = latRel*boolFloat(slower || faster) + errDelta/5*boolFloat(moreErrors || fewerErrors)
		row.LatencyChanged = slower || faster
		row.ErrorsChanged = moreErrors || fewerErrors
		switch {
		case row.net > 0:
			_, errSignificant := errorFlag(e.Errors, row.ErrorRate, row.PreviousErrorRate, changeEndpointErrorMinDelta)
			latSignificant := slower && e.P95Ms/p.P95Ms >= changeEndpointLatencyRatio && latDelta >= changeEndpointLatencyMinDelta
			row.Significant = errSignificant || latSignificant
			regressions = append(regressions, row)
		case row.net < 0:
			row.net = -row.net
			improvements = append(improvements, row)
		}
	}
	for _, list := range [][]ReportEndpoint{regressions, improvements} {
		sort.SliceStable(list, func(i, j int) bool { return endpointBefore(list[i], list[j], false) })
	}
	return regressions, improvements
}

// endpointBefore orders endpoint changes: significant first, then by score, weighted by the
// endpoint's share of its service's requests or, across services, of all requests.
func endpointBefore(a, b ReportEndpoint, acrossServices bool) bool {
	if a.Significant != b.Significant {
		return a.Significant
	}
	sa, sb := a.net*math.Sqrt(a.share), b.net*math.Sqrt(b.share)
	if acrossServices {
		sa, sb = a.net*math.Sqrt(a.nsShare), b.net*math.Sqrt(b.nsShare)
	}
	if sa != sb {
		return sa > sb
	}
	if a.Service != b.Service {
		return a.Service < b.Service
	}
	return a.Name < b.Name
}

func limitEndpoints(list []ReportEndpoint, n int) []ReportEndpoint {
	if len(list) > n {
		list = list[:n]
	}
	if list == nil {
		return []ReportEndpoint{}
	}
	return list
}

// reportDeploys lists each service's versions that started serving from fromMs on: first seen
// in a step starting then or later, and after the first step with any versioned request (a
// version serving when the version label starts was running before). Pure.
func (a *App) reportDeploys(series []smSeries, fromMs int64) map[string]ReportDeploys {
	l := a.otelCfg.Labels
	type versionAcc struct {
		first int64
	}
	byService := map[string]map[string]*versionAcc{}
	coverage := map[string]int64{}
	for _, s := range series {
		svc, v := s.labels[l.ServiceName], s.labels[l.ServiceVersion]
		if v == "" {
			continue
		}
		for _, p := range s.points {
			if p.value <= 0 {
				continue
			}
			if c, ok := coverage[svc]; !ok || p.startMs < c {
				coverage[svc] = p.startMs
			}
			if byService[svc] == nil {
				byService[svc] = map[string]*versionAcc{}
			}
			acc, ok := byService[svc][v]
			if !ok {
				acc = &versionAcc{first: p.startMs}
				byService[svc][v] = acc
			}
			if p.startMs < acc.first {
				acc.first = p.startMs
			}
		}
	}
	out := map[string]ReportDeploys{}
	for svc, versions := range byService {
		d := ReportDeploys{Known: true, Versions: []ReportVersion{}}
		for v, acc := range versions {
			if acc.first >= fromMs && acc.first > coverage[svc] {
				d.Versions = append(d.Versions, ReportVersion{Version: v, FirstSeen: acc.first})
			}
		}
		sort.Slice(d.Versions, func(i, j int) bool {
			if d.Versions[i].FirstSeen != d.Versions[j].FirstSeen {
				return d.Versions[i].FirstSeen > d.Versions[j].FirstSeen
			}
			return d.Versions[i].Version < d.Versions[j].Version
		})
		d.Count = len(d.Versions)
		if len(d.Versions) > reportMaxVersions {
			d.Versions = d.Versions[:reportMaxVersions]
		}
		out[svc] = d
	}
	return out
}

// reportBudget is the share of the error budget (1 - target) the failed requests used.
func reportBudget(cur, prev ReportNumbers, target float64) ReportBudget {
	b := ReportBudget{Target: target}
	budget := 1 - target
	if budget <= 0 {
		return b
	}
	if cur.Requests >= reportMinSLOSamples {
		b.EnoughData = true
		b.Used = cur.Errors / cur.Requests / budget
	}
	if prev.Requests >= reportMinSLOSamples {
		b.PreviousEnoughData = true
		b.PreviousUsed = prev.Errors / prev.Requests / budget
	}
	return b
}

// finishWeeklyReport adds what does not come from span metrics to a (kept) span-metric report:
// the error budgets for the target, the new error types, the order and the counts. It copies
// what it changes. Pure.
func finishWeeklyReport(base WeeklyReport, errs *reportErrorResult, target float64, now time.Time) WeeklyReport {
	rep := base
	rep.SLOTarget = target
	rep.GeneratedAt = now.UnixMilli()
	rep.Notes = append([]string(nil), base.Notes...)
	rep.Services = make([]ReportService, len(base.Services))
	was := "the 7 days before"
	if errs != nil {
		info := errs.info
		rep.ErrorTypes = &info
		if info.Note != "" {
			rep.Notes = append(rep.Notes, info.Note)
		}
		if info.HistoryFrom > 0 && info.HistoryFrom > base.From-reportWeek.Milliseconds() {
			was = "the traces before"
		}
	}
	var nsRequests float64
	for _, s := range base.Services {
		nsRequests += math.Max(s.Current.Requests, s.Previous.Requests)
	}
	for i, s := range base.Services {
		s.Flags = append([]ChangeFlag{}, s.Flags...)
		s.NewErrorTypes = []ReportErrorType{}
		if errs != nil && errs.info.Checked {
			for _, e := range errs.byService[s.Name] {
				s.NewErrorTypes = append(s.NewErrorTypes, e)
				s.Flags = append(s.Flags, ChangeFlag{
					Kind: "new_error", Scope: "service", Baseline: "history", Severity: "warning",
					Title:     "New error type: " + e.Type,
					Detail:    fmt.Sprintf("%s times this period, none in %s", fmtCount(e.Count), was),
					Current:   e.Count,
					ErrorType: e.Type,
					score:     e.Count,
				})
			}
			sortChangeFlags(s.Flags)
			if len(s.NewErrorTypes) > 0 && s.State != reportRegressed {
				s.State = reportRegressed
			}
		}
		s.Budget = reportBudget(s.Current, s.Previous, target)
		s.impact = serviceImpact(s, nsRequests)
		rep.Services[i] = s
	}
	rankReportServices(rep.Services)
	rep.Summary = summarize(rep.Services)
	return rep
}

// serviceImpact is how much a service's regressions matter, for the order: the biggest of its
// flags' changes (log2 of a latency or traffic ratio, a fifth of the error points, a new error
// type counting one; endpointChanges' scale), weighted by the square root of the service's
// share of the requests.
func serviceImpact(s ReportService, nsRequests float64) float64 {
	share := math.Max(s.Current.Requests, s.Previous.Requests) / math.Max(nsRequests, 1)
	var best float64
	for _, f := range s.Flags {
		var m float64
		switch f.Kind {
		case "latency":
			if f.Previous > 0 && f.Current > 0 {
				m = math.Log2(f.Current / f.Previous)
			}
		case "errors":
			m = (f.Current - f.Previous) / 5
		case "traffic":
			// Capped like trafficFlag's score: a drop to nothing is 100×, not millions.
			m = math.Min(math.Abs(math.Log2(math.Max(f.Current, 1)/math.Max(f.Previous, 1))), math.Log2(100))
		case "new_error":
			m = 1
		}
		best = math.Max(best, m)
	}
	return best * math.Sqrt(share)
}

// worstSeverity is the rank of a service's most severe flag (severityRank; 3 without flags).
func worstSeverity(s ReportService) int {
	worst := 3
	for _, f := range s.Flags {
		worst = min(worst, severityRank(f.Severity))
	}
	return worst
}

// rankReportServices puts the most important regression first: regressed services by their
// worst flag and impact, then new, improved, steady and quiet ones by their requests.
func rankReportServices(ss []ReportService) {
	sort.SliceStable(ss, func(i, j int) bool {
		a, b := ss[i], ss[j]
		if oa, ob := reportStateOrder[a.State], reportStateOrder[b.State]; oa != ob {
			return oa < ob
		}
		if a.State == reportRegressed {
			if wa, wb := worstSeverity(a), worstSeverity(b); wa != wb {
				return wa < wb
			}
			if a.impact != b.impact {
				return a.impact > b.impact
			}
		}
		if a.Current.Requests != b.Current.Requests {
			return a.Current.Requests > b.Current.Requests
		}
		return a.Name < b.Name
	})
}

func summarize(ss []ReportService) ReportSummary {
	out := ReportSummary{Services: len(ss)}
	for _, s := range ss {
		switch s.State {
		case reportRegressed:
			out.Regressed++
		case reportNew:
			out.New++
		case reportImproved:
			out.Improved++
		case reportSteady:
			out.Steady++
		case reportQuiet:
			out.Quiet++
		}
		out.Deploys += s.Deploys.Count
		out.NewErrorTypes += len(s.NewErrorTypes)
		if s.Budget.EnoughData && s.Budget.Used > 1 {
			out.OverBudget++
		}
	}
	return out
}
