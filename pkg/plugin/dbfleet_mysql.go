package plugin

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// A MySQL server's statements and tables, from performance_schema through mysqld_exporter.
//
//   - Top statements: every digest the server ran in the window, from every client, with the
//     numbers a service's Top queries shows for its own (dbdigests.go): time, calls, rows
//     examined per row returned, scans without an index, temporary tables on disk, lock time,
//     errors. The exporter exports the busiest digests only (250 by default) and cuts their text.
//   - Which services run a statement: the tied hosts' statements from traces over the tie hour
//     (dbfleet_ties.go), matched to the digests the way Top queries matches a service's own. A
//     digest is given services only when exactly one digest fits the statement text and no other
//     statement fits that digest; otherwise none.
//   - Hottest tables (table I/O wait time) and indexes not used in the window: an index whose
//     I/O counters did not move over a window of a day or more, that existed from its start to
//     its end (performance_schema counts every fetch, update and delete through an index;
//     inserts are counted against the table). The primary key is never listed.

const (
	// dbStatementRows caps the statements returned.
	dbStatementRows = 200
	// dbTableRows caps the hottest tables returned; dbUnusedRows the unused indexes.
	dbTableRows  = 25
	dbUnusedRows = 200
	// dbUnusedMinWindow: shorter windows say too little about an index to call it unused.
	dbUnusedMinWindow = 24 * time.Hour
)

// DBStatementRow is one digest a MySQL server ran in the window.
type DBStatementRow struct {
	MySQLStatementStats
	// TotalTimeMs is the digest's time in the window, TimeShare its part (0..1) of the time of
	// every digest the exporter reports.
	TotalTimeMs float64 `json:"totalTimeMs"`
	TimeShare   float64 `json:"timeShare"`
	// RowsExaminedPerReturned is rows examined per row sent (or changed, for a write).
	RowsExaminedPerReturned float64 `json:"rowsExaminedPerReturned"`
	// Truncated: the exporter cut the digest text.
	Truncated bool `json:"truncated,omitempty"`
	// Postgres (dbfleet_pgstatements.go): rows returned or changed per call; the part of the
	// block reads served by shared buffers and blocks read outside them per call (CloudNativePG);
	// block I/O time per call (postgres_exporter, 0 unless Postgres tracks I/O timing).
	RowsPerCall *float64 `json:"rowsPerCall,omitempty"`
	// Roles are the Postgres roles that ran the statement.
	Roles             []string `json:"roles,omitempty"`
	CacheHitShare     *float64 `json:"cacheHitShare,omitempty"`
	BlocksReadPerCall *float64 `json:"blocksReadPerCall,omitempty"`
	IOTimeMsPerCall   *float64 `json:"ioTimeMsPerCall,omitempty"`
}

