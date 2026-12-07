package plugin

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// Top queries — the Database tab's statement list and the Backend tab's "slowest queries"
// (issue #119 §4.2).
//
// Computed with TraceQL metrics over EVERY database client span of the service in the window,
// not from a sample of traces: calls, errors and total time are exact, p95 is Tempo's
// quantile. Statements are grouped by their normalized text (dbnormalize.go), so raw literals
// never leave the backend.
//
// Two families, three instant queries each:
//   - SQL and document stores, grouped by the query text (db.query.text, or db.statement in
//     the older conventions). ORMs send parameterized text, so the raw groups stay few; the
//     few that differ only by a literal merge in Go after normalization.
//   - Key-value stores (Redis and friends), grouped by the command (db.operation.name or
//     db.operation): their query text carries the raw key, one series per key.
//
// TraceQL metrics accept at most five group-by attributes, which is why each family groups by
// both attribute generations and nothing else.

const (
	// topQueriesMaxRows caps the normalized statements returned.
	topQueriesMaxRows = 50
	// dbKeyValueSystems are the db.system values grouped by command instead of query text.
	dbKeyValueSystems = `redis|valkey|keydb|memcached|dragonfly`
)

// TopQuery is one normalized statement with its numbers over every span in the window.
// Statement is always the normalized form (never raw).
type TopQuery struct {
	Statement string `json:"statement"`
	DBSystem  string `json:"dbSystem"`
	// Count is the number of calls; Errors how many of them failed.
	Count       int     `json:"count"`
	Errors      int     `json:"errors"`
	TotalTimeMs float64 `json:"totalTimeMs"`
	AvgTimeMs   float64 `json:"avgTimeMs"`
	P95Ms       float64 `json:"p95Ms"`
	// TimeShare is the fraction (0..1) of the service's database time spent in this statement.
	TimeShare float64 `json:"timeShare"`
	// TraceQL finds spans that ran this statement (literals match any value). Empty when the
	// statement is not known.
	TraceQL string `json:"traceQL,omitempty"`
}

// TopQueriesResponse is the /database/queries payload, sorted by total time.
type TopQueriesResponse struct {
	// Mode is "traceql" when Tempo answered, else "unavailable".
	Mode    string     `json:"mode"`
	Queries []TopQuery `json:"queries"`
	// Spans is the number of database spans counted, TotalTimeMs the time they took together.
	Spans       int     `json:"spans"`
	TotalTimeMs float64 `json:"totalTimeMs"`
	// Statements is the number of distinct normalized statements (Queries keeps the top ones).
	Statements    int    `json:"statements"`
	WindowSeconds int    `json:"windowSeconds"`
	Note          string `json:"note,omitempty"`
	// Incomplete names the numbers Tempo did not answer for: they read 0 but are unknown.
	Incomplete []string `json:"incomplete,omitempty"`
}

// uncacheable keeps a partial answer out of the response cache.
func (r TopQueriesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// handleDatabaseQueries returns the service's database statements by total time.
// GET /services/{namespace}/{service}/database/queries?from=&to=&tracesUid=
func (a *App) handleDatabaseQueries(w http.ResponseWriter, req *http.Request) {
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
	// Confused-deputy hardening: only the configured traces datasource(s) may be
	// proxied with the SA token (mirrors handleTraceBreakdown).
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, TopQueriesResponse{Mode: "unavailable", Queries: []TopQuery{}, Note: "traces datasource not configured"})
		return
	}

	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("dbqueries", orgID, roundedUnix(from), roundedUnix(to), namespace, service, tracesUID)
	headers := req.Header
	a.writeCached(w, ck, "querying top database queries failed", func() (any, error) {
		api := a.newTempoAPI(ctx, headers, tracesUID)
		if api == nil {
			return TopQueriesResponse{Mode: "unavailable", Queries: []TopQuery{}, Note: "traces datasource not configured"}, nil
		}
		return a.queryTopDatabaseQueries(ctx, api, namespace, service, from, to), nil
	})
}

