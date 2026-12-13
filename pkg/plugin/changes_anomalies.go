package plugin

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// What changed: a handful of findings about a service, like an APM tool's anomaly flags
// ("p95 is 3.1× last week", "Errors up since 1.42.0", "New error type: TimeoutError"). The
// window is compared with the same hours last week and, after a deploy, the hour before it,
// from span metrics (every request). New error types come from the traces. The rules are
// deliberately conservative: a minimum of traffic, absolute as well as relative deltas, no
// tiny endpoints. A quiet service gets no flags.

// ChangeFlag is one finding.
type ChangeFlag struct {
	// Kind is latency, errors, traffic or new_error.
	Kind string `json:"kind"`
	// Scope is service or endpoint.
	Scope string `json:"scope"`
	// Baseline is last_week, deploy or history (new error types: the hours before the window).
	Baseline string `json:"baseline"`
	// Severity is critical, warning or info.
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	// Current and Previous are the compared numbers: ms for latency, % for errors, requests
	// for traffic, occurrences for a new error type.
	Current      float64 `json:"current"`
	Previous     float64 `json:"previous"`
	Endpoint     string  `json:"endpoint,omitempty"`
	EndpointKind string  `json:"endpointKind,omitempty"`
	ErrorType    string  `json:"errorType,omitempty"`
	// Version and DeployedAt (unix ms) name the deploy a flag is relative to.
	Version    string `json:"version,omitempty"`
	DeployedAt int64  `json:"deployedAt,omitempty"`

	score float64
}

// ChangeWindowSummary is the service's numbers in one compared window.
type ChangeWindowSummary struct {
	Key       string  `json:"key"` // current | last_week | before_deploy | since_deploy
	From      int64   `json:"from"`
	To        int64   `json:"to"`
	Requests  float64 `json:"requests"`
	ErrorRate float64 `json:"errorRate"`
	P50Ms     float64 `json:"p50Ms"`
	P95Ms     float64 `json:"p95Ms"`
	P99Ms     float64 `json:"p99Ms"`
}