// DBStatementsResponse is the /databases/{id}/statements payload.
type DBStatementsResponse struct {
	// Kind is the server's database: mysql (digests) or postgres (queryids).
	Kind       string           `json:"kind"`
	Statements []DBStatementRow `json:"statements"`
	// Digests is how many digests the server ran in the window (Statements keeps the top ones).
	Digests         int     `json:"digests"`
	TotalTimeMs     float64 `json:"totalTimeMs"`
	DigestTextLimit int     `json:"digestTextLimit,omitempty"`
	WindowSeconds   int     `json:"windowSeconds"`
	Note            string  `json:"note,omitempty"`
	// Incomplete names what did not answer: "statements".
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r DBStatementsResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// DBStatementService is a service that runs a statement, from traces over the tie hour.
type DBStatementService struct {
	Service   string  `json:"service"`
	Namespace string  `json:"namespace,omitempty"`
	Calls     float64 `json:"calls"`
	// TraceQL finds the service's spans that ran the statement.
	TraceQL string `json:"traceQL,omitempty"`
}

// DBStatementServices are the services running one digest.
type DBStatementServices struct {
	Schema   string               `json:"schema"`
	Digest   string               `json:"digest"`
	Services []DBStatementService `json:"services"`
}

// DBStatementServicesResponse is the /databases/{id}/statements/services payload.
type DBStatementServicesResponse struct {
	Statements []DBStatementServices `json:"statements"`
	// Statement texts from traces: matched to one digest, matching several, or none.
	Matched   int   `json:"matched"`
	Ambiguous int   `json:"ambiguous"`
	Unmatched int   `json:"unmatched"`
	TieFrom   int64 `json:"tieFrom,omitempty"`
	TieTo     int64 `json:"tieTo,omitempty"`
	// Hosts are the addresses the services reach the server by.
	Hosts      []string `json:"hosts"`
	Note       string   `json:"note,omitempty"`
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r DBStatementServicesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// DBStatementDetailResponse is the /databases/{id}/statement payload: one digest over time.
type DBStatementDetailResponse struct {
	Found     bool            `json:"found"`
	Statement *DBStatementRow `json:"statement,omitempty"`
	Timeline  DBTimeline      `json:"timeline"`
	Note      string          `json:"note,omitempty"`
	// Incomplete names what did not answer: "statement", "series", "share" (the server total).
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r DBStatementDetailResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// DBTableRow is one table's I/O on a MySQL server over the window.
type DBTableRow struct {
	Schema      string  `json:"schema"`
	Table       string  `json:"table"`
	WaitSeconds float64 `json:"waitSeconds"`
	// Share is the table's part (0..1) of the I/O wait time of every table.
	Share  float64 `json:"share"`
	Fetch  float64 `json:"fetch"`
	Insert float64 `json:"insert"`
	Update float64 `json:"update"`
	Delete float64 `json:"delete"`
}

// DBUnusedIndex is an index the server did not use in the window.
type DBUnusedIndex struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
	Index  string `json:"index"`
	// TableIdle: the table saw no I/O at all in the window either.
	TableIdle bool `json:"tableIdle"`
}

// DBTablesResponse is the /databases/{id}/tables payload.
type DBTablesResponse struct {
	Tables []DBTableRow `json:"tables"`
	// UnusedIndexes is nil when the window is too short or the data cannot tell (UnusedNote).
	UnusedIndexes []DBUnusedIndex `json:"unusedIndexes"`
	UnusedTotal   int             `json:"unusedTotal"`
	UnusedNote    string          `json:"unusedNote,omitempty"`
	WindowSeconds int             `json:"windowSeconds"`
	Incomplete    []string        `json:"incomplete,omitempty"`
}

func (r DBTablesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// mysqlServerOf finds a MySQL server of the window by id.
func mysqlServerOf(ctx context.Context, prom promQuerier, id string, from, to time.Time) (*dbServer, error) {
	s, err := statementServerOf(ctx, prom, id, from, to)
	if s == nil || s.kind != "mysql" {
		return nil, err
	}
	return s, nil
}

// statementServerOf finds a server of the window whose statements are read (MySQL or
// Postgres) by id; nil when there is none, or its numbers cannot be told from another's.
func statementServerOf(ctx context.Context, prom promQuerier, id string, from, to time.Time) (*dbServer, error) {
	f, err := dbDiscover(ctx, prom, from, to)
	if err != nil {
		return nil, err
	}
	s := f.server(id)
	if s == nil || s.ambiguous || (s.kind != "mysql" && !isPostgres(s.kind)) {
		return nil, nil
	}
	return s, nil
}

// noStatementServer says why a server id has no statements.
const noStatementServer = "No MySQL or Postgres server with this id reported in the window."

// statementsQuery reads every digest's counters on a server (digestDetailMetrics) over w (the
// window or one step of it), each tagged with a "stat" label as digestDetailQuery does, and
// its text.
func statementsQuery(sel, w string, anchored bool) string {
	m := sel + `, digest!=""`
	legs := append(digestLegs(m, w, anchored), tagSeries(fmt.Sprintf(`sum by (schema, digest, digest_text) (%s) > 0`,
		windowFn("increase", "mysql_perf_schema_events_statements_total", "{"+m+"}", w, anchored)), "stat", "text"))
	return strings.Join(legs, " or ")
}

// sumAll reduces every series of a window query by its sum (counts).
func sumAll(map[string]string) string { return "sum" }

// buildStatements turns a server's digest counters into rows, by time. Pure.
func buildStatements(res []queries.PromResult, limit int) DBStatementsResponse {
	texts := map[string]string{}
	for _, r := range res {
		if r.Metric["stat"] == "text" {
			texts[r.Metric["schema"]+"\x00"+r.Metric["digest"]] = r.Metric["digest_text"]
		}
	}
	stats := parseDigestDetails(res)
	digests := make([]mysqlDigest, 0, len(stats))
	for k, st := range stats {
		schema, digest, _ := strings.Cut(k, "\x00")
		digests = append(digests, mysqlDigest{schema: schema, digest: digest, text: texts[k], calls: st.calls})
	}
	cut := digestTextLimit(digests)
	var total float64
	for _, st := range stats {
		total += st.seconds
	}
	rows := make([]DBStatementRow, 0, len(digests))
	for _, d := range digests {
		st := stats[d.schema+"\x00"+d.digest]
		if st.calls <= 0 && st.seconds <= 0 {
			continue
		}
		row := DBStatementRow{MySQLStatementStats: mysqlStatementStats(d.text, "mysql", d, st), TotalTimeMs: roundTo(st.seconds*1000, 3),
			Truncated: cut > 0 && len([]rune(d.text)) >= cut}
		if total > 0 {
			row.TimeShare = roundTo(st.seconds/total, 4)
		}
		if returned := math.Max(st.sent, st.affected); returned > 0 {
			row.RowsExaminedPerReturned = roundTo(st.examined/returned, 1)
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].TotalTimeMs != rows[j].TotalTimeMs {
			return rows[i].TotalTimeMs > rows[j].TotalTimeMs
		}
		if rows[i].Calls != rows[j].Calls {
			return rows[i].Calls > rows[j].Calls
		}
		return rows[i].Digest < rows[j].Digest
	})
	resp := DBStatementsResponse{Kind: "mysql", Digests: len(rows), TotalTimeMs: roundTo(total*1000, 3), DigestTextLimit: cut}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	resp.Statements = rows
	return resp
}

// handleDatabaseStatements serves GET /databases/{id}/statements?from=&to=&environment=
// The environment picks the metrics datasource (requestContext), so it is in the cache key.
func (a *App) handleDatabaseStatements(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	id := strings.TrimSpace(req.PathValue("id"))
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	prom := a.dbProm(ctx)
	if prom == nil || id == "" {
		writeJSON(w, DBStatementsResponse{Statements: []DBStatementRow{}, Note: "metrics datasource not configured"})
		return
	}
	ck := cacheKey("dbstatements", req.Header.Get("X-Grafana-Org-Id"), roundedUnix(from), roundedUnix(to), env, id)
	a.writeCached(ctx, w, ck, "querying the server's statements failed", func(ctx context.Context) (any, error) {
		return a.queryStatements(ctx, prom, id, from, to), nil
	})
}

func (a *App) queryStatements(ctx context.Context, prom promQuerier, id string, from, to time.Time) DBStatementsResponse {
	if now := time.Now(); to.After(now) {
		to = now
	}
	logger := log.DefaultLogger.With("handler", "database-statements")
	empty := DBStatementsResponse{Statements: []DBStatementRow{}, WindowSeconds: int(to.Sub(from).Seconds())}
	s, err := statementServerOf(ctx, prom, id, from, to)
	if err != nil {
		logger.Warn("exporter targets query failed", "error", err)
		empty.Incomplete = []string{"statements"}
		return empty
	}
	if s == nil {
		empty.Note = noStatementServer
		return empty
	}
	if isPostgres(s.kind) {
		empty.Kind = "postgres"
		resp, err := a.queryPGStatements(ctx, prom, s, from, to)
		if err != nil {
			logger.Warn("statements query failed", "server", id, "error", err)
			empty.Incomplete = []string{"statements"}
			return empty
		}
		resp.WindowSeconds = empty.WindowSeconds
		return resp
	}
	empty.Kind = "mysql"
	anchored := a.cachedOrDetectCapabilities(ctx).SpanMetrics.Anchored
	legs := func(w string) string { return statementsQuery(s.target.selector, w, anchored) }
	res, err := dbWindowQuery(ctx, prom, legs, sumAll, a.cachedOrDetectCapabilities(ctx), from, to)
	if err != nil {
		logger.Warn("statements query failed", "server", id, "error", err)
		empty.Incomplete = []string{"statements"}
		return empty
	}
	resp := buildStatements(res, dbStatementRows)
	resp.WindowSeconds = empty.WindowSeconds
	if resp.Digests == 0 {
		resp.Note = "The exporter reports no statement digests for this server: enable mysqld_exporter's perf_schema.eventsstatements collector (performance_schema must be on)."
	}
	return resp
}

// statementServices matches the services' statements (from traces) to a server's digests.
// stmts are the statements per tied host, digests the server's in the tie hour. Pure.
func statementServices(stmts map[string][]hostStatement, digests []mysqlDigest, svcSelector func(service, namespace string) string) DBStatementServicesResponse {
	resp := DBStatementServicesResponse{Statements: []DBStatementServices{}, Hosts: []string{}}
	type use struct {
		host string
		hs   hostStatement
	}
	byText := map[string][]use{}
	var texts []string
	hosts := make([]string, 0, len(stmts))
	for h := range stmts {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	resp.Hosts = hosts
	for _, h := range hosts {
		for _, s := range stmts[h] {
			if s.statement == "" {
				continue
			}
			if _, ok := byText[s.statement]; !ok {
				texts = append(texts, s.statement)
			}
			byText[s.statement] = append(byText[s.statement], use{h, s})
		}
	}
	matches := matchDigests(texts, digests)
	byDigest := map[string]*DBStatementServices{}
	var order []string
	for i, m := range matches {
		uses := byText[texts[i]]
		var count float64
		for _, u := range uses {
			count += u.hs.count
		}
		switch {
		case m.digest != nil && m.digest.calls >= digestCallsFloor*count:
		case m.ambiguous > 0:
			resp.Ambiguous++
			continue
		default:
			resp.Unmatched++
			continue
		}
		resp.Matched++
		k := m.digest.schema + "\x00" + m.digest.digest
		ds, ok := byDigest[k]
		if !ok {
			ds = &DBStatementServices{Schema: m.digest.schema, Digest: m.digest.digest, Services: []DBStatementService{}}
			byDigest[k] = ds
			order = append(order, k)
		}
		// One row per service; its trace link uses the host and raw text it sent most.
		bySvc := map[string]int{}
		best := map[int]float64{}
		for _, u := range uses {
			sk := u.hs.service + "\x00" + u.hs.namespace
			i, ok := bySvc[sk]
			if !ok {
				i = len(ds.Services)
				bySvc[sk] = i
				ds.Services = append(ds.Services, DBStatementService{Service: u.hs.service, Namespace: u.hs.namespace})
			}
			ds.Services[i].Calls += u.hs.count
			if u.hs.count > best[i] && u.hs.rawAttr != "" {
				best[i] = u.hs.count
				svc := svcSelector(u.hs.service, u.hs.namespace) + " && span.server.address=" + traceQLQuote(u.host)
				ds.Services[i].TraceQL = topQueryTraceQL(svc, dbRawGroup{raw: u.hs.raw, rawAttr: u.hs.rawAttr}, u.hs.statement, false)
			}
		}
	}
	for _, k := range order {
		ds := byDigest[k]
		for i := range ds.Services {
			ds.Services[i].Calls = math.Round(ds.Services[i].Calls)
		}
		sort.Slice(ds.Services, func(i, j int) bool { return ds.Services[i].Calls > ds.Services[j].Calls })
		resp.Statements = append(resp.Statements, *ds)
	}
	return resp
}

// handleDatabaseStatementServices serves GET /databases/{id}/statements/services?from=&to=&environment=&tracesUid=
func (a *App) handleDatabaseStatementServices(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	id := strings.TrimSpace(req.PathValue("id"))
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	prom := a.dbProm(ctx)
	if prom == nil || id == "" || tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, DBStatementServicesResponse{Statements: []DBStatementServices{}, Hosts: []string{}, Note: "metrics or traces datasource not configured"})
		return
	}
	headers := req.Header
	ck := cacheKey("dbstmtservices", headers.Get("X-Grafana-Org-Id"), roundedUnix(from), roundedUnix(to), env, tracesUID, id)
	a.writeCached(ctx, w, ck, "matching the statements to services failed", func(ctx context.Context) (any, error) {
		return a.queryStatementServices(ctx, headers, prom, env, tracesUID, id, from, to), nil
	})
}

func (a *App) queryStatementServices(ctx context.Context, headers http.Header, prom promQuerier, env, tracesUID, id string, from, to time.Time) DBStatementServicesResponse {
	logger := log.DefaultLogger.With("handler", "database-statement-services")
	resp := DBStatementServicesResponse{Statements: []DBStatementServices{}, Hosts: []string{}}
	ties := a.dbTiesCached(ctx, headers, env, tracesUID, from, to)
	resp.TieFrom, resp.TieTo = ties.TieFrom, ties.TieTo
	_, hosts := serverServices(ties, id)
	if len(hosts) == 0 {
		resp.Note = "No service is tied to this server, so its statements cannot be matched to services."
		resp.Incomplete = ties.Incomplete
		return resp
	}
	api := a.newTempoAPI(ctx, headers, tracesUID)
	s, err := statementServerOf(ctx, prom, id, from, to)
	if err != nil || s == nil || api == nil {
		resp.Incomplete = []string{"servers"}
		return resp
	}
	tieFrom, tieTo := time.UnixMilli(ties.TieFrom), time.UnixMilli(ties.TieTo)
	stmts := map[string][]hostStatement{}
	for _, h := range hosts {
		if _, done := stmts[h.Address]; done {
			continue
		}
		hs, err := a.hostStatements(ctx, api, h.Address, h.System, tieFrom, tieTo)
		if err != nil {
			logger.Warn("host statements query failed", "host", sanitizeLogValue(h.Address), "error", err)
			resp.Incomplete = append(resp.Incomplete, "statements")
			continue
		}
		stmts[h.Address] = hs
	}
	var digests []mysqlDigest
	if isPostgres(s.kind) {
		src := pgSourceOf(s.kind)
		res, err := sharedInstant(ctx, prom, pgStatementsQuery(src, s.target.selector, "", "", promWindow(tieFrom, tieTo), false), tieTo)
		if err != nil {
			logger.Warn("postgres statements query failed", "error", err)
			resp.Incomplete = append(resp.Incomplete, "digests")
			return resp
		}
		digests = pgDigests(src, res)
	} else {
		res, err := sharedInstant(ctx, prom, mysqlDigestCallsQuery(promWindow(tieFrom, tieTo)), tieTo)
		if err != nil {
			logger.Warn("mysql digests query failed", "error", err)
			resp.Incomplete = append(resp.Incomplete, "digests")
			return resp
		}
		f, err := dbDiscover(ctx, prom, from, to)
		if err != nil {
			resp.Incomplete = append(resp.Incomplete, "servers")
			return resp
		}
		digests = digestsByServer(res, f)[s.target.selector]
	}
	out := statementServices(stmts, digests, func(service, namespace string) string {
		return a.endpointSelectors(namespace, service, "", "server").svc
	})
	out.TieFrom, out.TieTo, out.Incomplete = resp.TieFrom, resp.TieTo, resp.Incomplete
	return out
}

var reDigestHex = regexp.MustCompile(`^[0-9a-fA-F]{8,128}$`)

// handleDatabaseStatement serves GET /databases/{id}/statement?schema=&digest=&from=&to=&environment=
func (a *App) handleDatabaseStatement(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	id := strings.TrimSpace(req.PathValue("id"))
	q := req.URL.Query()
	schema, digest := q.Get("schema"), q.Get("digest")
	prom := a.dbProm(ctx)
	if prom == nil || id == "" || (!reDigestHex.MatchString(digest) && !rePGQueryID.MatchString(digest)) || len(schema) > 256 {
		writeJSON(w, DBStatementDetailResponse{Timeline: DBTimeline{Times: []int64{}, Seconds: []float64{}, Panels: []DBPanel{}},
			Note: "metrics datasource not configured, or no valid digest"})
		return
	}
	from, to := parseTimeRange(req)
	ck := cacheKey("dbstatement", req.Header.Get("X-Grafana-Org-Id"), roundedUnix(from), roundedUnix(to), parseEnvironment(req), id, schema, digest)
	a.writeCached(ctx, w, ck, "querying the statement failed", func(ctx context.Context) (any, error) {
		return a.queryStatementDetail(ctx, prom, a.cachedOrDetectCapabilities(ctx), id, schema, digest, from, to), nil
	})
}

// statementTimeTotalQuery reads the time of every statement digest a server reported over w
// (the window or one step of it): what a statement's share of statement time is measured
// against, as in the Top statements table.
func statementTimeTotalQuery(serverSel, w string, anchored bool) string {
	return "sum(" + windowFn("increase", "mysql_perf_schema_events_statements_seconds_total", "{"+serverSel+`, digest!=""}`, w, anchored) + ")"
}

// statementTimeShare is a statement's part (0..1) of its server's statement time over the
// window (statementTimeTotalQuery's answer), 0 when that is unknown. Pure.
func statementTimeShare(totalMs float64, total []queries.PromResult) float64 {
	if len(total) == 0 {
		return 0
	}
	secs := finite(total[0].Value.Float())
	if secs <= 0 {
		return 0
	}
	return roundTo(math.Min(1, totalMs/1000/secs), 4)
}

// statementRangeExprs read one digest per step.
func statementRangeExprs(sel string, step time.Duration, anchored bool) []statExpr {
	inc := rangeSel(step, anchored)
	f := func(metric string) string { return fmt.Sprintf(`sum(increase(%s{%s}%s))`, metric, sel, inc) }
	return []statExpr{
		{"calls", f("mysql_perf_schema_events_statements_total")},
		{"seconds", f("mysql_perf_schema_events_statements_seconds_total")},
		{"examined", f("mysql_perf_schema_events_statements_rows_examined_total")},
		{"sent", f("mysql_perf_schema_events_statements_rows_sent_total")},
		{"errors", f("mysql_perf_schema_events_statements_errors_total")},
		{"lock", f("mysql_perf_schema_events_statements_lock_time_seconds_total")},
	}
}

// statementPanels are a digest's charts: calls, time per call and rows examined per call. Pure.
func statementPanels(t timelineOps) []DBPanel {
	perCall := func(num []*float64, k float64) []*float64 {
		calls := t.leg("calls")
		out := make([]*float64, len(num))
		for i, v := range num {
			if v != nil && calls[i] != nil && *calls[i] > 0 {
				out[i] = ptr(roundTo(*v / *calls[i] * k, 4))
			}
		}
		return out
	}
	return []DBPanel{
		{Key: "calls", Title: "Calls", Unit: "ops", Description: "Executions per second, every client of the server.",
			Series: []DBSeries{dbLine("calls/s", t.perSecond(t.leg("calls"))), dbLine("errors/s", t.perSecond(t.leg("errors")))}},
		{Key: "time", Title: "Time per call", Unit: "ms", Description: "Average execution time and lock time per call, per step.",
			Series: []DBSeries{dbLine("avg time", perCall(t.leg("seconds"), 1000)), dbLine("lock time", perCall(t.leg("lock"), 1000))}},
		{Key: "rows", Title: "Rows per call", Unit: "short", Description: "Rows examined and rows sent per call, per step.",
			Series: []DBSeries{dbLine("examined", perCall(t.leg("examined"), 1)), dbLine("sent", perCall(t.leg("sent"), 1))}},
	}
}

func (a *App) queryStatementDetail(ctx context.Context, prom promQuerier, caps queries.Capabilities, id, schema, digest string, from, to time.Time) DBStatementDetailResponse {
	if now := time.Now(); to.After(now) {
		to = now
	}
	logger := log.DefaultLogger.With("handler", "database-statement")
	resp := DBStatementDetailResponse{Timeline: DBTimeline{Times: []int64{}, Seconds: []float64{}, Panels: []DBPanel{}}}
	s, err := statementServerOf(ctx, prom, id, from, to)
	if err != nil {
		resp.Incomplete = []string{"statement"}
		return resp
	}
	if s == nil {
		resp.Note = noStatementServer
		return resp
	}
	plan := dbFleetPlan(caps, from, to)
	buckets := plan.buckets()
	resp.Timeline.StepMs = plan.step.Milliseconds()
	for _, b := range buckets {
		resp.Timeline.Times = append(resp.Timeline.Times, b.startMs)
		resp.Timeline.Seconds = append(resp.Timeline.Seconds, float64(b.endMs-b.startMs)/1000)
	}
	if isPostgres(s.kind) {
		if !rePGQueryID.MatchString(digest) {
			resp.Note = "Not a Postgres queryid."
			return resp
		}
		return a.pgStatementDetail(ctx, prom, caps, s, schema, digest, from, to, plan, resp)
	}
	sel := s.target.selector + `, schema=` + promStr(schema) + `, digest=` + promStr(digest)
	var winRes, rangeRes, totalRes []queries.PromResult
	var winErr, rangeErr, totalErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		rangeRes, rangeErr = planSeries(ctx, prom, func(rng time.Duration) string { return dbLegs(statementRangeExprs(sel, rng, plan.anchored)) }, plan)
	}()
	go func() {
		defer wg.Done()
		totalRes, totalErr = dbWindowQuery(ctx, prom, func(w string) string { return statementTimeTotalQuery(s.target.selector, w, plan.anchored) }, sumAll, caps, from, to)
	}()
	winRes, winErr = dbWindowQuery(ctx, prom, func(w string) string { return statementsQuery(sel, w, plan.anchored) }, sumAll, caps, from, to)
	wg.Wait()
	if winErr != nil {
		logger.Warn("statement query failed", "error", winErr)
		resp.Incomplete = append(resp.Incomplete, "statement")
	} else if st := buildStatements(winRes, 1); len(st.Statements) > 0 {
		resp.Found = true
		resp.Statement = &st.Statements[0]
		// buildStatements measured the digest against itself; its share is of the server's time.
		resp.Statement.TimeShare = statementTimeShare(resp.Statement.TotalTimeMs, totalRes)
		if totalErr != nil {
			logger.Warn("statement time total query failed", "error", totalErr)
			resp.Incomplete = append(resp.Incomplete, "share")
		}
	} else {
		resp.Note = "The server did not run this statement in the window (or the exporter no longer reports it)."
	}
	if rangeErr != nil {
		logger.Warn("statement series query failed", "error", rangeErr)
		resp.Incomplete = append(resp.Incomplete, "series")
	} else {
		resp.Timeline.Panels = statementPanels(timelineOps{buckets: buckets, legs: detailLegs(rangeRes, buckets)})
	}
	return resp
}

