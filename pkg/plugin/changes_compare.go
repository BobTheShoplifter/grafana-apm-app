package plugin

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// Deployment comparison: one version's deploy, before against after, like an APM tool's
// deployment tracking. The deploy time is when the version first served a request (span
// metrics by service_version, refined with TraceQL metrics; TraceQL alone for older versions); the windows before and after it are equally long (an hour by
// default, less when the deploy is more recent). Requests, errors and latency come from span
// metrics (every request); error types from the traces.

// DeploySide is the service's numbers on one side of the deploy.
type DeploySide struct {
	From      int64   `json:"from"`
	To        int64   `json:"to"`
	Requests  float64 `json:"requests"`
	Rate      float64 `json:"rate"`
	Errors    float64 `json:"errors"`
	ErrorRate float64 `json:"errorRate"`
	P50Ms     float64 `json:"p50Ms"`
	P95Ms     float64 `json:"p95Ms"`
	P99Ms     float64 `json:"p99Ms"`
}

// EndpointChange is one endpoint before and after the deploy.
type EndpointChange struct {
	Name            string  `json:"name"`
	Kind            string  `json:"kind"`
	BeforeRequests  float64 `json:"beforeRequests"`
	AfterRequests   float64 `json:"afterRequests"`
	BeforeErrorRate float64 `json:"beforeErrorRate"`
	AfterErrorRate  float64 `json:"afterErrorRate"`
	BeforeP95Ms     float64 `json:"beforeP95Ms"`
	AfterP95Ms      float64 `json:"afterP95Ms"`

	score float64
}

// ErrorTypeChange is one error type's occurrences before and after the deploy.
type ErrorTypeChange struct {
	Type string `json:"type"`
	// Where is the span name with most of the occurrences after the deploy.
	Where  string  `json:"where,omitempty"`
	Before float64 `json:"before"`
	After  float64 `json:"after"`
	// New is true when the type did not occur in the day before the deploy.
	New bool `json:"new"`
}

// DeploymentComparison is the /deployments/compare payload.
type DeploymentComparison struct {
	// Mode is "ok", or "unavailable" with Note saying why.
	Mode    string `json:"mode"`
	Note    string `json:"note,omitempty"`
	Version string `json:"version"`
	// Previous is the version that served most requests before the deploy.
	Previous   string `json:"previous,omitempty"`
	DeployedAt int64  `json:"deployedAt,omitempty"`
	WindowSec  int64  `json:"windowSec,omitempty"`
	// VersionShare is the share (0..1) of the requests after the deploy that the version served.
	VersionShare float64    `json:"versionShare"`
	Before       DeploySide `json:"before"`
	After        DeploySide `json:"after"`
	// Regressions and Improvements are the endpoints that changed most, worst (or best) first.
	Regressions  []EndpointChange `json:"regressions"`
	Improvements []EndpointChange `json:"improvements"`
	// ErrorTypes are the error types that are new after the deploy, then those that grew.
	ErrorTypes []ErrorTypeChange `json:"errorTypes"`
	// ErrorTypesChecked is false when the traces do not cover the window before the deploy.
	ErrorTypesChecked bool     `json:"errorTypesChecked"`
	Incomplete        []string `json:"incomplete,omitempty"`
}

func (r DeploymentComparison) uncacheable() bool { return len(r.Incomplete) > 0 }

const (
	compareDefaultWindow = time.Hour
	compareMaxWindow     = 24 * time.Hour
	compareCoarseStep    = 30 * time.Minute
	compareMaxRows       = 5
	compareMaxErrorTypes = 10
	// An error type is new after a deploy when it did not occur this long before it either.
	compareErrorHistory = 24 * time.Hour

	// Endpoints with fewer requests on either side are left out of the lists.
	compareEndpointMinRequests = 20
	compareLatencyMinDeltaMs   = 20.0
	compareLatencyMinRatio     = 1.25
	compareErrorMinDeltaPts    = 1.0
	compareErrorMinCount       = 3
	compareNewErrorMinCount    = 3
	compareGrownErrorMinCount  = 10
	compareGrownErrorRatio     = 3.0
)

func emptyDeploymentComparison(version, note string) DeploymentComparison {
	return DeploymentComparison{
		Mode: "unavailable", Note: note, Version: version,
		Regressions: []EndpointChange{}, Improvements: []EndpointChange{}, ErrorTypes: []ErrorTypeChange{},
	}
}

