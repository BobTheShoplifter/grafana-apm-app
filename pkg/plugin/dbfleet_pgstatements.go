package plugin

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// A Postgres server's Top statements, from pg_stat_statements through its exporter
// (dbpostgres.go): CloudNativePG's extra monitoring query (cnpg_pg_stat_statements_*) or
// postgres_exporter's stat_statements collector (pg_stat_statements_*, the text in
// pg_stat_statements_query_id). A statement is a queryid in a database, its text Postgres's
// normalized one ($1 for every constant), summed over the roles that ran it and, for a
// CloudNativePG cluster, over its instances.
//
// Both exporters report only the statements with the most execution time at each scrape (50 per
// instance, 100 per server): a statement that drops out of that list and returns loses the
// calls in between, so a quiet statement's numbers are a floor, like MySQL's digests.
//
// The rows reuse the MySQL statement row (DBStatementRow): schema is the database, digest the
// queryid. Postgres has no per-statement errors, index use or lock time; it has rows per call,
// the shared-buffer hit share (CloudNativePG) and block I/O time (postgres_exporter, with
// track_io_timing on).

const (
	// pgFlagMissShare and pgFlagMissBlocks: a statement that reads this part of its blocks, and
	// at least this many per call, from outside shared buffers.
	pgFlagMissShare  = 0.1
	pgFlagMissBlocks = 100.0
	// pgFlagIOShare: block I/O time against the statement's time.
	pgFlagIOShare = 0.2
	// pgFlagRowsPerCall: rows returned or changed per call.
	pgFlagRowsPerCall = 10000.0
)

// rePGQueryID is a pg_stat_statements queryid: a signed 64-bit integer.
var rePGQueryID = regexp.MustCompile(`^-?[0-9]{1,20}$`)

// pgStatementStats are a statement's counters over the window.
type pgStatementStats struct {
	calls, seconds, rows, hit, read, ioRead, ioWrite float64
}

// pgStatementsQuery reads a server's statements over w (the window or one step of it): each
// counter by database and queryid tagged with a "stat" label (only those that moved), and the
// texts (stat="text"). datname and queryid narrow it to one statement when set.
func pgStatementsQuery(src pgSource, serverSel, datname, queryid, w string, anchored bool) string {
	join := func(parts ...string) string {
		var out []string
		for _, p := range parts {
			if p != "" {
				out = append(out, p)
			}
		}
		return strings.Join(out, ", ")
	}
	qid := `queryid!=""`
	if queryid != "" {
		qid = "queryid=" + promStr(queryid)
	}
	db := ""
	if datname != "" {
		db = "datname=" + promStr(datname)
	}
	sel := join(serverSel, db, qid)
	leg := func(key string, m pgMetric) string {
		return tagSeries(fmt.Sprintf(`sum by (datname, queryid) (%s) > 0`, windowFn("increase", m.name, m.braces(sel), w, anchored)), "stat", key)
	}
	legs := []string{leg("calls", src.stmtCalls), leg("seconds", src.stmtSeconds), leg("rows", src.stmtRows)}
	for _, o := range []struct {
		key string
		m   pgMetric
	}{{"hit", src.stmtHit}, {"read", src.stmtRead}, {"ioread", src.stmtIORead}, {"iowrite", src.stmtIOWrite}} {
		if o.m.name != "" {
			legs = append(legs, leg(o.key, o.m))
		}
	}
	legs = append(legs, tagSeries(fmt.Sprintf(`group by (datname, queryid, %s) (%s)`, src.stmtRoleLabel,
		windowFn("last_over_time", src.stmtCalls.name, src.stmtCalls.braces(sel), w, false)), "stat", "role"))
	if src.stmtText.name == "" {
		legs = append(legs, tagSeries(fmt.Sprintf(`max by (datname, queryid, query) (%s)`,
			windowFn("last_over_time", src.stmtCalls.name, src.stmtCalls.braces(sel), w, false)), "stat", "text"))
	} else {
		// The text series carry no database: a queryid's text is the same in every one.
		legs = append(legs, tagSeries(fmt.Sprintf(`max by (queryid, query) (%s)`,
			windowFn("last_over_time", src.stmtText.name, src.stmtText.braces(join(serverSel, qid)), w, false)), "stat", "text"))
	}
	return strings.Join(legs, " or ")
}

// pgStatementTimeTotalQuery reads the execution time of every statement a server reported over
// w: what a statement's share is measured against.
func pgStatementTimeTotalQuery(src pgSource, serverSel, w string, anchored bool) string {
	return "sum(" + windowFn("increase", src.stmtSeconds.name, src.stmtSeconds.braces(serverSel+`, queryid!=""`), w, anchored) + ")"
}