// tablesQuery reads each table's I/O wait time and operations over w (the window or one step
// of it), and with indexes each index's I/O count (the primary key and full scans aside).
func tablesQuery(sel, w string, anchored, indexes bool) string {
	s := "{" + sel + "}"
	legs := []string{
		tagSeries(fmt.Sprintf(`sum by (schema, name) (%s) > 0`, windowFn("increase", "mysql_perf_schema_table_io_waits_seconds_total", s, w, anchored)), dbStatLabel, "secs"),
		tagSeries(fmt.Sprintf(`sum by (schema, name, operation) (%s) > 0`, windowFn("increase", "mysql_perf_schema_table_io_waits_total", s, w, anchored)), dbStatLabel, "ops"),
	}
	if indexes {
		ix := "{" + sel + `, index!~"NONE|PRIMARY"}`
		legs = append(legs, tagSeries(fmt.Sprintf(`sum by (schema, name, index) (%s)`, windowFn("increase", "mysql_perf_schema_index_io_waits_total", ix, w, anchored)), dbStatLabel, "ix"))
	}
	return strings.Join(legs, " or ")
}

// unusedIndexes reads the indexes' counts per step: an index is unused when its count did not
// move in any step and it reported in the window's first and last steps (it existed the whole
// window). It answers "unused" series and the "indexes" count (those reporting at the end), as
// buildTables reads them. Pure.
func unusedIndexes(ix []queries.PromResult, buckets []smBucket, at time.Time) []queries.PromResult {
	if len(buckets) == 0 {
		return nil
	}
	first, last := buckets[0].endMs, buckets[len(buckets)-1].endMs
	type acc struct {
		m                      map[string]string
		atFirst, atLast, moved bool
	}
	byKey := map[string]*acc{}
	var order []string
	for _, r := range ix {
		k := r.Metric["schema"] + "\x00" + r.Metric["name"] + "\x00" + r.Metric["index"]
		a, ok := byKey[k]
		if !ok {
			a = &acc{m: r.Metric}
			byKey[k] = a
			order = append(order, k)
		}
		for _, p := range r.Values {
			v := p.Float()
			if math.IsNaN(v) {
				continue
			}
			switch p.Timestamp() * 1000 {
			case first:
				a.atFirst = true
			case last:
				a.atLast = true
			}
			if v > 0 {
				a.moved = true
			}
		}
	}
	ts := float64(at.Unix())
	var out []queries.PromResult
	present := 0
	for _, k := range order {
		a := byKey[k]
		if a.atLast {
			present++
		}
		if !a.moved && a.atFirst && a.atLast {
			out = append(out, queries.PromResult{Metric: map[string]string{dbStatLabel: "unused", "schema": a.m["schema"], "name": a.m["name"], "index": a.m["index"]},
				Value: queries.NewPromValue(ts, "0")})
		}
	}
	return append(out, queries.PromResult{Metric: map[string]string{dbStatLabel: "indexes"}, Value: queries.NewPromValue(ts, strconv.Itoa(present))})
}

