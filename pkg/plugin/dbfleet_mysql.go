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
}

// DBStatementsResponse is the /databases/{id}/statements payload.
type DBStatementsResponse struct {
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
	// Incomplete names what did not answer: "statement", "series".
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
	f, err := dbDiscover(ctx, prom, from, to)
	if err != nil {
		return nil, err
	}
	s := f.server(id)
	if s == nil || s.kind != "mysql" {
		return nil, nil
	}
	return s, nil
}

// statementsQuery reads every digest's counters on a server (digestDetailQuery) and its text.
func statementsQuery(sel, w string) string {
	return digestDetailQuery(sel, nil, w) + " or " +
		fmt.Sprintf(`label_replace(sum by (schema, digest, digest_text) (increase(mysql_perf_schema_events_statements_total{%s, digest!=""}[%s])) > 0, "stat", "text", "", "")`, sel, w)
}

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
	resp := DBStatementsResponse{Digests: len(rows), TotalTimeMs: roundTo(total*1000, 3), DigestTextLimit: cut}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	resp.Statements = rows
	return resp
}

// handleDatabaseStatements serves GET /databases/{id}/statements?from=&to=
func (a *App) handleDatabaseStatements(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	id := strings.TrimSpace(req.PathValue("id"))
	from, to := parseTimeRange(req)
	prom := a.dbProm(ctx)
	if prom == nil || id == "" {
		writeJSON(w, DBStatementsResponse{Statements: []DBStatementRow{}, Note: "metrics datasource not configured"})
		return
	}
	ck := cacheKey("dbstatements", req.Header.Get("X-Grafana-Org-Id"), roundedUnix(from), roundedUnix(to), id)
	a.writeCached(w, ck, "querying the server's statements failed", func() (any, error) {
		return a.queryStatements(ctx, prom, id, from, to), nil
	})
}