// ServiceChangesResponse is the /anomalies payload.
type ServiceChangesResponse struct {
	// Flags, most important first; empty when nothing changed.
	Flags []ChangeFlag `json:"flags"`
	// Quiet is true when the window has too little traffic to compare.
	Quiet bool `json:"quiet,omitempty"`
	// LastWeekChecked is true when last week had enough traffic to compare with.
	LastWeekChecked bool `json:"lastWeekChecked"`
	// Deploy is the latest deploy in reach; DeployChecked whether the window was compared with
	// the hour before it.
	Deploy        *DeployEvent `json:"deploy,omitempty"`
	DeployChecked bool         `json:"deployChecked"`
	// ErrorTypesChecked is true when the traces reach back far enough to call an error type new.
	ErrorTypesChecked bool `json:"errorTypesChecked"`
	// ErrorTypesWindow is set when new error types were looked for in only part of the window
	// ("the last 24 hours" of a long one).
	ErrorTypesWindow string `json:"errorTypesWindow,omitempty"`
	// LastWeekPartial is set when span metrics cover clearly less of last week's hours than of
	// these (LastWeekCoverage, 0..1, of them): last week is then not compared.
	LastWeekPartial  bool                  `json:"lastWeekPartial,omitempty"`
	LastWeekCoverage float64               `json:"lastWeekCoverage,omitempty"`
	Windows          []ChangeWindowSummary `json:"windows"`
	// Incomplete names the comparisons whose queries failed.
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r ServiceChangesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// The rules' thresholds.
const (
	// A window needs this many requests before anything is compared.
	changeMinRequests = 100
	// Request volume is compared only when last week had this many.
	changeMinTrafficBaseline = 300
	changeTrafficDrop        = 0.5 // flagged at half of last week or less
	changeTrafficDropSevere  = 0.2
	changeTrafficSpike       = 2.0

	changeLatencyRatio       = 1.5
	changeLatencyMinDeltaMs  = 50.0
	changeLatencyRatioSevere = 3.0

	changeErrorMinCount      = 10
	changeErrorMinDeltaPts   = 1.0 // percentage points
	changeErrorRatio         = 2.0
	changeErrorSevereDeltaPt = 5.0

	// An endpoint is looked at alone when it has this many requests in both windows and this
	// share of the service's, and flagged only for bigger changes than the service.
	changeEndpointMinRequests     = 50
	changeEndpointMinShare        = 0.01
	changeEndpointLatencyRatio    = 2.0
	changeEndpointLatencyMinDelta = 100.0
	changeEndpointErrorMinDelta   = 5.0
	// An endpoint with this share of the traffic is the service: its own flag would repeat it.
	changeEndpointDominantShare = 0.8

	// A new error type needs this many occurrences in the window, and the traces to reach this
	// far back before it with none of them.
	changeNewErrorMinCount = 10
	changeNewErrorHistory  = 6 * time.Hour
	changeNewErrorMax      = 2

	// The deploy comparison: the hour before the deploy against at least this much after it.
	changeDeployBaseline = time.Hour
	changeMinSinceDeploy = 5 * time.Minute
	// Deploys this long before the window still count as "the latest deploy".
	changeDeployLookback = 24 * time.Hour

	changeMaxFlags      = 6
	changeTracesTimeout = 20 * time.Second
)

// changeSources are the datasources a change analysis reads.
type changeSources struct {
	prom  *queries.PrometheusClient
	tempo *tempoAPI // nil without a traces datasource
	caps  queries.Capabilities
}

// handleServiceAnomalies serves GET /services/{namespace}/{service}/anomalies?from=&to=&environment=&tracesUid=
func (a *App) handleServiceAnomalies(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID != "" && !a.settings.TracesDataSource.Allows(tracesUID) {
		tracesUID = ""
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("anomalies", orgID, roundedUnix(from), roundedUnix(to), namespace, service, env, tracesUID)
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying service changes failed", func(ctx context.Context) (any, error) {
		src := changeSources{caps: a.cachedOrDetectCapabilities(ctx)}
		if c := a.prom(ctx); c != nil {
			src.prom = c.WithMaxResponseBytes(spanMetricsMaxResponse)
		}
		if tracesUID != "" {
			src.tempo = a.newTempoAPI(ctx, headers, tracesUID)
		}
		return a.serviceChanges(ctx, src, namespace, service, env, from, to), nil
	})
}

// deployScan is what the traces (or ReplicaSets) say about deploys around the window.
type deployScan struct {
	deploys    []DeployEvent // oldest first
	coverage   int64         // first bucket with traces, unix ms; 0 when unknown
	errorTypes []tmSeries    // errors by exception type over the same range
	step       time.Duration
	failed     []string
}