// parsePGStatements reads pgStatementsQuery's answer: counters, texts and roles by database and
// queryid ("\x00"+queryid for a text without a database). Pure.
func parsePGStatements(src pgSource, res []queries.PromResult) (map[string]*pgStatementStats, map[string]string, map[string][]string) {
	stats := map[string]*pgStatementStats{}
	texts := map[string]string{}
	roles := map[string][]string{}
	for _, r := range res {
		m := r.Metric
		k := m["datname"] + "\x00" + m["queryid"]
		switch m["stat"] {
		case "text":
			if q := m["query"]; q != "" {
				texts[k] = q
			}
			continue
		case "role":
			if role := m[src.stmtRoleLabel]; role != "" && !containsString(roles[k], role) {
				roles[k] = append(roles[k], role)
			}
			continue
		}
		st := stats[k]
		if st == nil {
			st = &pgStatementStats{}
			stats[k] = st
		}
		v := finite(r.Value.Float())
		switch m["stat"] {
		case "calls":
			st.calls += v
		case "seconds":
			st.seconds += v
		case "rows":
			st.rows += v
		case "hit":
			st.hit += v
		case "read":
			st.read += v
		case "ioread":
			st.ioRead += v
		case "iowrite":
			st.ioWrite += v
		}
	}
	for _, r := range roles {
		sort.Strings(r)
	}
	return stats, texts, roles
}

// pgText is a statement's text: its database's, else the queryid's.
func pgText(texts map[string]string, datname, queryid string) string {
	return firstNonEmpty(texts[datname+"\x00"+queryid], texts["\x00"+queryid])
}

// pgStatementRow is one statement's row. total is the seconds of every statement of the
// server (0: unknown); roles are the roles that ran it. Pure.
func pgStatementRow(src pgSource, datname, queryid, text string, roles []string, st pgStatementStats, total float64) DBStatementRow {
	stmt := text
	if stmt == "" {
		stmt = "queryid " + queryid + " (the exporter reported no text for it)"
	}
	row := DBStatementRow{
		MySQLStatementStats: MySQLStatementStats{Statement: stmt, DBSystem: "postgresql", Schema: datname, Digest: queryid, Calls: roundTo(st.calls, 0)},
		TotalTimeMs:         roundTo(st.seconds*1000, 3),
		Truncated:           src.stmtTextLimit > 0 && len([]rune(text)) >= src.stmtTextLimit,
		Roles:               roles,
	}
	if monitoringOnly(roles, src.monitorRoles) {
		row.Flags = append(row.Flags, StatementFlag{Kind: "monitoring", Text: "The exporter's own query"})
	}
	if total > 0 {
		row.TimeShare = roundTo(min(1, st.seconds/total), 4)
	}
	if st.calls <= 0 {
		return row
	}
	row.AvgLatencyMs = roundTo(st.seconds/st.calls*1000, 3)
	row.RowsPerCall = ptr(roundTo(st.rows/st.calls, 1))
	if src.stmtHit.name != "" && st.hit+st.read > 0 {
		row.CacheHitShare = ptr(roundTo(st.hit/(st.hit+st.read), 4))
		row.BlocksReadPerCall = ptr(roundTo(st.read/st.calls, 1))
		if 1-*row.CacheHitShare >= pgFlagMissShare && *row.BlocksReadPerCall >= pgFlagMissBlocks {
			row.Flags = append(row.Flags, StatementFlag{Kind: "cache_miss",
				Text: "Reads " + fmtThousands(*row.BlocksReadPerCall) + " blocks per call outside shared buffers"})
		}
	}
	if src.stmtIORead.name != "" {
		row.IOTimeMsPerCall = ptr(roundTo((st.ioRead+st.ioWrite)/st.calls*1000, 3))
		if st.seconds > 0 && (st.ioRead+st.ioWrite)/st.seconds >= pgFlagIOShare {
			row.Flags = append(row.Flags, StatementFlag{Kind: "io_wait", Text: "Waits on block I/O"})
		}
	}
	if *row.RowsPerCall >= pgFlagRowsPerCall {
		row.Flags = append(row.Flags, StatementFlag{Kind: "many_rows", Text: fmtThousands(*row.RowsPerCall) + " rows per call"})
	}
	return row
}

// monitoringOnly: every role that ran a statement is one the exporter runs as. Pure.
func monitoringOnly(roles, monitor []string) bool {
	if len(roles) == 0 || len(monitor) == 0 {
		return false
	}
	for _, r := range roles {
		if !containsString(monitor, r) {
			return false
		}
	}
	return true
}

