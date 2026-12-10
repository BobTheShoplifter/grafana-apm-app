package plugin

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// N+1 detection — the Database tab's repeated-query patterns (issue #119 §4.3).
//
// A request has an N+1 pattern when it runs the same normalized statement at least
// nplusoneRepeatThreshold times. The scan checks every trace of the window, not a sample:
//
//  1. Two TraceQL searches (SQL and document stores, key-value stores) group each trace's
//     database client spans by statement (by(span.db.query.text)) or command
//     (by(span.db.operation.name)) and keep the groups repeated at least the threshold. Tempo
//     counts every span of a group (count(), sum(duration)) and returns the spans themselves up
//     to spss.
//  2. One search reads the service's own entry spans (server and consumer kind) of those traces
//     by trace:id. A repeat group belongs to the entry span whose time window holds it: the
//     service's own request, never Tempo's trace root, which is missing when a caller propagates
//     context without exporting its span ("<root span not yet received>"). Structural operators
//     (>>, &>>) cannot do this: Tempo matches nothing structural in a trace whose root never
//     arrived. A group that cannot be tied to exactly one request is left out, never guessed.
//  3. A pattern is (endpoint, database system, normalized statement): the requests it affected
//     out of the endpoint's requests in the window (TraceQL metrics, every span), the repeats per
//     request, and the time the repeated calls take. Worst first by the time they took.
//  4. For the worst patterns one example trace is read whole to find where the loop is: the
//     nearest parent of the repeated calls that calls the same function each time (findLoop).
//
// Cost: the window is capped at the last hour, each search at nplusoneTraceLimit traces and
// spss spans per group, the example reads at nplusoneWhereFetches traces, and the whole scan at
// nplusoneTimeout. The answer is kept (nplusoneAnswers): a minute for a live window, an hour for
// one that has settled.

const (
	// nplusoneWindowCap bounds the scanned window (the most recent slice of the selection).
	nplusoneWindowCap = time.Hour
	// nplusoneRepeatThreshold is how many times one request must run a statement to count.
	nplusoneRepeatThreshold = 10
	// nplusoneTraceLimit caps the traces each repeat search returns. A busy endpoint with an N+1
	// on every request fills it; the answer then says it is a lower bound.
	nplusoneTraceLimit = 500
	// Spans returned per repeat group. Tempo refuses more than 100. SQL spans carry their text,
	// so they are capped lower.
	nplusoneSpansKV  = 100
	nplusoneSpansSQL = 50
	// nplusoneEntryChunk is how many trace IDs one entry-span search asks for.
	nplusoneEntryChunk = 100
	// nplusoneMaxPatterns caps the patterns returned.
	nplusoneMaxPatterns = 30
	// nplusoneExamples is how many example traces a pattern lists.
	nplusoneExamples = 3
	// nplusoneWhereFetches is how many patterns get an example trace read whole for the loop.
	nplusoneWhereFetches = 6
	// nplusoneTimeout bounds the whole scan.
	nplusoneTimeout = 25 * time.Second
	// nplusoneSlackMs is how far (start times are rounded to the millisecond by some SDKs) a
	// child span may seem to start outside its parent.
	nplusoneSlackMs = 1.0
	// How long an answer is kept: a live window moves on, a settled one never changes.
	nplusoneKeepLive    = time.Minute
	nplusoneKeepSettled = time.Hour
)

var nplusoneAnswers = newChangeMemo[NPlusOneResponse]()

// NPlusOnePattern is one repeated statement in one endpoint's requests.
type NPlusOnePattern struct {
	// Endpoint is the service's own entry span (server or consumer span name, or the root span
	// of a scheduled job), EndpointKind server, consumer or job.
	Endpoint     string `json:"endpoint"`
	EndpointKind string `json:"endpointKind"`
	DBSystem     string `json:"dbSystem"`
	// Statement is the normalized statement, or the command of a key-value store.
	Statement string `json:"statement"`
	// Requests is how many requests ran it at least the threshold times; EndpointRequests how
	// many requests the endpoint served in the window (0 when unknown).
	Requests         int `json:"requests"`
	EndpointRequests int `json:"endpointRequests,omitempty"`
	// Repeats per affected request.
	MedianRepeats int `json:"medianRepeats"`
	MaxRepeats    int `json:"maxRepeats"`
	// Time the repeated calls took per affected request (median), their share of that
	// request's duration (median, 0..1: the wall time they cover, so parallel calls are not
	// counted twice), and the time over all affected requests (the sort key).
	MedianTimeMs float64 `json:"medianTimeMs"`
	MedianShare  float64 `json:"medianShare"`
	TotalTimeMs  float64 `json:"totalTimeMs"`
	// Where is the loop, from the first example (nil when it was not read).
	Where       *NPlusOneWhere    `json:"where,omitempty"`
	Examples    []NPlusOneExample `json:"examples"`
	Remediation string            `json:"remediation"`
}

// NPlusOneWhere places the repeated calls in the example request's code.
type NPlusOneWhere struct {
	// Function is the span the loop runs in (code.namespace.code.function, else its name),
	// Calls what it calls on each pass ("" when it runs the statement itself), Iterations how
	// many times. Repeats is how many of the request's Of runs of the statement the loop made.
	Function   string `json:"function,omitempty"`
	Calls      string `json:"calls,omitempty"`
	Iterations int    `json:"iterations,omitempty"`
	Repeats    int    `json:"repeats"`
	Of         int    `json:"of"`
	// InHandler: the loop is the request's own span (no function spans in between).
	InHandler bool `json:"inHandler,omitempty"`
	// Spread lists where the runs come from when no single loop makes threshold of them.
	Spread []NPlusOneSite `json:"spread,omitempty"`
	// SpanID is the loop's span in the example trace.
	SpanID string `json:"spanId,omitempty"`
}

