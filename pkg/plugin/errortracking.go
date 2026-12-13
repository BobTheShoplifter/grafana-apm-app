package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/fingerprint"
)

// Error tracking for the service page: the service's errors grouped by stack trace, like an
// APM tool's error tracking, from EVERY error span (TraceQL metrics), not from a sample.
//
//   - An error recorded with an exception event is grouped by its type and the top in-app
//     frames of exception.stacktrace (fingerprint.ComputeStack): one group per throw site,
//     whatever the message says, and the same group across deploys.
//   - A failed request or call without an exception event (a 5xx answer, a failed database
//     or HTTP call) is grouped by span kind and name. Internal spans that only pass an error
//     up from a child carry no event and are left out, so an error counts once.
//
// Counts and the trend cover the page window. First seen looks back further: a cached query
// over the 7 days before the window (error spans only, which keeps it affordable). "New since
// <version>" compares first seen with when the latest service.version started serving, from a
// cached 24-hour version timeline of the service's requests (a version lookup over 7 days of
// requests is too slow to run per page). The affected endpoints, message and trace of each
// group come from the newest error traces (a sample).

const (
	errorFirstSeenLookback = 7 * 24 * time.Hour
	errorHistoryStep       = 10 * time.Minute
	errorDeployLookback    = 24 * time.Hour
	errorDeployStep        = 5 * time.Minute
	errorGroupsMax         = 50
	errorExampleTraces     = 60
	errorExampleSpans      = 20
	errorTargetedSearches  = 4
	errorTargetedTop       = 10
	errorEndpointsMax      = 3
)

// The history and the version timeline change slowly and cost the most, so they live longer
// than the 30-second response cache. A failed history is remembered briefly so a slow Tempo is
// not asked again on every load.
var (
	errorHistoryCache  = newTTLCache(10 * time.Minute)
	errorHistoryMisses = newTTLCache(2 * time.Minute)
	errorDeployCache   = newTTLCache(5 * time.Minute)
)

func newTTLCache(ttl time.Duration) *responseCache {
	c := newResponseCache()
	c.ttl = ttl
	return c
}

// ErrorTrackingGroup is one group of errors over the window.
type ErrorTrackingGroup struct {
	Fingerprint string `json:"fingerprint"`
	// Kind is "exception" (recorded with an exception event) or "status" (a failed request or
	// call without one).
	Kind string `json:"kind"`
	Type string `json:"type"`
	// Message is the newest message, normalized (numbers, ids, emails and URLs replaced).
	Message string `json:"message,omitempty"`
	// Where is the span the error was recorded on; SpanKind its kind. Peer is the host or
	// database a failed call went to (from the newest traces).
	Where    string `json:"where"`
	SpanKind string `json:"spanKind,omitempty"`
	Peer     string `json:"peer,omitempty"`
	// StatusCode is the HTTP status of the request it failed (from the newest traces).
	StatusCode string `json:"statusCode,omitempty"`
	// Frames are the top in-app stack frames, innermost first, as "function (file)".
	Frames []string `json:"frames,omitempty"`
	// Stack is the same frames with their lines, from the busiest stack variant, and
	// StackVersion the service version that recorded it: the code they link to.
	Stack        []fingerprint.StackFrame `json:"stack,omitempty"`
	StackVersion string                   `json:"stackVersion,omitempty"`
	Count        float64                  `json:"count"`
	Buckets      []float64                `json:"buckets"`
	// FirstSeen looks back up to 7 days before the window; FirstSeenBeyond says the group was
	// already there when that lookback starts. LastSeen is within the window.
	FirstSeen       int64 `json:"firstSeen"`
	FirstSeenBeyond bool  `json:"firstSeenBeyond,omitempty"`
	LastSeen        int64 `json:"lastSeen"`
	// New is true when the group first appeared after the latest version started serving.
	New bool `json:"new"`
	// Versions are the service versions it happened on in the window.
	Versions []string `json:"versions,omitempty"`
	// Endpoints are the requests it happened in, most frequent first (from the newest traces).
	Endpoints []string `json:"endpoints,omitempty"`
	TraceID   string   `json:"traceId,omitempty"`
	SpanID    string   `json:"spanId,omitempty"`
}