// scanChanges reads the deploys over [from, to] and, with errorTypesFrom set, the error types
// over [errorTypesFrom, to]. Deploys come from the versions on the traces, or with
// fromSpanMetrics from the versions in span metrics (TraceQL by version over the day or more
// the scan covers takes seconds to tens of seconds), and from ReplicaSets when the spans carry
// no version.
func (a *App) scanChanges(ctx context.Context, src changeSources, namespace, service, env string, from, to, errorTypesFrom time.Time, fromSpanMetrics bool) deployScan {
	scan := deployScan{step: changeStep(to.Sub(from), 288)}
	versioned := false
	sel := a.serviceSelectors(namespace, service)
	tctx, cancel := context.WithTimeout(ctx, changeTracesTimeout)
	defer cancel()
	var wg sync.WaitGroup
	var presences []versionPresence
	var smp smPresences
	var verErr, typesErr error
	fromSpanMetrics = fromSpanMetrics && src.spanMetrics(detailTarget{namespace: namespace, service: service, env: env})
	switch {
	case fromSpanMetrics:
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := detailTarget{namespace: namespace, service: service, env: env}
			smp, verErr = a.spanMetricVersionPresences(ctx, src.prom, src.caps, t, from, to, log.DefaultLogger)
		}()
	case src.tempo != nil:
		wg.Add(1)
		go func() {
			defer wg.Done()
			presences, verErr = versionTimeline(tctx, src.tempo, sel, from, to, scan.step)
		}()
	}
	if !errorTypesFrom.IsZero() && src.tempo != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := "{" + sel.svc + " && status=error} | count_over_time() by (event.exception.type)"
			scan.errorTypes, typesErr = errorTypesRange(tctx, src.tempo, q, errorTypesFrom, to, changeStep(to.Sub(errorTypesFrom), 288))
		}()
	}
	wg.Wait()
	if fromSpanMetrics && verErr == nil {
		presences, scan.step = smp.presences, smp.step
	}
	switch {
	case verErr != nil:
		scan.failed = append(scan.failed, "deploys")
	case fromSpanMetrics || src.tempo != nil:
		if !fromSpanMetrics {
			scan.coverage = tracesCoverageStart(presences)
			// The error types are known from their own scan on, whatever the deploys cover.
			if !errorTypesFrom.IsZero() && scan.coverage > 0 && scan.coverage < errorTypesFrom.UnixMilli() {
				scan.coverage = errorTypesFrom.UnixMilli()
			}
		}
		scan.deploys = deploysFromPresences(presences, scan.step)
		versioned = hasVersions(presences)
		if n := len(scan.deploys); n > 0 && src.tempo != nil {
			latest := &scan.deploys[n-1]
			latest.At = cachedDeployTime(tctx, src.tempo, sel, latest.Version, time.UnixMilli(latest.At), scan.step).UnixMilli()
		}
	}
	if fromSpanMetrics && typesErr == nil && scan.errorTypes != nil {
		// The error types' own range: as far back as Tempo keeps traces.
		scan.coverage = errorTypesFrom.UnixMilli()
		if oldest := time.Now().Add(-tracesReach).UnixMilli(); scan.coverage < oldest {
			scan.coverage = oldest
		}
		// Nor before the first request in span metrics: the traces they come from start then.
		if smp.firstMs > scan.coverage {
			scan.coverage = smp.firstMs
		}
	}
	if typesErr != nil {
		scan.failed = append(scan.failed, "new error types")
	}
	if !versioned && src.prom != nil {
		if rs, err := a.replicaSetDeploys(ctx, src.prom, namespace, service, from, to); err == nil {
			scan.deploys = rs
		}
	}
	return scan
}