// NPlusOneSite is one call site of a spread pattern.
type NPlusOneSite struct {
	Function string `json:"function"`
	Count    int    `json:"count"`
}

// NPlusOneExample is one affected request.
type NPlusOneExample struct {
	TraceID    string  `json:"traceId"`
	SpanID     string  `json:"spanId,omitempty"`
	Repeats    int     `json:"repeats"`
	TimeMs     float64 `json:"timeMs"`
	DurationMs float64 `json:"durationMs"`
	StartMs    int64   `json:"startMs"`
}

// NPlusOneResponse is the /database/nplusone payload.
type NPlusOneResponse struct {
	// Mode is "traceql" when Tempo answered, else "unavailable".
	Mode     string            `json:"mode"`
	Patterns []NPlusOnePattern `json:"patterns"`
	// Requests is how many requests the service served in the window (0 when unknown), all of
	// them checked; AffectedRequests how many of them repeated a statement.
	Requests         int `json:"requests"`
	AffectedRequests int `json:"affectedRequests"`
	// Unattributed counts repeat groups that could not be tied to one request (work outside a
	// request, such as a timer started in one, or several requests overlapping in one trace).
	Unattributed int `json:"unattributed"`
	// Truncated: a search hit its trace limit, so more requests may repeat statements.
	Truncated bool `json:"truncated"`
	// The scanned window (Unix ms) and its length.
	From          int64 `json:"from"`
	To            int64 `json:"to"`
	WindowSeconds int   `json:"windowSeconds"`
	// Threshold is the repeats per request that make a pattern.
	Threshold  int      `json:"threshold"`
	Note       string   `json:"note,omitempty"`
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r NPlusOneResponse) uncacheable() bool { return r.Mode != "traceql" || len(r.Incomplete) > 0 }

// handleDatabaseNPlusOne serves the service's N+1 patterns.
// GET /services/{namespace}/{service}/database/nplusone?from=&to=&tracesUid=
func (a *App) handleDatabaseNPlusOne(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	from, to := parseTimeRange(req)
	from, to = nplusoneWindow(from, to)

	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	// Confused-deputy hardening: only the configured traces datasource(s) may be proxied with
	// the SA token (mirrors handleDatabaseQueries).
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, emptyNPlusOne(from, to, "traces datasource not configured"))
		return
	}
	api := a.newTempoAPI(ctx, req.Header, tracesUID)
	if api == nil {
		writeJSON(w, emptyNPlusOne(from, to, "traces datasource not configured"))
		return
	}
	writeJSON(w, a.nplusoneAnswer(ctx, api, namespace, service, from, to))
}

// nplusoneWindow is the scanned window: the last hour of the selection at most, its end on a
// whole minute so a reloaded page reads the kept answer.
func nplusoneWindow(from, to time.Time) (time.Time, time.Time) {
	to = to.Truncate(time.Minute)
	from = clampWindow(from, to, nplusoneWindowCap)
	if !from.Before(to) {
		from = to.Add(-time.Minute)
	}
	return from, to
}

func emptyNPlusOne(from, to time.Time, note string) NPlusOneResponse {
	return NPlusOneResponse{
		Mode: "unavailable", Patterns: []NPlusOnePattern{}, Threshold: nplusoneRepeatThreshold,
		From: from.UnixMilli(), To: to.UnixMilli(), WindowSeconds: int(to.Sub(from).Seconds()), Note: note,
	}
}

// nplusoneAnswer returns the kept answer for the window, or scans. The scan runs on even if
// the page that asked goes away, so its answer is there for the next load.
func (a *App) nplusoneAnswer(ctx context.Context, api *tempoAPI, namespace, service string, from, to time.Time) NPlusOneResponse {
	key := tempoMemoKey(api, "nplusone", namespace, service, strconv.FormatInt(from.Unix(), 10), strconv.FormatInt(to.Unix(), 10))
	keep := nplusoneKeepLive
	if to.Before(time.Now().Add(-changeSettled)) {
		keep = nplusoneKeepSettled
	}
	resp, err := nplusoneAnswers.do(ctx, key, keep, func() (NPlusOneResponse, error) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nplusoneTimeout)
		defer cancel()
		r := a.scanNPlusOne(sctx, api, namespace, service, from, to)
		if r.uncacheable() {
			return r, errNotKept
		}
		return r, nil
	})
	if err != nil && resp.Mode == "" {
		return emptyNPlusOne(from, to, "trace search unavailable (Tempo may be busy); try again shortly")
	}
	return resp
}

// errNotKept marks a partial answer: served, but not kept.
var errNotKept = fmt.Errorf("partial answer")