// handleDeploymentCompare serves GET /services/{namespace}/{service}/deployments/compare?version=&window=&environment=&tracesUid=
// window is in seconds (default an hour, at most a day).
func (a *App) handleDeploymentCompare(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	version := strings.TrimSpace(req.URL.Query().Get("version"))
	if version == "" || len(version) > 256 {
		http.Error(w, `{"error":"version is required"}`, http.StatusBadRequest)
		return
	}
	env := parseEnvironment(req)
	window := parseDurationParam(req, "window", compareDefaultWindow)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, emptyDeploymentComparison(version, "The comparison needs a traces datasource to find when the version was deployed."))
		return
	}
	now := time.Now()
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("deploycompare", orgID, roundedUnix(now), namespace, service, env, tracesUID, version, strconv.FormatInt(int64(window.Seconds()), 10))
	headers := req.Header
	a.writeCached(ctx, w, ck, "comparing the deployment failed", func(ctx context.Context) (any, error) {
		src := changeSources{prom: a.prom(ctx), caps: a.cachedOrDetectCapabilities(ctx), tempo: a.newTempoAPI(ctx, headers, tracesUID)}
		return a.compareDeployment(ctx, src, namespace, service, env, version, window, now), nil
	})
}

// versionFirstSeen lists the versions that served over the last 7 days, coarsely, and the
// bucket width. From span metrics by the hour when they carried the version from before it
// served (one cached query instead of seven days of TraceQL); for a version that predates
// that, from the traces in buckets of compareCoarseStep.
func (a *App) versionFirstSeen(ctx context.Context, src changeSources, namespace, service, env, version string, now time.Time) ([]versionPresence, time.Duration, error) {
	t := detailTarget{namespace: namespace, service: service, env: env}
	if src.spanMetrics(t) {
		sm, err := a.spanMetricVersionPresences(ctx, src.prom, src.caps, t, now.Add(-tracesReach), now, log.DefaultLogger)
		if err == nil {
			labelStart := tracesCoverageStart(sm.presences)
			for _, p := range sm.presences {
				if p.Version == version && p.FirstMs > labelStart+sm.step.Milliseconds() {
					return sm.presences, sm.step, nil
				}
			}
		}
	}
	tctx, cancel := context.WithTimeout(ctx, changeTracesTimeout)
	defer cancel()
	ps, err := versionTimeline(tctx, src.tempo, a.serviceSelectors(namespace, service), now.Add(-tracesReach), now, compareCoarseStep)
	return ps, compareCoarseStep, err
}

// clampCompareWindow keeps the window between 5 minutes and a day, in whole minutes.
func clampCompareWindow(w time.Duration) time.Duration {
	if w <= 0 {
		w = compareDefaultWindow
	}
	if w < changeMinSinceDeploy {
		w = changeMinSinceDeploy
	}
	if w > compareMaxWindow {
		w = compareMaxWindow
	}
	return w.Truncate(time.Minute)
}