// clampWindow returns a from no earlier than to-cap, so a wide selected range
// only ever hits Tempo for the most-recent cap-sized slice.
//
//nolint:unparam // cap is a per-feature tunable window bound (the N+1 scan currently passes 1h).
func clampWindow(from, to time.Time, cap time.Duration) time.Time {
	if earliest := to.Add(-cap); from.Before(earliest) {
		return earliest
	}
	return from
}

// dbQuerySelectors are the TraceQL selectors of the service's database client spans: SQL and
// document stores, and key-value stores.
func (a *App) dbQuerySelectors(namespace, service string) (sql, kv string) {
	base := a.serviceSelectors(namespace, service).svc + ` && span:kind=client`
	anyDB := `(span.db.system.name != nil || span.db.system != nil)`
	isKV := fmt.Sprintf(`(span.db.system.name =~ "%s" || span.db.system =~ "%s")`, dbKeyValueSystems, dbKeyValueSystems)
	return "{" + base + " && " + anyDB + " && !" + isKV + "}", "{" + base + " && " + isKV + "}"
}

const (
	dbSQLBy = `span.db.system.name, span.db.system, span.db.query.text, span.db.statement`
	dbKVBy  = `span.db.system.name, span.db.system, span.db.operation.name, span.db.operation`
)

func buildTopQueryQueries(sql, kv string) []endpointQuery {
	return []endpointQuery{
		{key: "sqlCount", query: sql + ` | count_over_time() by (` + dbSQLBy + `, status)`, instant: true},
		{key: "sqlTime", query: sql + ` | sum_over_time(span:duration) by (` + dbSQLBy + `)`, instant: true},
		{key: "sqlP95", query: sql + ` | quantile_over_time(span:duration, .95) by (` + dbSQLBy + `)`, instant: true},
		{key: "kvCount", query: kv + ` | count_over_time() by (` + dbKVBy + `, status)`, instant: true},
		{key: "kvTime", query: kv + ` | sum_over_time(span:duration) by (` + dbKVBy + `)`, instant: true},
		{key: "kvP95", query: kv + ` | quantile_over_time(span:duration, .95) by (` + dbKVBy + `)`, instant: true},
	}
}

// topQuerySections names what each failed query leaves unknown.
var topQuerySections = map[string]string{
	"sqlCount": "query calls and errors", "sqlTime": "query time", "sqlP95": "query p95",
	"kvCount": "cache calls and errors", "kvTime": "cache time", "kvP95": "cache p95",
}

// queryTopDatabaseQueries runs the six TraceQL metrics queries and joins them into statements.
func (a *App) queryTopDatabaseQueries(ctx context.Context, api *tempoAPI, namespace, service string, from, to time.Time) TopQueriesResponse {
	logger := log.DefaultLogger.With("handler", "database-queries", "service", service)
	sql, kv := a.dbQuerySelectors(namespace, service)
	qs := buildTopQueryQueries(sql, kv)
	// Three at a time: six heavy queries at once starve Tempo's queriers on a busy service,
	// and a query that runs past the datasource proxy's timeout is lost.
	res := endpointResults{series: map[string][]tmSeries{}}
	for _, batch := range [][]endpointQuery{qs[:3], qs[3:]} {
		r := runEndpointQueries(ctx, api, batch, from, to, metricsStep(from, to), logger)
		for k, v := range r.series {
			res.series[k] = v
		}
		res.failed = append(res.failed, r.failed...)
	}
	windowSec := int(to.Sub(from).Seconds())
	if len(res.failed) == len(qs) {
		return TopQueriesResponse{
			Mode: "unavailable", Queries: []TopQuery{}, WindowSeconds: windowSec,
			Note: "Tempo did not answer the TraceQL metrics queries. Try a shorter time range.",
		}
	}
	resp := assembleTopQueries(res.series, a.serviceSelectors(namespace, service).svc, topQueriesMaxRows)
	resp.WindowSeconds = windowSec
	for _, q := range qs {
		for _, f := range res.failed {
			if f == q.key {
				resp.Incomplete = append(resp.Incomplete, topQuerySections[f])
			}
		}
	}
	if len(resp.Incomplete) > 0 {
		resp.Note = "Tempo did not answer for: " + strings.Join(resp.Incomplete, ", ")
	}
	return resp
}

// dbRawGroup is one series' identity: the system and the raw text or command as recorded.
type dbRawGroup struct {
	system, systemAttr string
	raw, rawAttr       string
}