// serviceChanges computes the flags for [from, to]. A window over longRangeThreshold compares
// span-metric answers the overview shares (longWindowWeeks) and checks new error types over its
// last 24 hours only (the traces before it are needed to call a type new). Deploys come from
// span metrics for a long window, and for any window when the metrics store counts them
// exactly per step (caps.SpanMetrics.Anchored); a short window's comparisons and error types
// stay as they are.
func (a *App) serviceChanges(ctx context.Context, src changeSources, namespace, service, env string, from, to time.Time) ServiceChangesResponse {
	logger := log.DefaultLogger.With("handler", "anomalies", "service", service)
	resp := ServiceChangesResponse{Flags: []ChangeFlag{}, Windows: []ChangeWindowSummary{}}
	window := to.Sub(from)
	if window < changeMinSinceDeploy {
		window = changeMinSinceDeploy
	}
	if window > tracesReach {
		window = tracesReach
	}
	from = to.Add(-window)
	target := detailTarget{namespace: namespace, service: service, env: env}
	long := isLongRange(from, to) && src.spanMetrics(target)

	// Deploys over the window and the day before it. Error types over the window and the
	// changeNewErrorHistory before it, the least that tells a new type (a short window's scan
	// is then hours of error spans, not a day); a long window checks its last 24 hours against
	// the day before them.
	lookback := window + changeDeployLookback
	if lookback > tracesReach {
		lookback = tracesReach
	}
	errFrom, errScanFrom := from, from.Add(-changeNewErrorHistory)
	if long {
		errFrom = to.Add(-longRangeTraceWindow)
		errScanFrom = errFrom.Add(-changeDeployLookback)
		resp.ErrorTypesWindow = "the last 24 hours"
	}
	// This window and the same window last week do not depend on the deploy: read them while
	// the deploys and error types are scanned. Only the deploy windows wait for the scan.
	// Whenever the page reads span metrics, they come from the overview's own plan (its
	// answers for this week are shared, last week's are step-aligned and cached by the metrics
	// store) instead of an instant query per window that reads every bucket of every endpoint
	// again: 5s on a 3-hour window of a busy service while the page loads.
	weeksFromPlan := long || (src.caps.SpanMetrics.Anchored && src.spanMetrics(target) && window >= spanMetricsMinWindow)
	current := spanWindow{key: "current", end: to, dur: window}
	lastWeek := spanWindow{key: "last_week", end: to.Add(-weekOffset), dur: window}
	var stats map[string]*spanWindowStats
	var coverage []float64
	var weekFailed []string
	var weeks sync.WaitGroup
	weeks.Add(1)
	go func() {
		defer weeks.Done()
		stats, coverage, weekFailed = a.changeWindowStats(ctx, src, target, weeksFromPlan, current, lastWeek, nil, logger)
	}()

	deploysFromSpanMetrics := long || (src.caps.SpanMetrics.Anchored && src.spanMetrics(target))
	scan := a.scanChanges(ctx, src, namespace, service, env, to.Add(-lookback), to, errScanFrom, deploysFromSpanMetrics)
	resp.Incomplete = append(resp.Incomplete, scan.failed...)
	if n := len(scan.deploys); n > 0 {
		d := scan.deploys[n-1]
		resp.Deploy = &d
	}

	// The deploy comparison: the hour before the deploy against the time since it.
	var deployWindows []spanWindow
	postKey := ""
	if d := resp.Deploy; d != nil {
		at := time.UnixMilli(d.At)
		postStart := at
		if postStart.Before(from) {
			postStart = from
		}
		if to.Sub(postStart) >= changeMinSinceDeploy {
			deployWindows = append(deployWindows, spanWindow{key: "before_deploy", end: at, dur: changeDeployBaseline})
			postKey = "current"
			if postStart.After(from) {
				postKey = "since_deploy"
				deployWindows = append(deployWindows, spanWindow{key: "since_deploy", end: to, dur: to.Sub(postStart)})
			}
		}
	}
	var deployRes spanWindowResult
	if len(deployWindows) > 0 {
		deployRes = a.querySpanWindows(ctx, src.prom, src.caps, a.spanRequestFilter(namespace, service, env), deployWindows)
	}
	weeks.Wait()
	for _, w := range deployWindows {
		if st := deployRes.get(w.key); st != nil {
			stats[w.key] = st
		}
	}
	resp.Incomplete = appendMissing(resp.Incomplete, append(weekFailed, deployRes.failed...)...)
	if len(resp.Incomplete) > 0 {
		logger.Warn("change comparisons failed", "parts", resp.Incomplete)
	}
	for _, w := range append([]spanWindow{current, lastWeek}, deployWindows...) {
		if s := stats[w.key]; s != nil {
			resp.Windows = append(resp.Windows, windowSummary(w, s))
		}
	}

	in := changeInputs{cur: stats["current"], lastWeek: stats["last_week"], errorWindow: "this window"}
	// Span metrics cover clearly less of last week's hours than of these: no comparison.
	if coverage != nil && weekCoveragePartial(coverage[0], coverage[1]) {
		in.lastWeek = nil
		resp.LastWeekPartial = true
		resp.LastWeekCoverage = coverage[1]
	}
	if postKey != "" {
		in.deploy = resp.Deploy
		in.beforeDeploy = stats["before_deploy"]
		in.sinceDeploy = stats[postKey]
	}
	if scan.coverage > 0 && errFrom.Sub(time.UnixMilli(scan.coverage)) >= changeNewErrorHistory && scan.errorTypes != nil {
		in.errorTypesChecked = true
		in.newErrors = newErrorTypes(scan.errorTypes, errFrom)
		in.errorHistory = errFrom.Sub(time.UnixMilli(scan.coverage))
		if long {
			in.errorWindow = "the last 24 hours"
		}
	}
	out := detectChanges(in)
	resp.Flags = out.flags
	resp.Quiet = out.quiet
	resp.LastWeekChecked = out.lastWeekChecked
	resp.DeployChecked = out.deployChecked
	resp.ErrorTypesChecked = in.errorTypesChecked && !out.quiet
	return resp
}