// ErrorDeploy is the latest version of the service and when it started serving.
type ErrorDeploy struct {
	Version string `json:"version"`
	// At is when it started serving (unix ms), 0 when that was before the version lookback.
	At       int64  `json:"at"`
	Previous string `json:"previous,omitempty"`
}

// ErrorTrackingResponse is the /errors payload.
type ErrorTrackingResponse struct {
	// Mode is "traceql" when Tempo answered, else "unavailable".
	Mode   string               `json:"mode"`
	Note   string               `json:"note,omitempty"`
	Groups []ErrorTrackingGroup `json:"groups"`
	// Errors is the number of errors in the window, all groups together.
	Errors float64 `json:"errors"`
	// GroupCount is the number of groups in the window; Groups lists the largest of them.
	GroupCount int `json:"groupCount"`
	// BucketMs is the width of a trend bucket.
	BucketMs int64 `json:"bucketMs"`
	// LookbackFrom is where first seen starts looking (unix ms).
	LookbackFrom int64        `json:"lookbackFrom"`
	Deploy       *ErrorDeploy `json:"deploy,omitempty"`
	// Incomplete names what Tempo did not answer for.
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r ErrorTrackingResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// handleServiceErrors serves GET /services/{namespace}/{service}/errors?from=&to=&tracesUid=
func (a *App) handleServiceErrors(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, emptyErrorTracking("traces datasource not configured"))
		return
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("serviceerrors", orgID, roundedUnix(from), roundedUnix(to), namespace, service, tracesUID)
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying service errors failed", func(ctx context.Context) (any, error) {
		api := a.newTempoAPI(ctx, headers, tracesUID)
		if api == nil {
			return emptyErrorTracking("traces datasource not configured"), nil
		}
		return a.queryServiceErrors(ctx, api, orgID+"|"+tracesUID, namespace, service, from, to), nil
	})
}

func emptyErrorTracking(note string) ErrorTrackingResponse {
	return ErrorTrackingResponse{Mode: "unavailable", Note: note, Groups: []ErrorTrackingGroup{}}
}

// errorQueries are the TraceQL queries of the error tracking.
type errorQueries struct {
	// window: errors in the window by identity and version, bucketed; also asked as an instant
	// query for the counts (groupErrorSeries).
	window string
	// history: the same over the lookback, without the version (resource attributes cost a
	// scan of every span's resource).
	history string
	// versions: the service's requests by version.
	versions string
	// examples: the newest error spans with the requests they happened in.
	examples string
}

const errorSelect = ` | select(span:name, span:kind, status, statusMessage, event.exception.type, event.exception.message, ` +
	`event.exception.stacktrace, span.error.type, span.http.response.status_code, span.server.address, span.db.system) ` +
	`with (most_recent=true)`

// errorSearch finds error spans with the requests they happened in, and the ones outside any
// request (workers, jobs) on their own.
func errorSearch(requests, errs string) string {
	return "({" + requests + "} &>> " + errs + ") || " + errs + errorSelect
}

func (a *App) buildErrorQueries(namespace, service string) errorQueries {
	s := a.serviceSelectors(namespace, service)
	errs := "{" + s.svc + " && status=error}"
	by := `span:kind, span:name, event.exception.type, event.exception.stacktrace`
	return errorQueries{
		window:   errs + ` | count_over_time() by (` + by + `, resource.service.version)`,
		history:  errs + ` | count_over_time() by (` + by + `)`,
		versions: "{" + s.ep + `} | count_over_time() by (resource.service.version)`,
		examples: errorSearch(s.ep, errs),
	}
}

// errorHistory is the first bucket each group was seen in over the lookback.
type errorHistory struct {
	From int64 `json:"from"`
	// StepMs is the bucket width; FirstEnd maps a fingerprint to the end of its first bucket.
	StepMs   int64            `json:"stepMs"`
	FirstEnd map[string]int64 `json:"firstEnd"`
}

// versionSpan is when one version served requests.
type versionSpan struct {
	Version  string `json:"version"`
	FirstEnd int64  `json:"firstEnd"`
	LastEnd  int64  `json:"lastEnd"`
}