// compareDeployment finds when version was deployed and compares the windows around it.
func (a *App) compareDeployment(ctx context.Context, src changeSources, namespace, service, env, version string, window time.Duration, now time.Time) DeploymentComparison {
	if src.tempo == nil {
		return emptyDeploymentComparison(version, "The comparison needs a traces datasource to find when the version was deployed.")
	}
	window = clampCompareWindow(window)
	sel := a.serviceSelectors(namespace, service)

	// When did the version first serve? First over the last 7 days, coarsely.
	coarse, coarseStep, err := a.versionFirstSeen(ctx, src, namespace, service, env, version, now)
	if err != nil {
		return emptyDeploymentComparison(version, "Tempo did not answer when the version was deployed: "+truncateStr(err.Error()))
	}
	var mine *versionPresence
	for i := range coarse {
		if coarse[i].Version == version {
			mine = &coarse[i]
		}
	}
	if mine == nil {
		return emptyDeploymentComparison(version, "No requests were served by this version in the traces of the last 7 days.")
	}
	coverage := tracesCoverageStart(coarse)
	if mine.FirstMs <= coverage+coarseStep.Milliseconds() {
		return emptyDeploymentComparison(version, fmt.Sprintf(
			"This version was already running when the traces begin (%s), so there is nothing before it to compare with.",
			time.UnixMilli(coverage).UTC().Format(time.RFC3339)))
	}

	// Then to the minute (or a 60th of the window), with the versions on both sides.
	fineStep := changeStep(window, 60)
	fineFrom := time.UnixMilli(mine.FirstMs).Add(-coarseStep - window)
	fineTo := time.UnixMilli(mine.FirstMs).Add(coarseStep + window)
	if fineTo.After(now) {
		fineTo = now
	}
	tctx, cancel := context.WithTimeout(ctx, changeTracesTimeout)
	fine, err := versionTimeline(tctx, src.tempo, sel, fineFrom, fineTo, fineStep)
	cancel()
	deployedAt := mine.FirstMs
	if err == nil {
		for _, p := range fine {
			if p.Version == version {
				deployedAt = p.FirstMs
			}
		}
	} else {
		fine = coarse
	}
	at := time.UnixMilli(deployedAt)
	w := window
	if since := now.Sub(at).Truncate(time.Minute); since < w {
		w = since
	}
	if w < changeMinSinceDeploy {
		r := emptyDeploymentComparison(version, fmt.Sprintf("Deployed %s ago. Compare again in a few minutes, once there is traffic after the deploy.", now.Sub(at).Round(time.Minute)))
		r.DeployedAt = deployedAt
		return r
	}

	resp := emptyDeploymentComparison(version, "")
	resp.Mode = "ok"
	resp.DeployedAt = deployedAt
	resp.WindowSec = int64(w.Seconds())
	resp.Previous = busiestBetween(fine, deployedAt-w.Milliseconds(), deployedAt, version)
	resp.VersionShare = versionShare(fine, version, deployedAt, deployedAt+w.Milliseconds())

	// Span metrics on both sides, and the error types from the traces, in parallel.
	windows := []spanWindow{
		{key: "before", end: at, dur: w},
		{key: "after", end: at.Add(w), dur: w},
	}
	// The error types: the two windows to the minute, and (coarsely) the day before them, so a
	// type that only shows up now and then is not called new.
	histFrom := at.Add(-w - compareErrorHistory)
	if c := time.UnixMilli(coverage); histFrom.Before(c) {
		histFrom = c
	}
	histTo := at.Add(-w)
	errQ := "{" + sel.svc + " && status=error} | count_over_time() by (event.exception.type, span:name)"
	var res spanWindowResult
	var errSeries, histSeries []tmSeries
	var errTypesErr, histErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		res = a.querySpanWindows(ctx, src.prom, src.caps, a.spanRequestFilter(namespace, service, env), windows)
	}()
	go func() {
		defer wg.Done()
		ectx, ecancel := context.WithTimeout(ctx, changeTracesTimeout)
		defer ecancel()
		errSeries, errTypesErr = src.tempo.metricsRange(ectx, errQ, at.Add(-w), at.Add(w), fineStep)
	}()
	if histTo.Sub(histFrom) >= fineStep {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ectx, ecancel := context.WithTimeout(ctx, changeTracesTimeout)
			defer ecancel()
			histSeries, histErr = src.tempo.metricsRange(ectx, errQ, histFrom, histTo, changeStep(histTo.Sub(histFrom), 48))
		}()
	}
	wg.Wait()
	resp.Incomplete = append(resp.Incomplete, res.failed...)
	resp.Before = deploySide(windows[0], res.get("before"))
	resp.After = deploySide(windows[1], res.get("after"))
	resp.Regressions, resp.Improvements = endpointChanges(res.get("before"), res.get("after"))
	switch {
	case errTypesErr != nil || histErr != nil:
		resp.Incomplete = append(resp.Incomplete, "error types")
	case coverage > at.Add(-w).UnixMilli():
		// The traces start inside the window before: a type missing there may just be older.
	default:
		resp.ErrorTypesChecked = true
		resp.ErrorTypes = errorTypeChanges(errSeries, deployedAt, seenErrorTypes(histSeries))
	}
	return resp
}

// seenErrorTypes is the set of error types with any occurrence in the series.
func seenErrorTypes(series []tmSeries) map[string]bool {
	seen := map[string]bool{}
	for _, s := range series {
		for _, pt := range s.Points {
			if finite(pt.Value) > 0 {
				seen[s.Labels["event.exception.type"]] = true
				break
			}
		}
	}
	return seen
}

// versionShare is the share of requests in buckets [from, to) that version served. Pure.
func versionShare(ps []versionPresence, version string, from, to int64) float64 {
	var mine, all float64
	for _, p := range ps {
		n := p.requestsBetween(from, to)
		all += n
		if p.Version == version {
			mine += n
		}
	}
	if all <= 0 {
		return 0
	}
	return mine / all
}

func deploySide(w spanWindow, s *spanWindowStats) DeploySide {
	side := DeploySide{From: w.start().UnixMilli(), To: w.end.UnixMilli()}
	if s == nil {
		return side
	}
	side.Requests, side.Errors = s.Requests, s.Errors
	side.Rate = s.Requests / math.Max(w.dur.Seconds(), 1)
	side.ErrorRate = s.errorRate()
	side.P50Ms, side.P95Ms, side.P99Ms = s.P50Ms, s.P95Ms, s.P99Ms
	return side
}