// changeWindowStats reads this window, the same window last week and the deploy windows, and
// how much of this window and last week's span metrics cover ([this, last]; nil when unknown).
// A long window reads the overview's shared day-aligned answers for the two weeks; the rest is
// two instant queries, whatever the number of windows.
func (a *App) changeWindowStats(ctx context.Context, src changeSources, t detailTarget, long bool, current, lastWeek spanWindow, deployWindows []spanWindow, logger log.Logger) (map[string]*spanWindowStats, []float64, []string) {
	stats := map[string]*spanWindowStats{}
	instant := deployWindows
	if !long {
		instant = append([]spanWindow{current, lastWeek}, deployWindows...)
	}
	var coverage []float64
	var failed []string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if long {
			w, ok := a.longWindowWeeks(ctx, src.prom, src.caps, t, true, current.start(), current.end, logger)
			if !ok {
				failed = []string{"requests", "latency"}
				return
			}
			stats["current"], stats["last_week"] = w.cur, w.last
			coverage = []float64{w.curCov, w.lastCov}
			return
		}
		scope := trafficScope{namespace: t.namespace, service: t.service, env: t.env}
		if this, last, ok := a.weekCoverage(ctx, src.prom, src.caps, scope, current.start(), current.end); ok {
			coverage = []float64{this, last}
		}
	}()
	var res spanWindowResult
	if len(instant) > 0 {
		res = a.querySpanWindows(ctx, src.prom, src.caps, a.spanRequestFilter(t.namespace, t.service, t.env), instant)
	}
	wg.Wait()
	for _, w := range instant {
		if s := res.get(w.key); s != nil {
			stats[w.key] = s
		}
	}
	return stats, coverage, append(failed, res.failed...)
}

func windowSummary(w spanWindow, s *spanWindowStats) ChangeWindowSummary {
	return ChangeWindowSummary{
		Key: w.key, From: w.start().UnixMilli(), To: w.end.UnixMilli(),
		Requests: s.Requests, ErrorRate: s.errorRate(),
		P50Ms: s.P50Ms, P95Ms: s.P95Ms, P99Ms: s.P99Ms,
	}
}

// newErrorType is an error type that appeared in the window.
type newErrorType struct {
	Type    string
	Count   float64
	FirstMs int64
}