// scanNPlusOne runs the searches and joins them into patterns.
func (a *App) scanNPlusOne(ctx context.Context, api *tempoAPI, namespace, service string, from, to time.Time) NPlusOneResponse {
	logger := log.DefaultLogger.With("handler", "database-nplusone", "service", sanitizeLogValue(service))
	resp := emptyNPlusOne(from, to, "")
	sqlSel, kvSel := a.dbQuerySelectors(namespace, service)
	sel := a.serviceSelectors(namespace, service)

	var (
		wg               sync.WaitGroup
		sqlRes, kvRes    nplusSearch
		sqlErr, kvErr    error
		counts           []tmSeries
		countErr         error
		sqlQuery, kvQuery = nplusoneRepeatQueries(sqlSel, kvSel)
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		sqlRes, sqlErr = nplusoneSearch(ctx, api, sqlQuery, from, to, nplusoneTraceLimit, nplusoneSpansSQL, false)
	}()
	go func() {
		defer wg.Done()
		kvRes, kvErr = nplusoneSearch(ctx, api, kvQuery, from, to, nplusoneTraceLimit, nplusoneSpansKV, true)
	}()
	go func() {
		defer wg.Done()
		counts, countErr = api.metricsInstant(ctx, "{"+sel.ep+"} | count_over_time() by (span:name, span:kind)", from, to)
	}()
	wg.Wait()
	if sqlErr != nil && kvErr != nil {
		logger.Warn("N+1 searches failed", "sql", sqlErr, "kv", kvErr)
		resp.Note = "Tempo did not answer the trace search (it may be busy); try again shortly."
		return resp
	}
	if sqlErr != nil {
		logger.Warn("N+1 SQL search failed", "error", sqlErr)
		resp.Incomplete = append(resp.Incomplete, "SQL statements")
	}
	if kvErr != nil {
		logger.Warn("N+1 key-value search failed", "error", kvErr)
		resp.Incomplete = append(resp.Incomplete, "key-value commands")
	}
	endpointCounts := map[string]int{}
	if countErr != nil {
		logger.Warn("N+1 request count failed", "error", countErr)
	}
	for _, s := range counts {
		n := int(math.Round(finite(s.Value)))
		endpointCounts[s.Labels["name"]+"\x00"+s.Labels["kind"]] += n
		resp.Requests += n
	}

	cands := mergeNPlusSearches(sqlRes, kvRes)
	resp.Truncated = sqlRes.truncated || kvRes.truncated
	entries, err := nplusoneEntries(ctx, api, sel.svc, cands, from, to)
	if err != nil {
		logger.Warn("N+1 entry span search failed", "error", err)
		resp.Incomplete = append(resp.Incomplete, "requests")
		return resp
	}
	occs, unattributed := attributeRepeats(cands, entries, service, nplusoneRepeatThreshold)
	resp.Unattributed = unattributed
	resp.Mode = "traceql"
	resp.Patterns = buildNPlusOnePatterns(occs, endpointCounts, nplusoneMaxPatterns)
	resp.AffectedRequests = countAffectedRequests(occs)
	a.locateLoops(ctx, api, namespace, service, resp.Patterns, occs, logger)
	return resp
}

// nplusoneRepeatQueries are the repeat searches: the statement (or command) groups of each
// trace that ran at least the threshold times, with their count and total time. select() must
// come last: placed before by() it leaves Tempo with no groups at all (Tempo 3.1).
func nplusoneRepeatQueries(sqlSel, kvSel string) (sql, kv string) {
	agg := fmt.Sprintf(` | count() > %d | sum(span:duration) > 0ms`, nplusoneRepeatThreshold-1)
	sql = sqlSel + ` | by(span.db.query.text)` + agg + ` | select(span.db.statement, span.db.system.name, span.db.system)`
	kv = kvSel + ` | by(span.db.operation.name)` + agg + ` | select(span.db.operation, span.db.system.name, span.db.system)`
	return sql, kv
}

// ---------------------------------------------------------------------------
// Repeat search
// ---------------------------------------------------------------------------

// nplusSpan is one database span of a repeat group.
type nplusSpan struct {
	id      string
	startMs float64
	durMs   float64
	system  string
	raw     string // the statement (SQL) or command (key-value) the span carries itself
}

// nplusGroup is one repeat group of a trace: the spans that share a statement or command.
type nplusGroup struct {
	kv    bool
	value string // the by() value: raw statement or command ("" when the spans lack it)
	count int
	sumMs float64
	spans []nplusSpan
}

// complete reports whether every span of the group was returned.
func (g nplusGroup) complete() bool { return len(g.spans) >= g.count }

// nplusCand is one trace with repeat groups.
type nplusCand struct {
	rawID       string // as Tempo returned it, for trace:id
	key         string // canonical, to join searches
	rootService string
	rootName    string
	startMs     float64
	durMs       float64
	groups      []nplusGroup
}

type nplusSearch struct {
	traces    []nplusCand
	truncated bool
}

type nplusSearchJSON struct {
	Traces []struct {
		TraceID           string             `json:"traceID"`
		RootServiceName   string             `json:"rootServiceName"`
		RootTraceName     string             `json:"rootTraceName"`
		StartTimeUnixNano string             `json:"startTimeUnixNano"`
		DurationMs        float64            `json:"durationMs"`
		SpanSet           *nplusSpanSetJSON  `json:"spanSet"`
		SpanSets          []nplusSpanSetJSON `json:"spanSets"`
	} `json:"traces"`
}

type nplusSpanSetJSON struct {
	Spans      []tempoSearchSpanJSON `json:"spans"`
	Matched    int                   `json:"matched"`
	Attributes []tempoKV             `json:"attributes"`
}

func nplusoneSearch(ctx context.Context, api *tempoAPI, query string, from, to time.Time, limit, spss int, kv bool) (nplusSearch, error) {
	body, err := api.get(ctx, "/api/search", url.Values{
		"q":     {query},
		"start": {strconv.FormatInt(from.Unix(), 10)},
		"end":   {strconv.FormatInt(to.Unix(), 10)},
		"limit": {strconv.Itoa(limit)},
		"spss":  {strconv.Itoa(spss)},
	})
	if err != nil {
		return nplusSearch{}, err
	}
	traces, err := parseNPlusOneSearch(body, kv)
	if err != nil {
		return nplusSearch{}, err
	}
	return nplusSearch{traces: traces, truncated: len(traces) >= limit}, nil
}