// buildPGStatements turns a server's statement counters into rows, by time. Pure.
func buildPGStatements(src pgSource, res []queries.PromResult, limit int) DBStatementsResponse {
	stats, texts, roles := parsePGStatements(src, res)
	var total float64
	for _, st := range stats {
		total += st.seconds
	}
	rows := make([]DBStatementRow, 0, len(stats))
	for k, st := range stats {
		if st.calls <= 0 && st.seconds <= 0 {
			continue
		}
		datname, queryid, _ := strings.Cut(k, "\x00")
		rows = append(rows, pgStatementRow(src, datname, queryid, pgText(texts, datname, queryid), roles[k], *st, total))
	}
	sortStatementRows(rows)
	resp := DBStatementsResponse{Kind: "postgres", Digests: len(rows), TotalTimeMs: roundTo(total*1000, 3)}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	resp.Statements = rows
	return resp
}

// sortStatementRows orders statements by time, then calls.
func sortStatementRows(rows []DBStatementRow) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].TotalTimeMs != rows[j].TotalTimeMs {
			return rows[i].TotalTimeMs > rows[j].TotalTimeMs
		}
		if rows[i].Calls != rows[j].Calls {
			return rows[i].Calls > rows[j].Calls
		}
		if rows[i].Schema != rows[j].Schema {
			return rows[i].Schema < rows[j].Schema
		}
		return rows[i].Digest < rows[j].Digest
	})
}

// pgMatchText is a statement text as the services' statements are matched against it: the
// trace side is normalized (normalizeSQL), so the server's is too, without the length cut.
// pg_stat_statements writes a constant list as "($1 /*, ... */)", which becomes "(?)" as a
// normalized list does.
func pgMatchText(text string) string {
	s := reSQLStringOrComment.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasPrefix(m, "'") {
			return "?"
		}
		return " "
	})
	s = rePgBind.ReplaceAllString(s, "?")
	s = reHex.ReplaceAllString(s, "?")
	s = reNumber.ReplaceAllString(s, "?")
	s = rePlaceholderList.ReplaceAllString(s, "?")
	return strings.TrimSpace(reWhitespace.ReplaceAllString(s, " "))
}

// pgDigests are a server's statements as digests for the services match: the text normalized,
// cut where the exporter cuts it. Pure.
func pgDigests(src pgSource, res []queries.PromResult) []mysqlDigest {
	stats, texts, _ := parsePGStatements(src, res)
	out := make([]mysqlDigest, 0, len(stats))
	for k, st := range stats {
		datname, queryid, _ := strings.Cut(k, "\x00")
		text := pgText(texts, datname, queryid)
		if text == "" || st.calls <= 0 {
			continue
		}
		out = append(out, mysqlDigest{schema: datname, digest: queryid, text: pgMatchText(text), calls: st.calls,
			cut: src.stmtTextLimit > 0 && len([]rune(text)) >= src.stmtTextLimit})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].schema != out[j].schema {
			return out[i].schema < out[j].schema
		}
		return out[i].digest < out[j].digest
	})
	return out
}

// pgStatementRangeExprs read one statement per step.
func pgStatementRangeExprs(src pgSource, sel string, step time.Duration, anchored bool) []statExpr {
	inc := rangeSel(step, anchored)
	f := func(m pgMetric) string { return fmt.Sprintf(`sum(increase(%s%s))`, m.in(sel), inc) }
	exprs := []statExpr{{"calls", f(src.stmtCalls)}, {"seconds", f(src.stmtSeconds)}, {"rows", f(src.stmtRows)}}
	for _, o := range []struct {
		key string
		m   pgMetric
	}{{"hit", src.stmtHit}, {"read", src.stmtRead}, {"ioread", src.stmtIORead}, {"iowrite", src.stmtIOWrite}} {
		if o.m.name != "" {
			exprs = append(exprs, statExpr{o.key, f(o.m)})
		}
	}
	return exprs
}