// newErrorTypes lists the error types seen from `from` on and never before it in the series,
// busiest first. Errors without an exception type are not a type. Pure.
func newErrorTypes(series []tmSeries, from time.Time) []newErrorType {
	fromMs := from.UnixMilli()
	var out []newErrorType
	for _, s := range series {
		typ := s.Labels["event.exception.type"]
		if typ == "" {
			continue
		}
		var before, in float64
		var first int64
		for _, pt := range s.Points {
			v := finite(pt.Value)
			if v <= 0 {
				continue
			}
			if pt.TimeMs < fromMs {
				before += v
				continue
			}
			in += v
			if first == 0 || pt.TimeMs < first {
				first = pt.TimeMs
			}
		}
		if before > 0 || in < changeNewErrorMinCount {
			continue
		}
		out = append(out, newErrorType{Type: typ, Count: in, FirstMs: first})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// changeInputs is everything the rules look at.
type changeInputs struct {
	cur, lastWeek             *spanWindowStats
	deploy                    *DeployEvent
	beforeDeploy, sinceDeploy *spanWindowStats
	newErrors                 []newErrorType
	errorTypesChecked         bool
	errorHistory              time.Duration
	// errorWindow names where the new error types were looked for: "this window", or "the last
	// 24 hours" of a long one.
	errorWindow string
}

type changeOutcome struct {
	flags                          []ChangeFlag
	quiet                          bool
	lastWeekChecked, deployChecked bool
}

// changeBaseline names what a window is compared with, for the titles.
type changeBaseline struct {
	key     string // last_week | deploy
	since   string // "vs last week" | "since 1.42.0"
	was     string // "last week" | "before the deploy"
	deploy  *DeployEvent
	current *spanWindowStats
	base    *spanWindowStats
}

func (b changeBaseline) stamp(f ChangeFlag) ChangeFlag {
	f.Baseline = b.key
	if b.deploy != nil {
		f.Version = b.deploy.Version
		f.DeployedAt = b.deploy.At
	}
	return f
}

// deployLabel names a deploy in a title: its version, or "the last rollout".
func deployLabel(d *DeployEvent) string {
	if d.Version == "" {
		return "the last rollout"
	}
	return shortVersionLabel(d.Version)
}

// shortVersionLabel cuts commit and image digests to 12 characters, like the UI does.
func shortVersionLabel(v string) string {
	for _, prefix := range []string{"sha256:", "sha-", ""} {
		rest, ok := strings.CutPrefix(v, prefix)
		if !ok || len(rest) <= 12 || !isHex(rest) {
			continue
		}
		return prefix + rest[:12]
	}
	return truncateRunes(v, 40)
}

func isHex(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return s != ""
}

// detectChanges applies the rules. Pure, for tests.
func detectChanges(in changeInputs) changeOutcome {
	var out changeOutcome
	if in.cur == nil || in.cur.Requests < changeMinRequests {
		out.quiet = true
		out.flags = []ChangeFlag{}
		return out
	}
	var baselines []changeBaseline
	if in.deploy != nil && in.sinceDeploy != nil && in.beforeDeploy != nil &&
		in.sinceDeploy.Requests >= changeMinRequests && in.beforeDeploy.Requests >= changeMinRequests {
		label := deployLabel(in.deploy)
		baselines = append(baselines, changeBaseline{
			key: "deploy", since: "since " + label, was: "in the hour before " + label,
			deploy: in.deploy, current: in.sinceDeploy, base: in.beforeDeploy,
		})
		out.deployChecked = true
	}
	if in.lastWeek != nil && in.lastWeek.Requests >= changeMinRequests {
		baselines = append(baselines, changeBaseline{
			key: "last_week", since: "vs last week", was: "the same hours last week",
			current: in.cur, base: in.lastWeek,
		})
		out.lastWeekChecked = true
	}

	var flags []ChangeFlag
	serviceKinds := map[string]bool{}
	for _, b := range baselines {
		for _, f := range serviceFlags(b) {
			// The deploy comes first: the same change vs last week says less.
			if serviceKinds[f.Kind] {
				continue
			}
			serviceKinds[f.Kind] = true
			flags = append(flags, f)
		}
	}
	if out.lastWeekChecked {
		if f, ok := trafficFlag(in.cur, in.lastWeek); ok {
			flags = append(flags, f)
		}
	}
	flags = append(flags, endpointFlags(baselines, serviceKinds)...)
	for i, e := range in.newErrors {
		if i == changeNewErrorMax {
			break
		}
		f := ChangeFlag{
			Kind: "new_error", Scope: "service", Baseline: "history", Severity: "warning",
			Title:     "New error type: " + e.Type,
			Detail:    fmt.Sprintf("%s times in %s, none in the %s before it", fmtCount(e.Count), orDefault(in.errorWindow, "this window"), fmtHours(in.errorHistory)),
			Current:   e.Count,
			ErrorType: e.Type,
			score:     e.Count,
		}
		if d := in.deploy; d != nil && e.FirstMs >= d.At-time.Minute.Milliseconds() {
			f.Detail += ", first seen after " + deployLabel(d)
			f.Version = d.Version
			f.DeployedAt = d.At
		}
		flags = append(flags, f)
	}

	sortChangeFlags(flags)
	if len(flags) > changeMaxFlags {
		flags = flags[:changeMaxFlags]
	}
	if flags == nil {
		flags = []ChangeFlag{}
	}
	out.flags = flags
	return out
}

// sortChangeFlags puts the most important flag first: the most severe, the service's own before
// an endpoint's, then the biggest change.
func sortChangeFlags(flags []ChangeFlag) {
	sort.SliceStable(flags, func(i, j int) bool {
		ri, rj := severityRank(flags[i].Severity), severityRank(flags[j].Severity)
		if ri != rj {
			return ri < rj
		}
		if (flags[i].Scope == "service") != (flags[j].Scope == "service") {
			return flags[i].Scope == "service"
		}
		return flags[i].score > flags[j].score
	})
}

func severityRank(s string) int {
	switch s {
	case "critical":
		return 0
	case "warning":
		return 1
	}
	return 2
}

// serviceFlags compares the service's latency and errors with one baseline.
func serviceFlags(b changeBaseline) []ChangeFlag {
	var out []ChangeFlag
	cur, base := b.current, b.base
	if cur.HasLatency && base.HasLatency && base.P95Ms > 0 {
		ratio := cur.P95Ms / base.P95Ms
		if ratio >= changeLatencyRatio && cur.P95Ms-base.P95Ms >= changeLatencyMinDeltaMs {
			title := fmt.Sprintf("p95 is %s× last week", fmtRatio(ratio))
			if b.key == "deploy" {
				title = fmt.Sprintf("p95 up %s× %s", fmtRatio(ratio), b.since)
			}
			out = append(out, b.stamp(ChangeFlag{
				Kind: "latency", Scope: "service", Severity: severityFor(ratio >= changeLatencyRatioSevere),
				Title:   title,
				Detail:  fmt.Sprintf("%s now, %s %s", fmtLatency(cur.P95Ms), fmtLatency(base.P95Ms), b.was),
				Current: cur.P95Ms, Previous: base.P95Ms, score: ratio,
			}))
		}
	}
	if f, ok := errorFlag(cur.Errors, cur.errorRate(), base.errorRate(), changeErrorMinDeltaPts); ok {
		f.Scope = "service"
		f.Title = "Errors up " + b.since
		f.Detail = fmt.Sprintf("%s of requests failed, %s %s", fmtPct(f.Current), fmtPct(f.Previous), b.was)
		out = append(out, b.stamp(f))
	}
	return out
}

// errorFlag applies the error rule to one pair of rates (in %).
func errorFlag(errors, cur, base, minDelta float64) (ChangeFlag, bool) {
	delta := cur - base
	if errors < changeErrorMinCount || delta < minDelta || (base > 0 && cur/base < changeErrorRatio) {
		return ChangeFlag{}, false
	}
	return ChangeFlag{
		Kind: "errors", Severity: severityFor(delta >= changeErrorSevereDeltaPt),
		Current: cur, Previous: base, score: delta,
	}, true
}

func severityFor(severe bool) string {
	if severe {
		return "critical"
	}
	return "warning"
}

// trafficFlag flags a large drop or spike in requests against last week.
func trafficFlag(cur, lastWeek *spanWindowStats) (ChangeFlag, bool) {
	if lastWeek.Requests < changeMinTrafficBaseline {
		return ChangeFlag{}, false
	}
	ratio := cur.Requests / lastWeek.Requests
	f := ChangeFlag{
		Kind: "traffic", Scope: "service", Baseline: "last_week",
		Current: cur.Requests, Previous: lastWeek.Requests,
		Detail: fmt.Sprintf("%s requests, %s the same hours last week", fmtCount(cur.Requests), fmtCount(lastWeek.Requests)),
	}
	switch {
	case ratio <= changeTrafficDrop:
		f.Title = fmt.Sprintf("Requests down %d%% vs last week", int(math.Round((1-ratio)*100)))
		f.Severity = severityFor(ratio <= changeTrafficDropSevere)
		f.score = 1 / math.Max(ratio, 0.01)
	case ratio >= changeTrafficSpike:
		f.Title = fmt.Sprintf("Requests up %s× vs last week", fmtRatio(ratio))
		f.Severity = "info"
		f.score = ratio
	default:
		return ChangeFlag{}, false
	}
	return f, true
}

// endpointFlags finds the endpoint whose p95 regressed most and the one whose errors grew
// most, over every baseline, ignoring small endpoints and static assets.
func endpointFlags(baselines []changeBaseline, serviceKinds map[string]bool) []ChangeFlag {
	var bestLat, bestErr *ChangeFlag
	for _, b := range baselines {
		for key, e := range b.current.Endpoints {
			prev, ok := b.base.Endpoints[key]
			if !ok || e.Requests < changeEndpointMinRequests || prev.Requests < changeEndpointMinRequests {
				continue
			}
			share := e.Requests / b.current.Requests
			if share < changeEndpointMinShare || isStaticEndpoint(e.Name) {
				continue
			}
			dominant := share >= changeEndpointDominantShare
			if e.HasP95 && prev.HasP95 && prev.P95Ms > 0 && (!dominant || !serviceKinds["latency"]) {
				ratio := e.P95Ms / prev.P95Ms
				if ratio >= changeEndpointLatencyRatio && e.P95Ms-prev.P95Ms >= changeEndpointLatencyMinDelta {
					title := fmt.Sprintf("p95 of %s is %s× last week", e.Name, fmtRatio(ratio))
					if b.key == "deploy" {
						title = fmt.Sprintf("p95 of %s up %s× %s", e.Name, fmtRatio(ratio), b.since)
					}
					f := b.stamp(ChangeFlag{
						Kind: "latency", Scope: "endpoint", Severity: severityFor(ratio >= changeLatencyRatioSevere),
						Title:    title,
						Detail:   fmt.Sprintf("%s now, %s %s", fmtLatency(e.P95Ms), fmtLatency(prev.P95Ms), b.was),
						Current:  e.P95Ms,
						Previous: prev.P95Ms,
						Endpoint: e.Name, EndpointKind: e.Kind,
						score: ratio * math.Sqrt(share),
					})
					if bestLat == nil || f.score > bestLat.score {
						bestLat = &f
					}
				}
			}
			if !dominant || !serviceKinds["errors"] {
				if f, ok := errorFlag(e.Errors, e.errorRate(), prev.errorRate(), changeEndpointErrorMinDelta); ok {
					f = b.stamp(f)
					f.Scope = "endpoint"
					f.Endpoint, f.EndpointKind = e.Name, e.Kind
					f.Title = fmt.Sprintf("Errors up on %s %s", e.Name, b.since)
					f.Detail = fmt.Sprintf("%s of its requests failed, %s %s", fmtPct(f.Current), fmtPct(f.Previous), b.was)
					f.score *= math.Sqrt(share)
					if bestErr == nil || f.score > bestErr.score {
						bestErr = &f
					}
				}
			}
		}
	}
	var out []ChangeFlag
	for _, f := range []*ChangeFlag{bestLat, bestErr} {
		if f != nil {
			out = append(out, *f)
		}
	}
	return out
}

// isStaticEndpoint reports whether a span name is a static asset route, not an API.
func isStaticEndpoint(name string) bool {
	_, route := parseHTTPSpanName(name)
	return route != "" && isNoisyRoute(route)
}

// fmtLatency renders milliseconds like the UI: "12.3ms", "820ms", "1.24s".
func fmtLatency(ms float64) string {
	switch {
	case ms < 100:
		return fmt.Sprintf("%.1fms", ms)
	case ms < 1000:
		return fmt.Sprintf("%.0fms", ms)
	}
	return fmt.Sprintf("%.2fs", ms/1000)
}

func fmtRatio(r float64) string {
	if r >= 10 {
		return fmt.Sprintf("%.0f", r)
	}
	return fmt.Sprintf("%.1f", r)
}

func fmtPct(p float64) string {
	if p > 0 && p < 0.1 {
		return "<0.1%"
	}
	return fmt.Sprintf("%.1f%%", p)
}

func fmtCount(n float64) string {
	n = math.Round(n)
	if n >= 1e6 {
		return fmt.Sprintf("%.1fM", n/1e6)
	}
	if n >= 1e4 {
		return fmt.Sprintf("%.0fk", n/1e3)
	}
	if n >= 1e3 {
		return fmt.Sprintf("%.1fk", n/1e3)
	}
	return fmt.Sprintf("%.0f", n)
}

func fmtHours(d time.Duration) string {
	h := int(d.Hours())
	switch {
	case h >= 48:
		return fmt.Sprintf("%d days", h/24)
	case h == 1:
		return "hour"
	}
	return fmt.Sprintf("%d hours", h)
}

// appendMissing appends the names not already in list, in order. Pure.
func appendMissing(list []string, names ...string) []string {
	for _, n := range names {
		seen := false
		for _, have := range list {
			if have == n {
				seen = true
				break
			}
		}
		if !seen {
			list = append(list, n)
		}
	}
	return list
}