func dbSeriesGroup(l map[string]string, kv bool) dbRawGroup {
	g := dbRawGroup{system: l["span.db.system.name"], systemAttr: "span.db.system.name"}
	if g.system == "" {
		g.system, g.systemAttr = l["span.db.system"], "span.db.system"
	}
	first, second := "span.db.query.text", "span.db.statement"
	if kv {
		first, second = "span.db.operation.name", "span.db.operation"
	}
	g.raw, g.rawAttr = l[first], first
	if g.raw == "" {
		g.raw, g.rawAttr = l[second], second
	}
	if g.raw == "" {
		g.rawAttr = ""
	}
	return g
}

func (g dbRawGroup) key() string { return g.system + "\x00" + g.raw }

// statement is the group's normalized statement: the normalized text for SQL and document
// stores, the upper-cased command for key-value stores.
func (g dbRawGroup) statement(kv bool) string {
	if kv {
		return strings.ToUpper(strings.TrimSpace(g.raw))
	}
	return normalizeStatement(g.system, g.raw)
}

type topQueryAcc struct {
	q TopQuery
	// p95 of the merged raw groups, weighted by their calls (a quantile cannot be merged
	// exactly; ORMs parameterize, so merges are rare).
	p95Sum, p95Weight float64
	count, errors     float64
	timeSec           float64
	// The raw group with the most calls names the attributes of the trace link.
	linkGroup dbRawGroup
	linkCalls float64
	kv        bool
}

// assembleTopQueries joins the six query results into statements, busiest by total time
// first. svc is the TraceQL selector of the service (for the trace links). Pure, for tests.
func assembleTopQueries(r map[string][]tmSeries, svc string, limit int) TopQueriesResponse {
	accs := map[string]*topQueryAcc{}
	rawCalls := map[string]float64{}
	get := func(g dbRawGroup, kv bool) *topQueryAcc {
		stmt := g.statement(kv)
		k := fmt.Sprintf("%t\x00%s\x00%s", kv, g.system, stmt)
		acc, ok := accs[k]
		if !ok {
			acc = &topQueryAcc{q: TopQuery{Statement: stmt, DBSystem: g.system}, kv: kv}
			accs[k] = acc
		}
		return acc
	}
	for _, fam := range []struct {
		prefix string
		kv     bool
	}{{"sql", false}, {"kv", true}} {
		for _, s := range r[fam.prefix+"Count"] {
			g := dbSeriesGroup(s.Labels, fam.kv)
			v := finite(s.Value)
			acc := get(g, fam.kv)
			acc.count += v
			if s.Labels["status"] == "error" {
				acc.errors += v
			}
			rawCalls[g.key()] += v
		}
		for _, s := range r[fam.prefix+"Time"] {
			g := dbSeriesGroup(s.Labels, fam.kv)
			get(g, fam.kv).timeSec += finite(s.Value)
		}
		for _, s := range r[fam.prefix+"P95"] {
			g := dbSeriesGroup(s.Labels, fam.kv)
			acc := get(g, fam.kv)
			w := rawCalls[g.key()]
			if w <= 0 {
				w = 1
			}
			acc.p95Sum += finite(s.Value) * w
			acc.p95Weight += w
		}
		// The trace link uses the attributes of the busiest raw group.
		for _, s := range r[fam.prefix+"Count"] {
			g := dbSeriesGroup(s.Labels, fam.kv)
			acc := get(g, fam.kv)
			if c := rawCalls[g.key()]; c > acc.linkCalls {
				acc.linkCalls, acc.linkGroup = c, g
			}
		}
	}

	resp := TopQueriesResponse{Mode: "traceql", Queries: []TopQuery{}}
	var totalSec float64
	for _, acc := range accs {
		totalSec += acc.timeSec
		resp.Spans += int(math.Round(acc.count))
	}
	out := make([]TopQuery, 0, len(accs))
	for _, acc := range accs {
		if acc.count <= 0 && acc.timeSec <= 0 {
			continue
		}
		q := acc.q
		q.Count = int(math.Round(acc.count))
		q.Errors = int(math.Round(acc.errors))
		q.TotalTimeMs = roundTo(acc.timeSec*1000, 2)
		if acc.count > 0 {
			q.AvgTimeMs = roundTo(acc.timeSec*1000/acc.count, 2)
		}
		if acc.p95Weight > 0 {
			q.P95Ms = roundTo(acc.p95Sum/acc.p95Weight*1000, 2)
		}
		if totalSec > 0 {
			q.TimeShare = roundTo(acc.timeSec/totalSec, 4)
		}
		q.TraceQL = topQueryTraceQL(svc, acc.linkGroup, q.Statement, acc.kv)
		out = append(out, q)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalTimeMs != out[j].TotalTimeMs {
			return out[i].TotalTimeMs > out[j].TotalTimeMs
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Statement < out[j].Statement
	})
	resp.Statements = len(out)
	resp.TotalTimeMs = roundTo(totalSec*1000, 2)
	if len(out) > limit {
		out = out[:limit]
	}
	resp.Queries = out
	return resp
}

