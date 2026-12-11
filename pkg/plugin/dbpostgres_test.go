package plugin

import (
	"strings"
	"testing"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// A managed Postgres read by a postgres_exporter Deployment, its address on the target.
var fxManagedPG = labelsOf("job", "postgres-exporter", "namespace", "monitoring", "cluster", "east", "pod", "postgres-exporter-6c7d8e9f5-uvwxy",
	"instance", "10.0.0.7:9187", "db_address", "private-orders-db.example.net")

func TestPostgresExporterServer(t *testing.T) {
	res := append(fleetTargetsFixture(), promRes("1", withLabels(fxManagedPG, "apm_db", kindPGExporter)))
	targets := parseExporterTargets(res)
	f := discoverServers(targets)
	var s *dbServer
	for _, x := range f.servers {
		if x.kind == kindPGExporter {
			s = x
		}
	}
	if s == nil {
		t.Fatal("no postgres_exporter server")
	}
	if s.id != "postgres~east~monitoring~postgres-exporter" || s.name != "postgres-exporter" {
		t.Errorf("id %q name %q", s.id, s.name)
	}
	// The pages name the database the exporter reads, from the address on its target.
	if s.title != "private-orders-db.example.net" {
		t.Errorf("title %q", s.title)
	}
	if len(s.members) != 1 || s.members[0].name != "postgres-exporter" {
		t.Errorf("members %+v", s.members)
	}
	if !strings.Contains(s.target.selector, `job="postgres-exporter"`) || !strings.Contains(s.target.selector, `instance=~"10\\.0\\.0\\.7:9187"`) {
		t.Errorf("selector %s", s.target.selector)
	}
	// A pg_up series of the window's legs finds it.
	if got, member := f.locate(kindPGExporter, fxManagedPG); got != s || member != "postgres-exporter" {
		t.Errorf("locate: %v %q", got, member)
	}

	// The app's host is the address on the target: tied, among the CloudNativePG clusters.
	ties := tieHosts([]DatabaseHost{{System: "postgresql", Address: "private-orders-db.example.net", Calls: 10}}, targets, map[string]string{"cluster": "east"}, "shop", nil, nil)
	if ties[0].target == nil || ties[0].target.kind != kindPGExporter || !strings.Contains(ties[0].how, "carries the address") {
		t.Fatalf("tie %+v", ties[0])
	}
}

func TestPostgresExporterExprs(t *testing.T) {
	legs := dbLegs(postgresWindowExprs(pgExporterSource, "3600s", "60s", false))
	for _, want := range []string{`pg_stat_activity_count{backend_type="client backend"}`, "pg_settings_max_connections{}", "pg_stat_database_xact_commit{}", "short_version)"} {
		if !strings.Contains(legs, want) {
			t.Errorf("window legs lack %s: %s", want, legs)
		}
	}
	if strings.Contains(legs, "waiting_max") || strings.Contains(legs, "cnpg_") {
		t.Errorf("postgres_exporter reports no lock waits and no cnpg_ series: %s", legs)
	}
	// CloudNativePG keeps its expressions.
	cnpg := dbLegs(postgresWindowExprs(cnpgSource, "3600s", "60s", false))
	for _, want := range []string{`cnpg_pg_settings_setting{name="max_connections"}`, "waiting_max", "cnpg_backends_total{}", "full)"} {
		if !strings.Contains(cnpg, want) {
			t.Errorf("cnpg legs lack %s: %s", want, cnpg)
		}
	}
	stat := serverStatsQuery(postgresStatExprs(pgExporterSource, `job="postgres-exporter"`, "", "3600s", "60s"))
	if !strings.Contains(stat, `pg_up{job="postgres-exporter"}`) || strings.Contains(stat, "waiting") {
		t.Errorf("stat exprs: %s", stat)
	}
	if v := pgVersion(map[string]string{"short_version": "18.6.0"}); v != "18.6" {
		t.Errorf("version %q", v)
	}
}

func TestPGStatementsQuery(t *testing.T) {
	q := pgStatementsQuery(pgExporterSource, `job="pe"`, "orders", "-42", "3600s", true)
	if !strings.Contains(q, `pg_stat_statements_calls_total{job="pe", datname="orders", queryid="-42"}[3600s] anchored`) {
		t.Errorf("counters not narrowed: %s", q)
	}
	// The text series carry no database.
	if !strings.Contains(q, `pg_stat_statements_query_id{job="pe", queryid="-42"}[3600s]`) {
		t.Errorf("text leg: %s", q)
	}
	c := pgStatementsQuery(cnpgSource, `namespace="shop"`, "", "", "600s", false)
	if !strings.Contains(c, `max by (datname, queryid, query) (last_over_time(cnpg_pg_stat_statements_calls{namespace="shop", queryid!=""}[600s]))`) ||
		!strings.Contains(c, "cnpg_pg_stat_statements_shared_blks_read") || strings.Contains(c, "block_read_seconds") {
		t.Errorf("cnpg query: %s", c)
	}
}

func pgStmtRes(stat, datname, queryid, value string) queries.PromResult {
	return promRes(value, labelsOf("stat", stat, "datname", datname, "queryid", queryid))
}

func TestBuildPGStatements(t *testing.T) {
	long := "SELECT " + strings.Repeat("x", 1100)
	res := []queries.PromResult{
		pgStmtRes("calls", "orders", "1", "100"), pgStmtRes("seconds", "orders", "1", "3"), pgStmtRes("rows", "orders", "1", "2000000"),
		pgStmtRes("ioread", "orders", "1", "1"),
		pgStmtRes("calls", "orders", "2", "1000"), pgStmtRes("seconds", "orders", "2", "1"), pgStmtRes("rows", "orders", "2", "1000"),
		pgStmtRes("calls", "users", "3", "10"), pgStmtRes("seconds", "users", "3", "0"),
		promRes("1", labelsOf("stat", "text", "queryid", "1", "query", "SELECT * FROM orders WHERE id = ANY($1)")),
		promRes("1", labelsOf("stat", "text", "queryid", "2", "query", long[:1024])),
	}
	resp := buildPGStatements(pgExporterSource, res, 10)
	if resp.Kind != "postgres" || resp.Digests != 3 || resp.TotalTimeMs != 4000 {
		t.Fatalf("resp %+v", resp)
	}
	first := resp.Statements[0]
	if first.Digest != "1" || first.Schema != "orders" || first.TimeShare != 0.75 || first.AvgLatencyMs != 30 || first.Calls != 100 {
		t.Errorf("first %+v", first)
	}
	if first.RowsPerCall == nil || *first.RowsPerCall != 20000 || first.IOTimeMsPerCall == nil || *first.IOTimeMsPerCall != 10 {
		t.Errorf("per call %+v", first)
	}
	kinds := map[string]bool{}
	for _, f := range first.Flags {
		kinds[f.Kind] = true
	}
	if !kinds["many_rows"] || !kinds["io_wait"] {
		t.Errorf("flags %+v", first.Flags)
	}
	if !resp.Statements[1].Truncated || resp.Statements[1].CacheHitShare != nil {
		t.Errorf("second %+v", resp.Statements[1])
	}
	// No text: the queryid stands in.
	if !strings.HasPrefix(resp.Statements[2].Statement, "queryid 3 ") {
		t.Errorf("third %q", resp.Statements[2].Statement)
	}

	// CloudNativePG: texts per database, the shared-buffer hit share.
	cn := buildPGStatements(cnpgSource, []queries.PromResult{
		pgStmtRes("calls", "app", "7", "10"), pgStmtRes("seconds", "app", "7", "2"),
		promRes("1", labelsOf("stat", "role", "datname", "app", "queryid", "7", "username", "shop")),
		promRes("1", labelsOf("stat", "role", "datname", "app", "queryid", "7", "username", "admin")),
		pgStmtRes("calls", "app", "8", "10"), pgStmtRes("seconds", "app", "8", "1"),
		promRes("1", labelsOf("stat", "role", "datname", "app", "queryid", "8", "username", "cnpg_metrics_exporter")),
		pgStmtRes("hit", "app", "7", "1000"), pgStmtRes("read", "app", "7", "3000"),
		promRes("1", labelsOf("stat", "text", "datname", "app", "queryid", "7", "query", "SELECT 1")),
	}, 10)
	s := cn.Statements[0]
	if s.Statement != "SELECT 1" || s.CacheHitShare == nil || *s.CacheHitShare != 0.25 || *s.BlocksReadPerCall != 300 || s.IOTimeMsPerCall != nil {
		t.Errorf("cnpg row %+v", s)
	}
	if len(s.Flags) != 1 || s.Flags[0].Kind != "cache_miss" || strings.Join(s.Roles, ",") != "admin,shop" {
		t.Errorf("cnpg flags %+v roles %v", s.Flags, s.Roles)
	}
	if m := cn.Statements[1]; len(m.Flags) != 1 || m.Flags[0].Kind != "monitoring" {
		t.Errorf("the exporter's own statement: %+v", m)
	}
}

func TestPGDigestsMatchTraceStatements(t *testing.T) {
	res := []queries.PromResult{
		pgStmtRes("calls", "orders", "11", "500"),
		pgStmtRes("calls", "orders", "12", "500"),
		promRes("1", labelsOf("stat", "text", "queryid", "11", "query", `SELECT "o"."id" FROM "orders" "o" WHERE "o"."user_id" IN ($1 /*, ... */) LIMIT $2`)),
		promRes("1", labelsOf("stat", "text", "queryid", "12", "query", `UPDATE "orders" SET "state" = $1 WHERE "id" = $2`)),
	}
	digests := pgDigests(pgExporterSource, res)
	if len(digests) != 2 || digests[0].text != `SELECT "o"."id" FROM "orders" "o" WHERE "o"."user_id" IN (? ) LIMIT ?` {
		t.Fatalf("digests %+v", digests)
	}
	stmts := []string{
		normalizeStatement("postgresql", `SELECT "o"."id" FROM "orders" "o" WHERE "o"."user_id" IN ($1, $2, $3) LIMIT 50`),
		normalizeStatement("postgresql", `UPDATE "orders" SET "state" = $1 WHERE "id" = $2`),
		normalizeStatement("postgresql", `DELETE FROM "orders" WHERE "id" = $1`),
	}
	m := matchDigests(stmts, digests)
	if m[0].digest == nil || m[0].digest.digest != "11" || m[1].digest == nil || m[1].digest.digest != "12" || m[2].digest != nil {
		t.Errorf("matches %+v %+v %+v", m[0], m[1], m[2])
	}
}

func TestPGStatementPanels(t *testing.T) {
	buckets := []smBucket{{startMs: 0, endMs: 60_000}, {startMs: 60_000, endMs: 120_000}}
	one := func(v float64) []*float64 { return []*float64{ptr(v), ptr(v)} }
	legs := map[string]map[string][]*float64{
		"calls": {"": one(60)}, "seconds": {"": one(3)}, "rows": {"": one(120)},
		"ioread": {"": one(0)}, "iowrite": {"": one(0)},
	}
	p := pgStatementPanels(pgExporterSource, timelineOps{buckets: buckets, legs: legs})
	if len(p) != 3 || p[0].Series[0].Values[0] == nil || *p[0].Series[0].Values[0] != 1 || *p[1].Series[0].Values[0] != 50 || *p[2].Series[0].Values[0] != 2 {
		t.Fatalf("panels %+v", p)
	}
	if len(p[1].Series) != 1 {
		t.Errorf("block I/O all zero (track_io_timing off) draws no line: %+v", p[1].Series)
	}
	legs["ioread"] = map[string][]*float64{"": one(0.6)}
	if p := pgStatementPanels(pgExporterSource, timelineOps{buckets: buckets, legs: legs}); len(p[1].Series) != 2 || *p[1].Series[1].Values[0] != 10 {
		t.Errorf("block I/O line: %+v", p[1].Series)
	}
	c := pgStatementPanels(cnpgSource, timelineOps{buckets: buckets, legs: legs})
	if len(c) != 4 || c[3].Key != "cache_hit" || len(c[1].Series) != 1 {
		t.Errorf("cnpg panels %+v", c)
	}
}