// errVersionTimeline is the service's versions over the deploy lookback.
type errVersionTimeline struct {
	From     int64         `json:"from"`
	StepMs   int64         `json:"stepMs"`
	Versions []versionSpan `json:"versions"`
}

func (a *App) queryServiceErrors(ctx context.Context, api *tempoAPI, scope, namespace, service string, from, to time.Time) ErrorTrackingResponse {
	logger := log.DefaultLogger.With("handler", "service-errors", "service", service)
	q := a.buildErrorQueries(namespace, service)
	step := metricsStep(from, to)

	var (
		wg                         sync.WaitGroup
		window, totals             []tmSeries
		hist                       *errorHistory
		vers                       *errVersionTimeline
		sample                     []tempoTrace
		wErr, tErr, hErr, vErr     error
		sErr                       error
		histFrom, histEnd, verFrom time.Time
	)
	histEnd = ceilTime(from, errorHistoryStep)
	histFrom = histEnd.Add(-errorFirstSeenLookback)
	verFrom = to.Add(-errorDeployLookback)
	if from.Before(verFrom) {
		verFrom = from
	}
	wg.Add(5)
	go func() { defer wg.Done(); window, wErr = api.metricsRange(ctx, q.window, from, to, step) }()
	go func() { defer wg.Done(); totals, tErr = api.metricsInstant(ctx, q.window, from, to) }()
	go func() {
		defer wg.Done()
		hist, hErr = cachedErrorHistory(ctx, api, scope+"|"+namespace+"|"+service, q.history, histFrom, histEnd)
	}()
	go func() {
		defer wg.Done()
		vers, vErr = cachedVersionTimeline(ctx, api, scope+"|"+namespace+"|"+service, q.versions, verFrom, to)
	}()
	go func() {
		defer wg.Done()
		sample, sErr = api.search(ctx, q.examples, from, to, errorExampleTraces, errorExampleSpans)
	}()
	wg.Wait()
	if wErr != nil {
		logger.Warn("error tracking query failed", "error", wErr)
		return emptyErrorTracking("Tempo did not answer the TraceQL metrics query. Try a shorter time range.")
	}

	resp := ErrorTrackingResponse{Mode: "traceql", BucketMs: step.Milliseconds(), LookbackFrom: from.UnixMilli()}
	if tErr != nil {
		logger.Warn("error counts query failed", "error", tErr)
		resp.Incomplete = append(resp.Incomplete, "exact counts")
		totals = nil
	}
	groups := groupErrorSeries(window, totals, from, to, step)
	if hErr != nil {
		logger.Warn("error history query failed", "error", hErr)
		resp.Incomplete = append(resp.Incomplete, "first seen before the window")
	} else {
		resp.LookbackFrom = hist.From
		applyErrorHistory(groups, hist)
	}
	if vErr != nil {
		logger.Warn("version timeline query failed", "error", vErr)
		resp.Incomplete = append(resp.Incomplete, "deployments")
	} else {
		resp.Deploy = latestDeploy(vers, groups, step.Milliseconds())
		markNewErrors(groups, resp.Deploy)
	}
	if sErr != nil {
		logger.Warn("error examples search failed", "error", sErr)
		resp.Incomplete = append(resp.Incomplete, "endpoints and examples")
	} else {
		attachErrorTrackingExamples(groups, sample)
		a.searchMissingExamples(ctx, api, namespace, service, groups, from, to, logger)
	}
	resp.Groups = finishErrorGroups(groups)
	resp.Errors, resp.GroupCount = errorTotals(groups)
	if len(resp.Incomplete) > 0 {
		resp.Note = "Tempo did not answer for: " + strings.Join(resp.Incomplete, ", ")
	}
	return resp
}

func ceilTime(t time.Time, d time.Duration) time.Time {
	if r := t.Truncate(d); !r.Equal(t) {
		return r.Add(d)
	}
	return t
}