// buildTables reads the tables answer. Pure.
func buildTables(res []queries.PromResult, checkUnused bool) DBTablesResponse {
	resp := DBTablesResponse{Tables: []DBTableRow{}}
	byTable := map[string]*DBTableRow{}
	var order []string
	table := func(schema, name string) *DBTableRow {
		k := schema + "\x00" + name
		t, ok := byTable[k]
		if !ok {
			t = &DBTableRow{Schema: schema, Table: name}
			byTable[k] = t
			order = append(order, k)
		}
		return t
	}
	var unused []DBUnusedIndex
	indexes := 0.0
	for _, r := range res {
		m := r.Metric
		v := finite(r.Value.Float())
		switch m[dbStatLabel] {
		case "secs":
			table(m["schema"], m["name"]).WaitSeconds += v
		case "ops":
			t := table(m["schema"], m["name"])
			switch m["operation"] {
			case "fetch":
				t.Fetch += v
			case "insert":
				t.Insert += v
			case "update":
				t.Update += v
			case "delete":
				t.Delete += v
			}
		case "unused":
			unused = append(unused, DBUnusedIndex{Schema: m["schema"], Table: m["name"], Index: m["index"]})
		case "indexes":
			indexes = v
		}
	}
	var total float64
	for _, k := range order {
		total += byTable[k].WaitSeconds
	}
	for _, k := range order {
		t := *byTable[k]
		t.WaitSeconds = roundTo(t.WaitSeconds, 4)
		t.Fetch, t.Insert, t.Update, t.Delete = math.Round(t.Fetch), math.Round(t.Insert), math.Round(t.Update), math.Round(t.Delete)
		if total > 0 {
			t.Share = roundTo(byTable[k].WaitSeconds/total, 4)
		}
		resp.Tables = append(resp.Tables, t)
	}
	sort.Slice(resp.Tables, func(i, j int) bool {
		a, b := resp.Tables[i], resp.Tables[j]
		if a.WaitSeconds != b.WaitSeconds {
			return a.WaitSeconds > b.WaitSeconds
		}
		return a.Fetch+a.Insert+a.Update+a.Delete > b.Fetch+b.Insert+b.Update+b.Delete
	})
	if len(resp.Tables) > dbTableRows {
		resp.Tables = resp.Tables[:dbTableRows]
	}
	if !checkUnused {
		return resp
	}
	if indexes == 0 {
		resp.UnusedNote = "The exporter reports no index I/O (mysqld_exporter's perf_schema.indexiowaits collector), so unused indexes cannot be told."
		return resp
	}
	for i := range unused {
		_, used := byTable[unused[i].Schema+"\x00"+unused[i].Table]
		unused[i].TableIdle = !used
	}
	sort.Slice(unused, func(i, j int) bool {
		a, b := unused[i], unused[j]
		if a.TableIdle != b.TableIdle {
			return !a.TableIdle
		}
		if a.Schema+a.Table != b.Schema+b.Table {
			return a.Schema+"."+a.Table < b.Schema+"."+b.Table
		}
		return a.Index < b.Index
	})
	resp.UnusedTotal = len(unused)
	if len(unused) > dbUnusedRows {
		unused = unused[:dbUnusedRows]
	}
	resp.UnusedIndexes = unused
	if resp.UnusedIndexes == nil {
		resp.UnusedIndexes = []DBUnusedIndex{}
	}
	return resp
}