// parseNPlusOneSearch reads a repeat search: per trace its groups, each with the count and
// total time Tempo computed over every span of the group and the spans it returned.
func parseNPlusOneSearch(body []byte, kv bool) ([]nplusCand, error) {
	var raw nplusSearchJSON
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	out := make([]nplusCand, 0, len(raw.Traces))
	for _, t := range raw.Traces {
		c := nplusCand{
			rawID: t.TraceID, key: traceKey(t.TraceID),
			rootService: t.RootServiceName, rootName: t.RootTraceName,
			startMs: nanosToMs(t.StartTimeUnixNano), durMs: t.DurationMs,
		}
		sets := t.SpanSets
		if len(sets) == 0 && t.SpanSet != nil {
			sets = []nplusSpanSetJSON{*t.SpanSet}
		}
		for _, ss := range sets {
			g := nplusGroup{kv: kv}
			for _, a := range ss.Attributes {
				v := a.Value.String()
				switch {
				case strings.HasPrefix(a.Key, "by("):
					if v != "nil" {
						g.value = v
					}
				case a.Key == "count()":
					g.count, _ = strconv.Atoi(v)
				case strings.HasPrefix(a.Key, "sum("):
					if d, err := time.ParseDuration(v); err == nil {
						g.sumMs = float64(d) / float64(time.Millisecond)
					}
				}
			}
			if g.count == 0 {
				g.count = ss.Matched
			}
			seen := map[string]bool{}
			for _, s := range ss.Spans {
				if seen[s.SpanID] {
					continue
				}
				seen[s.SpanID] = true
				attrs := kvMap(s.Attributes)
				sp := nplusSpan{
					id:      s.SpanID,
					startMs: nanosToMs(s.StartTimeUnixNano),
					system:  firstNonEmpty(attrs["db.system.name"], attrs["db.system"]),
				}
				if d, err := strconv.ParseInt(s.DurationNanos, 10, 64); err == nil {
					sp.durMs = float64(d) / 1e6
				}
				if kv {
					sp.raw = firstNonEmpty(attrs["db.operation.name"], attrs["db.operation"])
				} else {
					sp.raw = firstNonEmpty(attrs["db.query.text"], attrs["db.statement"])
				}
				g.spans = append(g.spans, sp)
			}
			if g.count == 0 {
				g.count = len(g.spans)
			}
			if g.sumMs == 0 {
				for _, s := range g.spans {
					g.sumMs += s.durMs
				}
			}
			c.groups = append(c.groups, g)
		}
		if len(c.groups) > 0 {
			out = append(out, c)
		}
	}
	return out, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// traceKey is a trace ID without the leading zeros Tempo may or may not drop, for joins.
func traceKey(id string) string {
	return strings.TrimLeft(strings.ToLower(id), "0")
}

// fullTraceID pads a trace ID to 32 hex characters, as the trace drawer and logs carry it.
func fullTraceID(id string) string {
	id = strings.ToLower(id)
	if len(id) < 32 {
		return strings.Repeat("0", 32-len(id)) + id
	}
	return id
}

// mergeNPlusSearches joins both families' groups per trace.
func mergeNPlusSearches(results ...nplusSearch) []nplusCand {
	byKey := map[string]int{}
	var out []nplusCand
	for _, r := range results {
		for _, t := range r.traces {
			if i, ok := byKey[t.key]; ok {
				out[i].groups = append(out[i].groups, t.groups...)
				continue
			}
			byKey[t.key] = len(out)
			out = append(out, t)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Entry spans
// ---------------------------------------------------------------------------

// nplusEntry is one of the service's requests in a trace: a server or consumer span, or the
// root span of a scheduled job.
type nplusEntry struct {
	spanID  string
	name    string
	kind    string
	startMs float64
	endMs   float64
}

func (e nplusEntry) holds(startMs float64) bool {
	return startMs >= e.startMs-nplusoneSlackMs && startMs <= e.endMs+nplusoneSlackMs
}

// nplusoneEntries reads the service's server and consumer spans of the candidate traces, in
// chunks of trace IDs searched in parallel.
func nplusoneEntries(ctx context.Context, api *tempoAPI, svc string, cands []nplusCand, from, to time.Time) (map[string][]nplusEntry, error) {
	out := map[string][]nplusEntry{}
	if len(cands) == 0 {
		return out, nil
	}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
	)
	sem := make(chan struct{}, 4)
	for start := 0; start < len(cands); start += nplusoneEntryChunk {
		end := min(start+nplusoneEntryChunk, len(cands))
		ids := make([]string, 0, end-start)
		for _, c := range cands[start:end] {
			ids = append(ids, c.rawID)
		}
		wg.Add(1)
		go func(ids []string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			traces, err := api.search(ctx, nplusoneEntryQuery(svc, ids), from, to, len(ids), 50)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			for _, t := range traces {
				k := traceKey(t.TraceID)
				for _, s := range t.Spans {
					out[k] = append(out[k], nplusEntry{
						spanID:  s.SpanID,
						name:    s.Name,
						kind:    s.Attrs["kind"],
						startMs: s.StartMs,
						endMs:   s.StartMs + float64(s.Duration)/float64(time.Millisecond),
					})
				}
			}
		}(ids)
	}
	wg.Wait()
	return out, firstErr
}

// nplusoneEntryQuery finds the service's entry spans of the given traces.
func nplusoneEntryQuery(svc string, ids []string) string {
	conds := make([]string, 0, len(ids))
	for _, id := range ids {
		conds = append(conds, "trace:id = "+traceQLQuote(id))
	}
	return "{" + svc + " && (span:kind=server || span:kind=consumer) && (" + strings.Join(conds, " || ") + ")}" +
		" | select(span:name, span:kind)"
}

// ---------------------------------------------------------------------------
// Attribution
// ---------------------------------------------------------------------------

// nplusOcc is one request that repeated one statement at least the threshold times.
type nplusOcc struct {
	traceID   string // padded to 32
	entry     nplusEntry
	system    string
	statement string
	repeats   int
	timeMs    float64
	// coveredMs is the wall time the repeated calls cover; -1 when not every span is known.
	coveredMs float64
	spanIDs   map[string]bool
}

func (o nplusOcc) share() float64 {
	d := o.entry.endMs - o.entry.startMs
	if d <= 0 {
		return 0
	}
	t := o.coveredMs
	if t < 0 {
		t = o.timeMs
	}
	return math.Min(1, t/d)
}

// attributeRepeats ties each repeat group to the request it ran in and splits it by normalized
// statement. A group is left out (counted in unattributed) when its trace holds no entry span of
// the service, when its spans fall outside every entry span (work started by a request but run
// after it, such as a timer), or when it cannot be split exactly between several requests.
func attributeRepeats(cands []nplusCand, entries map[string][]nplusEntry, service string, threshold int) ([]nplusOcc, int) {
	type occKey struct {
		trace, entry, system, statement string
	}
	acc := map[occKey]*nplusOcc{}
	var order []occKey
	unattributed := 0
	add := func(c nplusCand, e nplusEntry, system, statement string, n int, ms float64, spans []nplusSpan) {
		if statement == "" {
			return
		}
		k := occKey{c.key, e.spanID + "\x00" + e.name, system, statement}
		o, ok := acc[k]
		if !ok {
			o = &nplusOcc{traceID: fullTraceID(c.rawID), entry: e, system: system, statement: statement, spanIDs: map[string]bool{}}
			acc[k] = o
			order = append(order, k)
		}
		o.repeats += n
		o.timeMs += ms
		for _, s := range spans {
			o.spanIDs[s.id] = true
		}
	}
	complete := map[occKey][]nplusSpan{}
	partial := map[occKey]bool{}

	for _, c := range cands {
		ents := traceEntries(c, entries[c.key], service)
		for _, g := range c.groups {
			if len(ents) == 0 {
				unattributed++
				continue
			}
			// Each span to its request: the innermost entry span holding its start.
			if g.complete() {
				placed := map[string][]nplusSpan{}
				for _, s := range g.spans {
					// A span no request holds (or two overlapping ones both hold) is left out.
					if e, ok := innermostEntry(ents, s.startMs); ok {
						placed[e.spanID+"\x00"+e.name] = append(placed[e.spanID+"\x00"+e.name], s)
					}
				}
				if len(placed) == 0 {
					unattributed++
					continue
				}
				for _, e := range ents {
					spans := placed[e.spanID+"\x00"+e.name]
					for stmtKey, part := range splitByStatement(g, spans) {
						var ms float64
						for _, s := range part {
							ms += s.durMs
						}
						add(c, e, stmtKey.system, stmtKey.statement, len(part), ms, part)
						k := occKey{c.key, e.spanID + "\x00" + e.name, stmtKey.system, stmtKey.statement}
						complete[k] = append(complete[k], part...)
					}
				}
				continue
			}
			// Not every span came back: the whole group belongs to one request only when there is
			// one, it holds every span returned, and it spans the whole trace.
			if len(ents) != 1 || g.value == "" {
				unattributed++
				continue
			}
			e := ents[0]
			inside := true
			system := ""
			for _, s := range g.spans {
				if !e.holds(s.startMs) {
					inside = false
				}
				if system == "" {
					system = s.system
				} else if s.system != "" && s.system != system {
					inside = false
				}
			}
			coversTrace := e.startMs <= c.startMs+nplusoneSlackMs && e.endMs >= c.startMs+c.durMs-nplusoneSlackMs
			if !inside || !coversTrace {
				unattributed++
				continue
			}
			stmt := groupStatement(g.kv, system, g.value)
			add(c, e, system, stmt, g.count, g.sumMs, g.spans)
			partial[occKey{c.key, e.spanID + "\x00" + e.name, system, stmt}] = true
		}
	}

	out := make([]nplusOcc, 0, len(order))
	for _, k := range order {
		o := acc[k]
		if o.repeats < threshold {
			continue
		}
		o.coveredMs = -1
		if !partial[k] {
			o.coveredMs = coveredMs(complete[k])
		}
		out = append(out, *o)
	}
	return out, unattributed
}

// traceEntries are the service's requests in a trace: its server and consumer spans, and the
// trace's root span when the trace is the service's own job (a root that is no request span).
func traceEntries(c nplusCand, ents []nplusEntry, service string) []nplusEntry {
	out := append([]nplusEntry(nil), ents...)
	if c.rootService == service && c.rootName != "" && c.durMs > 0 {
		isEntry := false
		for _, e := range ents {
			if e.name == c.rootName && math.Abs(e.startMs-c.startMs) <= nplusoneSlackMs {
				isEntry = true
			}
		}
		if !isEntry {
			out = append(out, nplusEntry{name: c.rootName, kind: "job", startMs: c.startMs, endMs: c.startMs + c.durMs})
		}
	}
	return out
}

// innermostEntry is the request holding startMs that started last: a request the service made
// to itself is nested in the outer one. Two requests that both hold it without one nesting the
// other (parallel requests in one trace) make it ambiguous: not placed. A job's root holds
// everything, so it is chosen only when no request holds the span.
func innermostEntry(ents []nplusEntry, startMs float64) (nplusEntry, bool) {
	var best nplusEntry
	found := false
	var job *nplusEntry
	for i, e := range ents {
		if !e.holds(startMs) {
			continue
		}
		if e.kind == "job" {
			job = &ents[i]
			continue
		}
		if !found || e.startMs > best.startMs {
			best, found = e, true
		}
	}
	if !found {
		if job != nil {
			return *job, true
		}
		return nplusEntry{}, false
	}
	for _, e := range ents {
		if e.kind == "job" || !e.holds(startMs) || (e.spanID == best.spanID && e.name == best.name) {
			continue
		}
		if e.startMs > best.startMs+nplusoneSlackMs || e.endMs < best.endMs-nplusoneSlackMs {
			return nplusEntry{}, false
		}
	}
	return best, true
}

type stmtKey struct{ system, statement string }

// splitByStatement groups spans by system and normalized statement. The group's by() value is
// the statement when the spans carry it in the attribute grouped by; older conventions leave it
// empty and each span carries its own.
func splitByStatement(g nplusGroup, spans []nplusSpan) map[stmtKey][]nplusSpan {
	out := map[stmtKey][]nplusSpan{}
	for _, s := range spans {
		raw := g.value
		if raw == "" {
			raw = s.raw
		}
		stmt := groupStatement(g.kv, s.system, raw)
		if stmt == "" {
			continue
		}
		k := stmtKey{s.system, stmt}
		out[k] = append(out[k], s)
	}
	return out
}

// groupStatement is the statement as the Database tab shows it: normalized SQL or document
// text, the upper-cased command for a key-value store (as in Top queries).
func groupStatement(kv bool, system, raw string) string {
	if kv {
		if f := strings.Fields(raw); len(f) > 0 {
			return strings.ToUpper(f[0])
		}
		return ""
	}
	return normalizeStatement(system, raw)
}

// coveredMs is the wall time the spans cover together.
func coveredMs(spans []nplusSpan) float64 {
	if len(spans) == 0 {
		return -1
	}
	iv := make([][2]float64, 0, len(spans))
	for _, s := range spans {
		iv = append(iv, [2]float64{s.startMs, s.startMs + s.durMs})
	}
	sort.Slice(iv, func(i, j int) bool { return iv[i][0] < iv[j][0] })
	total := 0.0
	cur := iv[0]
	for _, x := range iv[1:] {
		if x[0] <= cur[1] {
			cur[1] = math.Max(cur[1], x[1])
			continue
		}
		total += cur[1] - cur[0]
		cur = x
	}
	return total + cur[1] - cur[0]
}

func countAffectedRequests(occs []nplusOcc) int {
	seen := map[string]bool{}
	for _, o := range occs {
		seen[o.traceID+"\x00"+o.entry.spanID+"\x00"+o.entry.name] = true
	}
	return len(seen)
}

// ---------------------------------------------------------------------------
// Patterns
// ---------------------------------------------------------------------------

func patternKey(endpoint, kind, system, statement string) string {
	return endpoint + "\x00" + kind + "\x00" + system + "\x00" + statement
}

func (p NPlusOnePattern) key() string {
	return patternKey(p.Endpoint, p.EndpointKind, p.DBSystem, p.Statement)
}

func occPatternKey(o nplusOcc) string {
	return patternKey(o.entry.name, o.entry.kind, o.system, o.statement)
}

// buildNPlusOnePatterns groups the requests by (endpoint, system, statement), worst first by the
// time the repeated calls took. Pure, for tests.
func buildNPlusOnePatterns(occs []nplusOcc, endpointCounts map[string]int, limit int) []NPlusOnePattern {
	groups := map[string][]nplusOcc{}
	var keys []string
	for _, o := range occs {
		k := occPatternKey(o)
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], o)
	}
	out := make([]NPlusOnePattern, 0, len(keys))
	for _, k := range keys {
		g := groups[k]
		first := g[0]
		p := NPlusOnePattern{
			Endpoint: first.entry.name, EndpointKind: first.entry.kind,
			DBSystem: first.system, Statement: first.statement,
			Requests:    len(g),
			Remediation: remediationHint(first.system),
		}
		if first.entry.kind != "job" {
			p.EndpointRequests = endpointCounts[first.entry.name+"\x00"+first.entry.kind]
			if p.EndpointRequests < p.Requests {
				// The count is from metrics over a slightly different set of blocks; never show
				// fewer requests than were found affected.
				p.EndpointRequests = 0
			}
		}
		repeats := make([]float64, 0, len(g))
		times := make([]float64, 0, len(g))
		shares := make([]float64, 0, len(g))
		for _, o := range g {
			repeats = append(repeats, float64(o.repeats))
			times = append(times, o.timeMs)
			shares = append(shares, o.share())
			p.TotalTimeMs += o.timeMs
			p.MaxRepeats = max(p.MaxRepeats, o.repeats)
		}
		p.MedianRepeats = int(math.Round(median(repeats)))
		p.MedianTimeMs = roundTo(median(times), 2)
		p.MedianShare = roundTo(median(shares), 4)
		p.TotalTimeMs = roundTo(p.TotalTimeMs, 2)
		// Examples: the most repeats first, then the newest.
		sort.Slice(g, func(i, j int) bool {
			if g[i].repeats != g[j].repeats {
				return g[i].repeats > g[j].repeats
			}
			return g[i].entry.startMs > g[j].entry.startMs
		})
		for _, o := range g {
			if len(p.Examples) == nplusoneExamples {
				break
			}
			p.Examples = append(p.Examples, NPlusOneExample{
				TraceID: o.traceID, SpanID: o.entry.spanID, Repeats: o.repeats,
				TimeMs: roundTo(o.timeMs, 2), DurationMs: roundTo(o.entry.endMs-o.entry.startMs, 2),
				StartMs: int64(o.entry.startMs),
			})
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalTimeMs != out[j].TotalTimeMs {
			return out[i].TotalTimeMs > out[j].TotalTimeMs
		}
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].key() < out[j].key()
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// remediationHint returns the per-system fix for a repeated-query pattern (§5).
// Unknown systems fall through to the SQL advice (the common case).
func remediationHint(system string) string {
	switch classifyDBFamily(system) {
	case familyKeyValue:
		return "Batch the repeated lookups into one round-trip — use MGET (or a pipeline / MULTI) instead of a GET per key."
	case familyDocument:
		if isOpenSearchLike(system) {
			return "Collapse the repeated searches into a single bulk or multi-search (_msearch) request."
		}
		return "Fetch the documents in one query — use $in on the id field, or an aggregation, instead of a find() per document."
	default:
		// postgresql / oracle / db2 / h2 / other_sql.
		if isOracle(system) {
			return "Replace the per-row queries with a JOIN or a batch fetch (IN (…)); if it must stay, check the plan/index for the repeated statement."
		}
		return "Replace the per-row queries with a JOIN, a batch fetch, or a single IN (…) clause instead of one query per row."
	}
}

func isOpenSearchLike(system string) bool {
	switch system {
	case "opensearch", "elasticsearch":
		return true
	}
	return false
}

func isOracle(system string) bool {
	return system == "oracle"
}

// ---------------------------------------------------------------------------
// Where the loop is
// ---------------------------------------------------------------------------

// locateLoops reads one example trace of each of the worst patterns and places the repeated
// calls in its code. A trace that cannot be read leaves the pattern without a place.
func (a *App) locateLoops(ctx context.Context, api *tempoAPI, namespace, service string, patterns []NPlusOnePattern, occs []nplusOcc, logger log.Logger) {
	occByExample := map[string]nplusOcc{}
	for _, o := range occs {
		occByExample[occPatternKey(o)+"\x00"+o.traceID+"\x00"+o.entry.spanID] = o
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range patterns {
		if i == nplusoneWhereFetches {
			break
		}
		p := &patterns[i]
		if len(p.Examples) == 0 {
			continue
		}
		ex := p.Examples[0]
		o, ok := occByExample[p.key()+"\x00"+ex.TraceID+"\x00"+ex.SpanID]
		if !ok {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			spans, err := fetchTraceSpans(ctx, api, o.traceID, o.entry.startMs, o.entry.endMs)
			if err != nil {
				logger.Debug("N+1 example trace not read", "error", err)
				return
			}
			p.Where = whereInTrace(spans, o, namespace, service, nplusoneRepeatThreshold)
		}()
	}
	wg.Wait()
}

// traceSpan is one span of a whole trace, IDs in hex.
type traceSpan struct {
	id, parent, name, kind string
	service, namespace     string
	startMs, endMs         float64
	attrs                  map[string]string
}

// fetchTraceSpans reads a whole trace (Tempo's v2 trace API) around the request's time.
func fetchTraceSpans(ctx context.Context, api *tempoAPI, traceID string, startMs, endMs float64) ([]traceSpan, error) {
	q := url.Values{
		"start": {strconv.FormatInt(int64(startMs/1000)-60, 10)},
		"end":   {strconv.FormatInt(int64(endMs/1000)+60, 10)},
	}
	body, err := api.get(ctx, "/api/v2/traces/"+fullTraceID(traceID), q)
	if err != nil {
		return nil, err
	}
	var v2 struct {
		Trace struct {
			ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
		} `json:"trace"`
	}
	if err := json.Unmarshal(body, &v2); err != nil {
		return nil, err
	}
	return flattenTrace(v2.Trace.ResourceSpans), nil
}

func flattenTrace(batches []otlpResourceSpans) []traceSpan {
	var out []traceSpan
	for _, rs := range batches {
		var svc, ns string
		for _, a := range rs.Resource.Attributes {
			switch a.Key {
			case "service.name":
				svc = a.String()
			case "service.namespace":
				ns = a.String()
			}
		}
		all := []otlpSpan{}
		for _, ss := range rs.ScopeSpans {
			all = append(all, ss.Spans...)
		}
		for _, ss := range rs.InstrumentationLibrarySpans {
			all = append(all, ss.Spans...)
		}
		for _, sp := range all {
			attrs := make(map[string]string, len(sp.Attributes))
			for _, a := range sp.Attributes {
				attrs[a.Key] = a.String()
			}
			out = append(out, traceSpan{
				id: hexSpanID(sp.SpanID), parent: hexSpanID(sp.ParentSpanID),
				name: sp.Name, kind: fmt.Sprint(sp.Kind),
				service: svc, namespace: ns,
				startMs: float64(parseNanos(sp.StartTimeUnixNano)) / 1e6,
				endMs:   float64(parseNanos(sp.EndTimeUnixNano)) / 1e6,
				attrs:   attrs,
			})
		}
	}
	return out
}

// hexSpanID turns an OTLP JSON span ID (base64 in Tempo's v2 API) into hex. A value already in
// hex is kept.
func hexSpanID(id string) string {
	if id == "" {
		return ""
	}
	if len(id) == 16 {
		if _, err := hex.DecodeString(id); err == nil {
			return strings.ToLower(id)
		}
	}
	if b, err := base64.StdEncoding.DecodeString(id); err == nil {
		return hex.EncodeToString(b)
	}
	return strings.ToLower(id)
}

// codeLocation names a span by the code it runs: code.function.name (already qualified), else
// code.namespace + code.function, else the span name.
func codeLocation(s traceSpan) string {
	fn := s.attrs["code.function.name"]
	if fn != "" && (strings.Contains(fn, ".") || strings.Contains(fn, "::") || s.attrs["code.namespace"] == "") {
		return fn
	}
	if f := firstNonEmpty(s.attrs["code.function"], fn); f != "" {
		if ns := s.attrs["code.namespace"]; ns != "" {
			return ns + "." + f
		}
		return f
	}
	return s.name
}

// whereInTrace finds the request's repeated calls in the whole trace and places them.
func whereInTrace(spans []traceSpan, o nplusOcc, namespace, service string, threshold int) *NPlusOneWhere {
	byID := make(map[string]*traceSpan, len(spans))
	for i := range spans {
		byID[spans[i].id] = &spans[i]
	}
	entryID := o.entry.spanID
	if entryID == "" {
		// A job: the service's root span of that name.
		for i := range spans {
			s := &spans[i]
			if s.service == service && s.name == o.entry.name && byID[s.parent] == nil {
				entryID = s.id
				break
			}
		}
	}
	entry := byID[entryID]
	if entry == nil {
		return nil
	}
	var repeats []string
	for i := range spans {
		s := &spans[i]
		if s.service != service || (namespace != "" && s.namespace != "" && s.namespace != namespace) {
			continue
		}
		system := firstNonEmpty(s.attrs["db.system.name"], s.attrs["db.system"])
		if system != o.system {
			continue
		}
		kv := classifyDBFamily(system) == familyKeyValue
		var raw string
		if kv {
			raw = firstNonEmpty(s.attrs["db.operation.name"], s.attrs["db.operation"])
		} else {
			raw = firstNonEmpty(s.attrs["db.query.text"], s.attrs["db.statement"])
		}
		if groupStatement(kv, system, raw) != o.statement {
			continue
		}
		if isDescendant(byID, s.id, entryID) {
			repeats = append(repeats, s.id)
		}
	}
	nodes := make(map[string]loopNode, len(byID))
	for id, s := range byID {
		nodes[id] = loopNode{parent: s.parent, fn: codeLocation(*s)}
	}
	w := findLoop(nodes, entryID, repeats, threshold)
	if w == nil {
		return nil
	}
	w.Of = len(repeats)
	return w
}

func isDescendant(byID map[string]*traceSpan, id, ancestor string) bool {
	for steps := 0; steps < 512; steps++ {
		s := byID[id]
		if s == nil {
			return false
		}
		if s.parent == ancestor {
			return true
		}
		id = s.parent
	}
	return false
}

// loopNode is a span in the call tree: its parent and the code it runs.
type loopNode struct {
	parent string
	fn     string
}

// findLoop places repeated calls (span IDs, all below entry) in the call tree. A loop is the
// nearest common parent of the calls whose children on the way to them are all the same
// function: it called that function once per pass. When the calls come from several functions,
// each with at least threshold calls is tried on its own; the loop with the most calls wins.
// With none, the calls are spread: the result lists where they come from. Pure, for tests.
func findLoop(nodes map[string]loopNode, entry string, calls []string, threshold int) *NPlusOneWhere {
	paths := make([][]string, 0, len(calls))
	for _, c := range calls {
		if p := pathFrom(nodes, entry, c); p != nil {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	if best := loopIn(nodes, paths, threshold); best != nil {
		best.InHandler = best.SpanID == entry
		if best.InHandler {
			best.Function = ""
		}
		return best
	}
	// Spread: the functions below the calls' common parent, most calls first.
	lca := commonDepth(paths)
	counts := map[string]int{}
	for _, p := range paths {
		if lca+1 < len(p) {
			counts[nodes[p[lca+1]].fn]++
		}
	}
	w := &NPlusOneWhere{Repeats: 0}
	for fn, n := range counts {
		w.Spread = append(w.Spread, NPlusOneSite{Function: fn, Count: n})
	}
	sort.Slice(w.Spread, func(i, j int) bool {
		if w.Spread[i].Count != w.Spread[j].Count {
			return w.Spread[i].Count > w.Spread[j].Count
		}
		return w.Spread[i].Function < w.Spread[j].Function
	})
	if len(w.Spread) > 4 {
		w.Spread = w.Spread[:4]
	}
	return w
}

// pathFrom is the chain of span IDs from entry down to id (both included), nil when id is not
// below entry.
func pathFrom(nodes map[string]loopNode, entry, id string) []string {
	var rev []string
	cur := id
	for steps := 0; steps < 512; steps++ {
		rev = append(rev, cur)
		if cur == entry {
			out := make([]string, len(rev))
			for i := range rev {
				out[i] = rev[len(rev)-1-i]
			}
			return out
		}
		n, ok := nodes[cur]
		if !ok {
			return nil
		}
		cur = n.parent
	}
	return nil
}

// commonDepth is the index of the deepest span all paths share.
func commonDepth(paths [][]string) int {
	d := 0
	for {
		if d+1 >= len(paths[0]) {
			return d
		}
		next := paths[0][d+1]
		for _, p := range paths[1:] {
			if d+1 >= len(p) || p[d+1] != next {
				return d
			}
		}
		d++
	}
}

func loopIn(nodes map[string]loopNode, paths [][]string, threshold int) *NPlusOneWhere {
	if len(paths) < threshold {
		return nil
	}
	d := commonDepth(paths)
	// The children of the common parent on the way to each call, by function.
	byFn := map[string][][]string{}
	var fns []string
	for _, p := range paths {
		if d+1 >= len(p) {
			// A call that is the common parent itself (nested calls): no loop to name.
			continue
		}
		fn := nodes[p[d+1]].fn
		if _, ok := byFn[fn]; !ok {
			fns = append(fns, fn)
		}
		byFn[fn] = append(byFn[fn], p)
	}
	if len(fns) == 1 && len(byFn[fns[0]]) == len(paths) {
		sub := byFn[fns[0]]
		children := map[string]bool{}
		direct := true
		for _, p := range sub {
			children[p[d+1]] = true
			if d+2 < len(p) {
				direct = false
			}
		}
		w := &NPlusOneWhere{
			Function:   nodes[paths[0][d]].fn,
			Iterations: len(children),
			Repeats:    len(paths),
			SpanID:     paths[0][d],
		}
		if !direct {
			w.Calls = fns[0]
		}
		return w
	}
	var best *NPlusOneWhere
	sort.Strings(fns)
	for _, fn := range fns {
		if w := loopIn(nodes, byFn[fn], threshold); w != nil && (best == nil || w.Repeats > best.Repeats) {
			best = w
		}
	}
	return best
}