func (a *App) queryStatements(ctx context.Context, prom promQuerier, id string, from, to time.Time) DBStatementsResponse {
	if now := time.Now(); to.After(now) {
		to = now
	}
	logger := log.DefaultLogger.With("handler", "database-statements")
	empty := DBStatementsResponse{Statements: []DBStatementRow{}, WindowSeconds: int(to.Sub(from).Seconds())}
	s, err := mysqlServerOf(ctx, prom, id, from, to)
	if err != nil {
		logger.Warn("exporter targets query failed", "error", err)
		empty.Incomplete = []string{"statements"}
		return empty
	}
	if s == nil {
		empty.Note = "No MySQL server with this id reported in the window."
		return empty
	}
	res, err := sharedInstant(ctx, prom, statementsQuery(s.target.selector, promWindow(from, to)), to)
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
	a.writeCached(w, ck, "matching the statements to services failed", func() (any, error) {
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
	s, err := mysqlServerOf(ctx, prom, id, from, to)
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
	digests := digestsByServer(res, f)[s.target.selector]
	out := statementServices(stmts, digests, func(service, namespace string) string {
		return a.endpointSelectors(namespace, service, "", "server").svc
	})
	out.TieFrom, out.TieTo, out.Incomplete = resp.TieFrom, resp.TieTo, resp.Incomplete
	return out
}

var reDigestHex = regexp.MustCompile(`^[0-9a-fA-F]{8,128}$`)

// handleDatabaseStatement serves GET /databases/{id}/statement?schema=&digest=&from=&to=
func (a *App) handleDatabaseStatement(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	id := strings.TrimSpace(req.PathValue("id"))
	q := req.URL.Query()
	schema, digest := q.Get("schema"), q.Get("digest")
	prom := a.dbProm(ctx)
	if prom == nil || id == "" || !reDigestHex.MatchString(digest) || len(schema) > 256 {
		writeJSON(w, DBStatementDetailResponse{Timeline: DBTimeline{Times: []int64{}, Seconds: []float64{}, Panels: []DBPanel{}},
			Note: "metrics datasource not configured, or no valid digest"})
		return
	}
	from, to := parseTimeRange(req)
	ck := cacheKey("dbstatement", req.Header.Get("X-Grafana-Org-Id"), roundedUnix(from), roundedUnix(to), id, schema, digest)
	a.writeCached(w, ck, "querying the statement failed", func() (any, error) {
		return a.queryStatementDetail(ctx, prom, a.cachedOrDetectCapabilities(ctx), id, schema, digest, from, to), nil
	})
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
	s, err := mysqlServerOf(ctx, prom, id, from, to)
	if err != nil {
		resp.Incomplete = []string{"statement"}
		return resp
	}
	if s == nil {
		resp.Note = "No MySQL server with this id reported in the window."
		return resp
	}
	sel := s.target.selector + `, schema=` + promStr(schema) + `, digest=` + promStr(digest)
	plan := dbFleetPlan(caps, from, to)
	buckets := dbWholeBuckets(plan)
	resp.Timeline.StepMs = plan.step.Milliseconds()
	for _, b := range buckets {
		resp.Timeline.Times = append(resp.Timeline.Times, b.startMs)
		resp.Timeline.Seconds = append(resp.Timeline.Seconds, float64(b.endMs-b.startMs)/1000)
	}
	var winRes, rangeRes []queries.PromResult
	var winErr, rangeErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		rangeRes, rangeErr = sharedRange(ctx, prom, dbLegs(statementRangeExprs(sel, plan.step, plan.anchored)), plan)
	}()
	winRes, winErr = sharedInstant(ctx, prom, statementsQuery(sel, promWindow(from, to)), to)
	<-done
	if winErr != nil {
		logger.Warn("statement query failed", "error", winErr)
		resp.Incomplete = append(resp.Incomplete, "statement")
	} else if st := buildStatements(winRes, 1); len(st.Statements) > 0 {
		resp.Found = true
		resp.Statement = &st.Statements[0]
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

// tablesQuery reads each table's I/O wait time and operations, and (unusedFrom set) the
// indexes whose counters did not move in the window and that existed at both its ends.
func tablesQuery(sel, w string, unusedFrom time.Time) string {
	legs := []string{
		tagSeries(fmt.Sprintf(`sum by (schema, name) (increase(mysql_perf_schema_table_io_waits_seconds_total{%s}[%s])) > 0`, sel, w), dbStatLabel, "secs"),
		tagSeries(fmt.Sprintf(`sum by (schema, name, operation) (increase(mysql_perf_schema_table_io_waits_total{%s}[%s])) > 0`, sel, w), dbStatLabel, "ops"),
	}
	if !unusedFrom.IsZero() {
		ix := fmt.Sprintf(`mysql_perf_schema_index_io_waits_total{%s, index!~"NONE|PRIMARY"}`, sel)
		legs = append(legs, tagSeries(fmt.Sprintf(`(sum by (schema, name, index) (increase(%[1]s[%[2]s])) == 0)`+
			` and on (schema, name, index) group by (schema, name, index) (last_over_time(%[1]s[15m] @ %[3]d))`+
			` and on (schema, name, index) group by (schema, name, index) (last_over_time(%[1]s[15m]))`, ix, w, unusedFrom.Unix()), dbStatLabel, "unused"),
			tagSeries(fmt.Sprintf(`count(%s)`, ix), dbStatLabel, "indexes"))
	}
	return strings.Join(legs, " or ")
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

// handleDatabaseTables serves GET /databases/{id}/tables?from=&to=
func (a *App) handleDatabaseTables(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	id := strings.TrimSpace(req.PathValue("id"))
	from, to := parseTimeRange(req)
	prom := a.dbProm(ctx)
	if prom == nil || id == "" {
		writeJSON(w, DBTablesResponse{Tables: []DBTableRow{}, UnusedNote: "metrics datasource not configured"})
		return
	}
	ck := cacheKey("dbtables", req.Header.Get("X-Grafana-Org-Id"), roundedUnix(from), roundedUnix(to), id)
	a.writeCached(w, ck, "querying the server's tables failed", func() (any, error) {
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
	var unusedFrom time.Time
	checkUnused := to.Sub(from) >= dbUnusedMinWindow
	if checkUnused {
		unusedFrom = from
	}
	res, err := sharedInstant(ctx, prom, tablesQuery(s.target.selector, promWindow(from, to), unusedFrom), to)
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