// cachedErrorHistory runs the lookback query, cached per service and lookback end. The history
// starts where Tempo was asked from: metricsRange moves a lookback as long as Tempo's limit
// forward (clampTempoRange), and a group in the first bucket Tempo answers for was there when
// the history starts (FirstSeenBeyond, "or earlier").
func cachedErrorHistory(ctx context.Context, api *tempoAPI, scope, query string, from, to time.Time) (*errorHistory, error) {
	key := cacheKey("errhistory", scope, query, roundedUnix(to))
	if _, failed := errorHistoryMisses.get(key); failed {
		return nil, errHistoryRecentlyFailed
	}
	data, err := errorHistoryCache.getOrCompute(ctx, key, func(ctx context.Context) (any, error) {
		series, err := api.metricsRange(ctx, query, from, to, errorHistoryStep)
		if err != nil {
			errorHistoryMisses.set(key, []byte("1"))
			return nil, err
		}
		return buildErrorHistory(series, clampTempoRange(from, to, errorHistoryStep), errorHistoryStep), nil
	})
	if err != nil {
		return nil, err
	}
	var h errorHistory
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

type historyError string

func (e historyError) Error() string { return string(e) }

const errHistoryRecentlyFailed = historyError("the error history query failed a moment ago")

// buildErrorHistory keeps the end of each group's first bucket. Pure, for tests.
func buildErrorHistory(series []tmSeries, from time.Time, step time.Duration) errorHistory {
	h := errorHistory{From: from.UnixMilli(), StepMs: step.Milliseconds(), FirstEnd: map[string]int64{}}
	for _, s := range series {
		id, ok := identifyErrorSeries(s.Labels)
		if !ok {
			continue
		}
		for _, p := range s.Points {
			if finite(p.Value) <= 0 {
				continue
			}
			if cur, seen := h.FirstEnd[id.fp]; !seen || p.TimeMs < cur {
				h.FirstEnd[id.fp] = p.TimeMs
			}
			break
		}
	}
	return h
}

// cachedVersionTimeline runs the version query, cached per service for a few minutes.
func cachedVersionTimeline(ctx context.Context, api *tempoAPI, scope, query string, from, to time.Time) (*errVersionTimeline, error) {
	key := cacheKey("errversions", scope, query, roundedUnix(to.Truncate(errorDeployStep)), roundedUnix(from.Truncate(errorDeployStep)))
	data, err := errorDeployCache.getOrCompute(ctx, key, func(ctx context.Context) (any, error) {
		series, err := api.metricsRange(ctx, query, from, to, errorDeployStep)
		if err != nil {
			return nil, err
		}
		return buildVersionTimeline(series, from, errorDeployStep), nil
	})
	if err != nil {
		return nil, err
	}
	var v errVersionTimeline
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// buildVersionTimeline keeps each version's first and last bucket. Pure, for tests.
func buildVersionTimeline(series []tmSeries, from time.Time, step time.Duration) errVersionTimeline {
	t := errVersionTimeline{From: from.UnixMilli(), StepMs: step.Milliseconds(), Versions: []versionSpan{}}
	for _, s := range series {
		v := versionSpan{Version: s.Labels["resource.service.version"]}
		for _, p := range s.Points {
			if finite(p.Value) <= 0 {
				continue
			}
			if v.FirstEnd == 0 || p.TimeMs < v.FirstEnd {
				v.FirstEnd = p.TimeMs
			}
			if p.TimeMs > v.LastEnd {
				v.LastEnd = p.TimeMs
			}
		}
		if v.LastEnd > 0 {
			t.Versions = append(t.Versions, v)
		}
	}
	return t
}

// errorIdentity is the group an error span belongs to.
type errorIdentity struct {
	fp, kind, exType, where, spanKind, stack string
}

// identifyErrorSeries reads a group-by series' identity.
func identifyErrorSeries(l map[string]string) (errorIdentity, bool) {
	return identifyError(l["kind"], l["name"], l["event.exception.type"], l["event.exception.stacktrace"])
}

// identifyError groups one error span: by type and stack when it carries an exception event,
// by span kind and name when it is a failed request or call without one. An internal span
// without an exception only passes an error up and is not a group of its own.
func identifyError(spanKind, name, exType, stack string) (errorIdentity, bool) {
	id := errorIdentity{exType: exType, where: name, spanKind: spanKind, stack: stack}
	switch {
	case exType != "" || stack != "":
		id.kind = "exception"
		id.fp = fingerprint.ComputeStack(exType, fingerprint.StackMessage(stack), stack, name).Value
	case spanKind == "server" || spanKind == "consumer" || spanKind == "client" || spanKind == "producer":
		id.kind = "status"
		sum := sha256.Sum256([]byte(spanKind + "\x00" + name))
		id.fp = "status:" + hex.EncodeToString(sum[:8])
	default:
		return id, false
	}
	return id, true
}

type errorGroupAcc struct {
	g ErrorTrackingGroup
	// rawType is exception.type as recorded (Type may come from the stack instead).
	rawType  string
	firstEnd int64
	stepMs   int64
	lastEnd  int64
	// versions maps each version the group was thrown on to the end of its first bucket with
	// that version in the window.
	versions map[string]int64
	// Where the error is most often recorded (a stack group can span several span names).
	whereCount map[string]float64
	stackCount float64
	endpoints  map[string]int
	codes      map[string]int
	exampleAt  float64
	sampled    bool
	// A failed request is explained when the sampled request also holds an exception: the
	// exception's group is that failure, so the request is not listed again.
	explained, unexplained int
}

// windowSlots are the end-stamped buckets Tempo returns over [from, to]: the sample at T
// counts (T-step, T]. The first slot is the first T after from; the one at or before from
// counts time before the window.
func windowSlots(from, to time.Time, step time.Duration) (first int64, n int) {
	s := step.Milliseconds()
	first = (from.UnixMilli()/s + 1) * s
	last := ((to.UnixMilli() + s - 1) / s) * s
	if last < first {
		last = first
	}
	return first, int((last-first)/s) + 1
}

// groupErrorSeries folds the window query into groups: the trend from its range answer
// (series), the counts from its instant answer over exactly the window (totals, matched by
// labels). The range answer's first and last slots reach past the window's edges, so its sum
// also counts errors outside the window; it is the count only when totals is nil (the instant
// query did not answer). Pure, for tests.
func groupErrorSeries(series, totals []tmSeries, from, to time.Time, step time.Duration) map[string]*errorGroupAcc {
	first, n := windowSlots(from, to, step)
	s := step.Milliseconds()
	exact := make(map[string]float64, len(totals))
	for _, t := range totals {
		exact[labelsKey(t.Labels)] += finite(t.Value)
	}
	groups := map[string]*errorGroupAcc{}
	for _, se := range series {
		id, ok := identifyErrorSeries(se.Labels)
		if !ok {
			continue
		}
		want, known := exact[labelsKey(se.Labels)]
		if totals != nil && (!known || want <= 0) {
			continue // only outside the window
		}
		var count float64
		var seriesFirst int64
		acc := groups[id.fp]
		for _, p := range se.Points {
			v := finite(p.Value)
			idx := int((p.TimeMs - first) / s)
			if v <= 0 || p.TimeMs < first || idx >= n {
				continue
			}
			if acc == nil {
				acc = newErrorGroupAcc(id, n, s)
				groups[id.fp] = acc
			}
			acc.g.Buckets[idx] += v
			count += v
			if seriesFirst == 0 || p.TimeMs < seriesFirst {
				seriesFirst = p.TimeMs
			}
			if acc.firstEnd == 0 || p.TimeMs < acc.firstEnd {
				acc.firstEnd = p.TimeMs
			}
			if p.TimeMs > acc.lastEnd {
				acc.lastEnd = p.TimeMs
			}
		}
		if count == 0 {
			continue
		}
		if totals != nil {
			count = want
		}
		acc.g.Count += count
		acc.whereCount[id.where] += count
		if ver := se.Labels["resource.service.version"]; ver != "" {
			if cur, seen := acc.versions[ver]; !seen || seriesFirst < cur {
				acc.versions[ver] = seriesFirst
			}
		}
		// The busiest stack variant names the frames and the message. A series is one variant on
		// one version, so its lines are that version's code.
		if id.stack != "" && count > acc.stackCount {
			acc.stackCount = count
			acc.g.Stack = fingerprint.GroupFrames(fingerprint.ParseStack(id.stack))
			acc.g.StackVersion = se.Labels["resource.service.version"]
			acc.g.Frames = frameStrings(acc.g.Stack)
			if msg := fingerprint.StackMessage(id.stack); msg != "" {
				acc.g.Message = fingerprint.Normalize(msg)
			}
		}
	}
	for _, acc := range groups {
		acc.g.FirstSeen = max(acc.firstEnd-s, from.UnixMilli())
		acc.g.LastSeen = min(acc.lastEnd, to.UnixMilli())
	}
	return groups
}

func newErrorGroupAcc(id errorIdentity, buckets int, stepMs int64) *errorGroupAcc {
	acc := &errorGroupAcc{
		g: ErrorTrackingGroup{
			Fingerprint: id.fp, Kind: id.kind, Type: id.exType, Where: id.where, SpanKind: id.spanKind,
			Buckets: make([]float64, buckets),
		},
		rawType:    id.exType,
		stepMs:     stepMs,
		versions:   map[string]int64{},
		whereCount: map[string]float64{},
		endpoints:  map[string]int{},
		codes:      map[string]int{},
	}
	if acc.g.Type == "" && id.stack != "" {
		acc.g.Type = stackType(id.stack)
	}
	return acc
}

// stackType is the exception class a stack trace starts with ("TypeError: ..."), for errors
// recorded without exception.type.
func stackType(stack string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(stack), "\n")
	typ, _, found := strings.Cut(line, ": ")
	if !found || strings.ContainsAny(typ, " \t()") || len(typ) > 120 {
		return ""
	}
	return typ
}

func frameStrings(frames []fingerprint.StackFrame) []string {
	out := make([]string, 0, len(frames))
	for _, f := range frames {
		out = append(out, f.String())
	}
	return out
}

// applyErrorHistory moves first seen back to the group's first bucket in the lookback.
func applyErrorHistory(groups map[string]*errorGroupAcc, h *errorHistory) {
	for fp, end := range h.FirstEnd {
		acc, ok := groups[fp]
		if !ok {
			continue
		}
		start := end - h.StepMs
		if start < acc.g.FirstSeen {
			acc.g.FirstSeen = max(start, h.From)
			acc.firstEnd = end
		}
		if start <= h.From {
			acc.g.FirstSeenBeyond = true
		}
	}
}

// latestDeploy is the version serving at the end and when it started. A version the error
// query saw that the (cached) timeline does not know yet is newer still: it started in the
// window, at the first error bucket that version shows up in (not the group's: a group thrown
// on the old version all along is thrown on the new one only since it serves). Of several such
// versions, the one that showed up last is the newest.
func latestDeploy(t *errVersionTimeline, groups map[string]*errorGroupAcc, stepMs int64) *ErrorDeploy {
	if t == nil {
		return nil
	}
	known := map[string]bool{}
	var latest, prev *versionSpan
	for i := range t.Versions {
		v := &t.Versions[i]
		known[v.Version] = true
		if latest == nil || v.LastEnd > latest.LastEnd || (v.LastEnd == latest.LastEnd && v.FirstEnd > latest.FirstEnd) {
			latest = v
		}
	}
	if latest == nil || latest.Version == "" {
		return nil
	}
	for i := range t.Versions {
		v := &t.Versions[i]
		if v != latest && v.Version != "" && (prev == nil || v.LastEnd > prev.LastEnd) {
			prev = v
		}
	}
	d := &ErrorDeploy{Version: latest.Version}
	// A deploy is where the version changes. One version all along may only mean the data
	// starts there, so it gives no time.
	if prev != nil && prev.FirstEnd < latest.FirstEnd {
		d.Previous = prev.Version
		if start := latest.FirstEnd - t.StepMs; start > t.From {
			d.At = start
		}
	}
	// Newer than the timeline: the first error bucket that version shows up in.
	freshStart := map[string]int64{}
	for _, acc := range groups {
		for v, firstEnd := range acc.versions {
			if cur, seen := freshStart[v]; !known[v] && (!seen || firstEnd-stepMs < cur) {
				freshStart[v] = firstEnd - stepMs
			}
		}
	}
	var fresh string
	var freshAt int64
	for v, at := range freshStart {
		if fresh == "" || at > freshAt || (at == freshAt && v > fresh) {
			fresh, freshAt = v, at
		}
	}
	if fresh != "" {
		return &ErrorDeploy{Version: fresh, At: freshAt, Previous: latest.Version}
	}
	return d
}

// markNewErrors flags the groups that first appeared after the latest version started serving
// and were not seen on an older version in the window.
func markNewErrors(groups map[string]*errorGroupAcc, d *ErrorDeploy) {
	if d == nil || d.At == 0 {
		return
	}
	for _, acc := range groups {
		if acc.g.FirstSeenBeyond || acc.firstEnd <= d.At {
			continue
		}
		older := false
		for v := range acc.versions {
			if v != d.Version {
				older = true
			}
		}
		acc.g.New = !older
	}
}

// attachErrorTrackingExamples takes each group's newest example (trace, span, message) and the
// requests it happened in from the sampled traces.
func attachErrorTrackingExamples(groups map[string]*errorGroupAcc, traces []tempoTrace) {
	for _, tr := range traces {
		var requests []tempoSpan
		for _, sp := range tr.Spans {
			if k := sp.Attrs["kind"]; k == "server" || k == "consumer" {
				requests = append(requests, sp)
			}
		}
		var exceptions []tempoSpan
		for _, sp := range tr.Spans {
			if sp.Attrs["status"] == "error" && (spanAttr(sp, "exception.type") != "" || spanAttr(sp, "exception.stacktrace") != "") {
				exceptions = append(exceptions, sp)
			}
		}
		for _, sp := range tr.Spans {
			if sp.Attrs["status"] != "error" {
				continue
			}
			id, ok := identifyError(sp.Attrs["kind"], sp.Name, spanAttr(sp, "exception.type"), spanAttr(sp, "exception.stacktrace"))
			if !ok {
				continue
			}
			acc, ok := groups[id.fp]
			if !ok {
				continue
			}
			acc.sampled = true
			if id.kind == "status" && (id.spanKind == "server" || id.spanKind == "consumer") {
				if holdsException(sp, exceptions) {
					acc.explained++
				} else {
					acc.unexplained++
				}
			}
			if req, found := enclosingRequest(sp, requests); found {
				acc.endpoints[req.Name]++
				if code := spanAttr(req, "http.response.status_code"); code != "" {
					acc.codes[code]++
				}
			}
			if sp.StartMs <= acc.exampleAt {
				continue
			}
			acc.exampleAt = sp.StartMs
			acc.g.TraceID, acc.g.SpanID = tr.TraceID, sp.SpanID
			msg := spanAttr(sp, "exception.message")
			if msg == "" {
				msg = sp.Attrs["statusMessage"]
			}
			if msg != "" {
				acc.g.Message = fingerprint.Normalize(msg)
			}
			if acc.g.Kind == "status" {
				acc.g.Type = statusErrorType(sp)
				acc.g.Peer = spanAttr(sp, "server.address")
				if db := spanAttr(sp, "db.system"); db != "" && acc.g.Peer == "" {
					acc.g.Peer = db
				}
			}
		}
	}
}

// statusErrorType names a failed request or call without an exception: its error.type, its
// HTTP status, or the database it called.
func statusErrorType(sp tempoSpan) string {
	code := spanAttr(sp, "http.response.status_code")
	switch t := spanAttr(sp, "error.type"); {
	case t != "" && t != code:
		return t
	case code != "":
		return "HTTP " + code
	case spanAttr(sp, "db.system") != "":
		return spanAttr(sp, "db.system") + " error"
	}
	return ""
}

// holdsException tells whether one of the exception spans ran inside the request span.
func holdsException(req tempoSpan, exceptions []tempoSpan) bool {
	for _, e := range exceptions {
		if e.SpanID == req.SpanID {
			continue
		}
		if r, ok := enclosingRequest(e, []tempoSpan{req}); ok && r.SpanID == req.SpanID {
			return true
		}
	}
	return false
}

// enclosingRequest is the innermost request span of the trace whose time contains the span (the
// span itself when it is a request).
func enclosingRequest(sp tempoSpan, requests []tempoSpan) (tempoSpan, bool) {
	var best tempoSpan
	found := false
	end := sp.StartMs + float64(sp.Duration.Milliseconds())
	for _, r := range requests {
		if r.SpanID == sp.SpanID {
			return r, true
		}
		rEnd := r.StartMs + float64(r.Duration.Milliseconds())
		if r.StartMs <= sp.StartMs+1 && end <= rEnd+1 && (!found || r.Duration < best.Duration) {
			best, found = r, true
		}
	}
	return best, found
}

// searchMissingExamples looks up the busiest groups the newest traces did not cover, a few
// small searches at once.
func (a *App) searchMissingExamples(ctx context.Context, api *tempoAPI, namespace, service string, groups map[string]*errorGroupAcc, from, to time.Time, logger log.Logger) {
	s := a.serviceSelectors(namespace, service)
	var missing []*errorGroupAcc
	for _, acc := range topErrorGroups(groups, errorTargetedTop) {
		if !acc.sampled && len(missing) < errorTargetedSearches {
			missing = append(missing, acc)
		}
	}
	var wg sync.WaitGroup
	results := make([][]tempoTrace, len(missing))
	for i, acc := range missing {
		where := mostCounted(acc.whereCount)
		sel := s.svc + " && status=error && span:name=" + traceQLQuote(where)
		if spanKinds[acc.g.SpanKind] {
			sel += " && span:kind=" + acc.g.SpanKind
		}
		if acc.rawType != "" {
			sel += " && event.exception.type=" + traceQLQuote(acc.rawType)
		}
		query := errorSearch(s.ep, "{"+sel+"}")
		wg.Add(1)
		go func(i int, query string) {
			defer wg.Done()
			tr, err := api.search(ctx, query, from, to, 5, errorExampleSpans)
			if err != nil {
				logger.Warn("error example search failed", "error", err)
				return
			}
			results[i] = tr
		}(i, query)
	}
	wg.Wait()
	for _, tr := range results {
		attachErrorTrackingExamples(groups, tr)
	}
}

// spanKinds are the values span:kind takes, safe to put in a query unquoted.
var spanKinds = map[string]bool{"server": true, "client": true, "producer": true, "consumer": true, "internal": true}

// explainedOnly is a failed-request group whose sampled requests all held an exception: those
// errors are that exception's group, so it is not a group of its own.
func (acc *errorGroupAcc) explainedOnly() bool { return acc.explained > 0 && acc.unexplained == 0 }

// errorTotals counts the errors and groups in the window, every group and not only the
// errorGroupsMax listed. Pure.
func errorTotals(groups map[string]*errorGroupAcc) (total float64, count int) {
	for _, acc := range groups {
		if acc.explainedOnly() {
			continue
		}
		total += acc.g.Count
		count++
	}
	return total, count
}

func topErrorGroups(groups map[string]*errorGroupAcc, n int) []*errorGroupAcc {
	out := make([]*errorGroupAcc, 0, len(groups))
	for _, acc := range groups {
		out = append(out, acc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].g.Count != out[j].g.Count {
			return out[i].g.Count > out[j].g.Count
		}
		return out[i].g.Fingerprint < out[j].g.Fingerprint
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func mostCounted[T int | float64](m map[string]T) string {
	best, bestN := "", T(0)
	for k, n := range m {
		if n > bestN || (n == bestN && k < best) {
			best, bestN = k, n
		}
	}
	return best
}

// finishErrorGroups sorts the groups by count and fills the fields joined from several sources.
func finishErrorGroups(groups map[string]*errorGroupAcc) []ErrorTrackingGroup {
	accs := topErrorGroups(groups, errorGroupsMax)
	out := make([]ErrorTrackingGroup, 0, len(accs))
	for _, acc := range accs {
		if acc.explainedOnly() {
			continue
		}
		g := acc.g
		g.Where = mostCounted(acc.whereCount)
		for v := range acc.versions {
			g.Versions = append(g.Versions, v)
		}
		sort.Strings(g.Versions)
		g.Endpoints = topKeys(acc.endpoints, errorEndpointsMax)
		if code := mostCounted(acc.codes); code != "" {
			g.StatusCode = code
		}
		if g.Type == "" {
			g.Type = "Error"
		}
		out = append(out, g)
	}
	return out
}

func topKeys(m map[string]int, n int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > n {
		keys = keys[:n]
	}
	return keys
}