// pgStatementPanels are a statement's charts: calls, time per call, rows per call and, for a
// CloudNativePG cluster, the shared-buffer hit ratio. Pure.
func pgStatementPanels(src pgSource, t timelineOps) []DBPanel {
	calls := t.leg("calls")
	perCall := func(num []*float64, k float64) []*float64 {
		out := make([]*float64, len(num))
		for i, v := range num {
			if v != nil && calls[i] != nil && *calls[i] > 0 {
				out[i] = ptr(roundTo(*v / *calls[i] * k, 4))
			}
		}
		return out
	}
	timeSeries := []DBSeries{dbLine("avg time", perCall(t.leg("seconds"), 1000))}
	if src.stmtIORead.name != "" {
		io := make([]*float64, len(calls))
		r, w := t.leg("ioread"), t.leg("iowrite")
		for i := range io {
			if r[i] != nil || w[i] != nil {
				var v float64
				if r[i] != nil {
					v += *r[i]
				}
				if w[i] != nil {
					v += *w[i]
				}
				io[i] = ptr(v)
			}
		}
		// Postgres counts block I/O time only with track_io_timing on: all zero means not tracked.
		for _, v := range io {
			if v != nil && *v > 0 {
				timeSeries = append(timeSeries, dbLine("block I/O", perCall(io, 1000)))
				break
			}
		}
	}
	panels := []DBPanel{
		{Key: "calls", Title: "Calls", Unit: "ops", Description: "Executions per second, every client of the server.",
			Series: []DBSeries{dbLine("calls/s", t.perSecond(calls))}},
		{Key: "time", Title: "Time per call", Unit: "ms", Description: "Average execution time per call (and block I/O time, when Postgres tracks it), per step.",
			Series: timeSeries},
		{Key: "rows", Title: "Rows per call", Unit: "short", Description: "Rows returned or changed per call, per step.",
			Series: []DBSeries{dbLine("rows", perCall(t.leg("rows"), 1))}},
	}
	if src.stmtHit.name != "" {
		panels = append(panels, DBPanel{Key: "cache_hit", Title: "Cache hit ratio", Unit: "percent",
			Description: "The statement's block reads served by shared buffers, per step.",
			Series:      []DBSeries{dbLine("hit ratio", hitRatio(t.leg("hit"), t.leg("read")))}})
	}
	return panels
}

// queryPGStatements reads a Postgres server's statements.
func (a *App) queryPGStatements(ctx context.Context, prom promQuerier, s *dbServer, from, to time.Time) (DBStatementsResponse, error) {
	src := pgSourceOf(s.kind)
	caps := a.cachedOrDetectCapabilities(ctx)
	legs := func(w string) string {
		return pgStatementsQuery(src, s.target.selector, "", "", w, caps.SpanMetrics.Anchored)
	}
	res, err := dbWindowQuery(ctx, prom, legs, sumAll, caps, from, to)
	if err != nil {
		return DBStatementsResponse{}, err
	}
	resp := buildPGStatements(src, res, dbStatementRows)
	if resp.Digests == 0 {
		if s.kind == kindPGExporter {
			resp.Note = "The exporter reports no statements for this server: run postgres_exporter with --collector.stat_statements " +
				"(and --collector.stat_statements.include_query for the texts), with the pg_stat_statements extension created in the database it connects to."
		} else {
			resp.Note = "The cluster reports no statements: CloudNativePG exports pg_stat_statements only through a custom monitoring query, " +
				"and the extension must exist (pg_stat_statements.track_utility set in the Cluster's postgresql parameters creates it)."
		}
	}
	return resp, nil
}

// pgStatementDetail reads one Postgres statement over the plan's window: its numbers, its share
// of the server's statement time, and its charts. resp has the plan's steps.
func (a *App) pgStatementDetail(ctx context.Context, prom promQuerier, caps queries.Capabilities, s *dbServer, datname, queryid string,
	from, to time.Time, plan smPlan, resp DBStatementDetailResponse) DBStatementDetailResponse {
	src := pgSourceOf(s.kind)
	buckets := plan.buckets()
	sel := s.target.selector + ", datname=" + promStr(datname) + ", queryid=" + promStr(queryid)
	var winRes, rangeRes, totalRes []queries.PromResult
	var winErr, rangeErr, totalErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		rangeRes, rangeErr = planSeries(ctx, prom, func(rng time.Duration) string { return dbLegs(pgStatementRangeExprs(src, sel, rng, plan.anchored)) }, plan)
	}()
	go func() {
		defer wg.Done()
		totalRes, totalErr = dbWindowQuery(ctx, prom, func(w string) string { return pgStatementTimeTotalQuery(src, s.target.selector, w, plan.anchored) }, sumAll, caps, from, to)
	}()
	winRes, winErr = dbWindowQuery(ctx, prom, func(w string) string {
		return pgStatementsQuery(src, s.target.selector, datname, queryid, w, plan.anchored)
	}, sumAll, caps, from, to)
	wg.Wait()
	logger := log.DefaultLogger.With("handler", "database-statement")
	if winErr != nil {
		logger.Warn("statement query failed", "error", winErr)
		resp.Incomplete = append(resp.Incomplete, "statement")
	} else if st := buildPGStatements(src, winRes, 1); len(st.Statements) > 0 {
		resp.Found = true
		resp.Statement = &st.Statements[0]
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
		resp.Timeline.Panels = pgStatementPanels(src, timelineOps{buckets: buckets, legs: detailLegs(rangeRes, buckets)})
	}
	return resp
}