// handleDatabaseTables serves GET /databases/{id}/tables?from=&to=&environment=
func (a *App) handleDatabaseTables(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	id := strings.TrimSpace(req.PathValue("id"))
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	prom := a.dbProm(ctx)
	if prom == nil || id == "" {
		writeJSON(w, DBTablesResponse{Tables: []DBTableRow{}, UnusedNote: "metrics datasource not configured"})
		return
	}
	ck := cacheKey("dbtables", req.Header.Get("X-Grafana-Org-Id"), roundedUnix(from), roundedUnix(to), env, id)
	a.writeCached(ctx, w, ck, "querying the server's tables failed", func(ctx context.Context) (any, error) {
		return a.queryTables(ctx, prom, id, from, to), nil
	})
}

func (a *App) queryTables(ctx context.Context, prom promQuerier, id string, from, to time.Time) DBTablesResponse {
	if now := time.Now(); to.After(now) {
		to = now
	}
	logger := log.DefaultLogger.With("handler", "database-tables")
	empty := DBTablesResponse{Tables: []DBTableRow{}, WindowSeconds: int(to.Sub(from).Seconds())}
	s, err := mysqlServerOf(ctx, prom, id, from, to)
	if err != nil {
		empty.Incomplete = []string{"tables"}
		return empty
	}
	if s == nil {
		empty.UnusedNote = "No MySQL server with this id reported in the window."
		return empty
	}
	caps := a.cachedOrDetectCapabilities(ctx)
	checkUnused := to.Sub(from) >= dbUnusedMinWindow
	legs := func(w string) string {
		return tablesQuery(s.target.selector, w, caps.SpanMetrics.Anchored, checkUnused)
	}
	var res []queries.PromResult
	if plan, stepped := dbWindowPlan(caps, from, to); checkUnused && stepped {
		// Unused indexes need each step: an index must report at both ends of the window.
		var raw []queries.PromResult
		raw, err = planSeries(ctx, prom, func(rng time.Duration) string { return legs(fmt.Sprintf("%ds", int64(rng/time.Second))) }, plan)
		var tables, ix []queries.PromResult
		for _, r := range raw {
			if r.Metric[dbStatLabel] == "ix" {
				ix = append(ix, r)
			} else {
				tables = append(tables, r)
			}
		}
		res = append(reduceWindow(tables, plan.buckets(), sumAll, plan.to), unusedIndexes(ix, plan.buckets(), plan.to)...)
	} else {
		res, err = dbWindowQuery(ctx, prom, legs, sumAll, caps, from, to)
	}
	if err != nil {
		logger.Warn("tables query failed", "server", id, "error", err)
		empty.Incomplete = []string{"tables"}
		return empty
	}
	resp := buildTables(res, checkUnused)
	resp.WindowSeconds = empty.WindowSeconds
	if !checkUnused {
		resp.UnusedNote = "Indexes not used are listed for windows of a day or more: a shorter window says too little about an index."
	}
	return resp
}