// topQueryTraceQL is a TraceQL search for the spans that ran a statement: the command for a
// key-value store, a pattern of the normalized text for the others (each literal matches any
// value, so it finds every raw variant without carrying one). Empty when the text is unknown.
func topQueryTraceQL(svc string, g dbRawGroup, statement string, kv bool) string {
	if g.rawAttr == "" || statement == "" {
		return ""
	}
	sel := "{" + svc + " && span:kind=client"
	if g.system != "" {
		sel += " && " + g.systemAttr + "=" + traceQLQuote(g.system)
	}
	if kv {
		return sel + " && " + g.rawAttr + "=" + traceQLQuote(g.raw) + "}"
	}
	return sel + " && " + g.rawAttr + "=~" + traceQLQuote(statementPattern(statement)) + "}"
}

var reStatementGap = regexp.MustCompile(` +`)

// statementPattern turns a normalized statement into an RE2 pattern for its raw text: each
// `?` (a literal or bind) matches any value, each space any whitespace, and a statement cut at
// the length cap matches any rest. TraceQL regexes are anchored.
func statementPattern(statement string) string {
	truncated := strings.HasSuffix(statement, "…")
	statement = strings.TrimSuffix(statement, "…")
	var b strings.Builder
	b.WriteString(`(?s)\s*`)
	for i, word := range reStatementGap.Split(strings.TrimSpace(statement), -1) {
		if i > 0 {
			b.WriteString(`\s+`)
		}
		parts := strings.Split(word, "?")
		for j, p := range parts {
			if j > 0 {
				b.WriteString(`.+?`)
			}
			b.WriteString(regexp.QuoteMeta(p))
		}
	}
	if truncated {
		b.WriteString(`.*`)
	} else {
		// A trailing comment (e.g. sqlcommenter's trace context) or semicolon.
		b.WriteString(`\s*;?\s*(?:/\*.*)?`)
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Tempo native search response (spanset attributes via select()), read by the
// N+1 scan (dbnplusone.go).
// ---------------------------------------------------------------------------

// dbSpan is one DB client span extracted from a trace search.
type dbSpan struct {
	system     string
	statement  string // raw; normalized during aggregation
	table      string
	durationMs float64
	traceID    string
}

// tempoSearchResponse is the subset of Tempo's /api/search JSON we consume.
// RootServiceName/RootTraceName identify the request the trace belongs to; the
// N+1 scan (dbnplusone.go) uses them to name the offending endpoint.
type tempoSearchResponse struct {
	Traces []struct {
		TraceID         string         `json:"traceID"`
		RootServiceName string         `json:"rootServiceName"`
		RootTraceName   string         `json:"rootTraceName"`
		SpanSet         *tempoSpanSet  `json:"spanSet"`
		SpanSets        []tempoSpanSet `json:"spanSets"`
	} `json:"traces"`
}

type tempoSpanSet struct {
	Spans []tempoSearchSpan `json:"spans"`
}

type tempoSearchSpan struct {
	SpanID        string `json:"spanID"`
	DurationNanos string `json:"durationNanos"`
	Attributes    []struct {
		Key   string `json:"key"`
		Value struct {
			StringValue string `json:"stringValue"`
		} `json:"value"`
	} `json:"attributes"`
}