// endpointChanges lists the endpoints that got worse and better, by how much their p95 and
// error rate moved, weighted by their traffic. Tiny endpoints and static assets are left out.
// Pure, for tests.
func endpointChanges(before, after *spanWindowStats) (regressions, improvements []EndpointChange) {
	regressions, improvements = []EndpointChange{}, []EndpointChange{}
	if before == nil || after == nil || after.Requests <= 0 {
		return regressions, improvements
	}
	for key, e := range after.Endpoints {
		prev, ok := before.Endpoints[key]
		if !ok || e.Requests < compareEndpointMinRequests || prev.Requests < compareEndpointMinRequests || isStaticEndpoint(e.Name) {
			continue
		}
		c := EndpointChange{
			Name: e.Name, Kind: e.Kind,
			BeforeRequests: prev.Requests, AfterRequests: e.Requests,
			BeforeErrorRate: prev.errorRate(), AfterErrorRate: e.errorRate(),
			BeforeP95Ms: prev.P95Ms, AfterP95Ms: e.P95Ms,
		}
		latDelta := 0.0
		latRel := 0.0
		if e.HasP95 && prev.HasP95 && prev.P95Ms > 0 && e.P95Ms > 0 {
			latDelta = e.P95Ms - prev.P95Ms
			latRel = math.Log2(e.P95Ms / prev.P95Ms)
		}
		errDelta := c.AfterErrorRate - c.BeforeErrorRate
		slower := latDelta >= compareLatencyMinDeltaMs && e.P95Ms/prev.P95Ms >= compareLatencyMinRatio
		faster := -latDelta >= compareLatencyMinDeltaMs && prev.P95Ms/e.P95Ms >= compareLatencyMinRatio
		moreErrors := errDelta >= compareErrorMinDeltaPts && e.Errors >= compareErrorMinCount
		fewerErrors := -errDelta >= compareErrorMinDeltaPts && prev.Errors >= compareErrorMinCount
		// Only clear moves count, and they add up: a doubled p95 (1) weighs like 5 more points of
		// errors. Slower but with far fewer errors is, on the whole, better.
		net := latRel*boolFloat(slower || faster) + errDelta/5*boolFloat(moreErrors || fewerErrors)
		weight := math.Sqrt(e.Requests / after.Requests)
		switch {
		case net > 0:
			c.score = net * weight
			regressions = append(regressions, c)
		case net < 0:
			c.score = -net * weight
			improvements = append(improvements, c)
		}
	}
	for _, list := range [][]EndpointChange{regressions, improvements} {
		sort.Slice(list, func(i, j int) bool {
			if list[i].score != list[j].score {
				return list[i].score > list[j].score
			}
			return list[i].Name < list[j].Name
		})
	}
	if len(regressions) > compareMaxRows {
		regressions = regressions[:compareMaxRows]
	}
	if len(improvements) > compareMaxRows {
		improvements = improvements[:compareMaxRows]
	}
	return regressions, improvements
}

func boolFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// errorTypeChanges compares each error type's occurrences in buckets before and from the
// deploy: new types first (none before the deploy, nor in the history), then those that grew
// a lot. Errors without an exception type are left out (the error rate counts them). Pure.
func errorTypeChanges(series []tmSeries, deployedAt int64, history map[string]bool) []ErrorTypeChange {
	type acc struct {
		c       ErrorTypeChange
		byWhere map[string]float64
	}
	by := map[string]*acc{}
	for _, s := range series {
		typ := s.Labels["event.exception.type"]
		if typ == "" {
			continue
		}
		a, ok := by[typ]
		if !ok {
			a = &acc{c: ErrorTypeChange{Type: typ}, byWhere: map[string]float64{}}
			by[typ] = a
		}
		for _, pt := range s.Points {
			v := finite(pt.Value)
			if v <= 0 {
				continue
			}
			if pt.TimeMs < deployedAt {
				a.c.Before += v
			} else {
				a.c.After += v
				a.byWhere[s.Labels["name"]] += v
			}
		}
	}
	out := []ErrorTypeChange{}
	for _, a := range by {
		c := a.c
		c.New = c.Before == 0 && !history[c.Type]
		switch {
		case c.New && c.After >= compareNewErrorMinCount:
		case !c.New && c.After >= compareGrownErrorMinCount && c.After >= compareGrownErrorRatio*c.Before:
		default:
			continue
		}
		best := 0.0
		for where, n := range a.byWhere {
			if n > best || (n == best && where < c.Where) {
				c.Where, best = where, n
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].New != out[j].New {
			return out[i].New
		}
		if out[i].After != out[j].After {
			return out[i].After > out[j].After
		}
		return out[i].Type < out[j].Type
	})
	if len(out) > compareMaxErrorTypes {
		out = out[:compareMaxErrorTypes]
	}
	return out
}
