package plugin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

var tieStatements = []string{
	"SELECT `id`, `total` FROM `orders` WHERE `customer_id` = ? ORDER BY `id` DESC",
	"UPDATE `orders` SET `status` = ? WHERE `id` = ? AND `status` = ?",
	"SELECT `sku`, `name`, `price` FROM `items` WHERE `id` IN (?)",
}

var tieDigestTexts = []string{
	"SELECT `id` , `total` FROM `orders` WHERE `customer_id` = ? ORDER BY `id` DESC",
	"UPDATE `orders` SET `status` = ? WHERE `id` = ? AND `status` = ?",
	"SELECT `sku` , `name` , `price` FROM `items` WHERE `id` IN (...)",
}

func digestSeries(m map[string]string, calls string) []queries.PromResult {
	out := make([]queries.PromResult, 0, len(tieDigestTexts))
	for i, text := range tieDigestTexts {
		out = append(out, promRes(calls, withLabels(m, "schema", "shop", "digest", fmt.Sprintf("d%d", i), "digest_text", text)))
	}
	return out
}

func TestBuildHostStatements(t *testing.T) {
	series := []tmSeries{
		{Labels: map[string]string{"resource.service.name": "checkout", "resource.service.namespace": "shop", "span.db.query.text": "SELECT id FROM orders WHERE id = 7"}, Value: 30},
		{Labels: map[string]string{"resource.service.name": "checkout", "resource.service.namespace": "shop", "span.db.query.text": "SELECT id FROM orders WHERE id = 8"}, Value: 50},
		{Labels: map[string]string{"resource.service.name": "billing", "resource.service.namespace": "shop", "span.db.statement": "SELECT id FROM orders WHERE id = 9"}, Value: 5},
		{Labels: map[string]string{"resource.service.name": "billing"}, Value: 5},
	}
	got := buildHostStatements(series, "mysql", "resource.service.name", "resource.service.namespace")
	if len(got) != 2 || got[0].service != "checkout" || got[0].count != 80 || got[0].raw != "SELECT id FROM orders WHERE id = 8" ||
		got[1].rawAttr != "span.db.statement" || got[0].statement != got[1].statement {
		t.Errorf("host statements: %+v", got)
	}
	if rows := statementsOfHost(got, "mysql"); len(rows) != 1 || rows[0].Count != 85 {
		t.Errorf("statements of host: %+v", rows)
	}
}

func TestTieFleet(t *testing.T) { //nolint:gocyclo // one scenario, many independent assertions
	f := discoverServers(parseExporterTargets(fleetTargetsFixture()))
	east, west := map[string]string{"cluster": "east"}, map[string]string{"cluster": "west"}
	stmts := make([]TopQuery, len(tieStatements))
	for i, s := range tieStatements {
		stmts[i] = TopQuery{Statement: s, DBSystem: "mysql", Count: 100}
	}
	var digestRes []queries.PromResult
	digestRes = append(digestRes, digestSeries(fxMySQLEastNew, "150")...)
	digests := digestsByServer(digestRes, f)
	pair := func(svc, addr, system string, topo map[string]string, ns string) *dbCallPair {
		return &dbCallPair{address: addr, system: system, topology: topo, k8sNs: ns, call: DBServiceCall{Service: svc, Namespace: "shop", Calls: 100}}
	}
	units := tieUnits([]*dbCallPair{
		pair("checkout", "orders-db.example.net", "mysql", east, "shop"),
		pair("billing", "orders-db.example.net", "mysql", east, "shop"),
		pair("checkout", "cache-redis-ha-haproxy", "redis", east, "shop"),
		pair("search", "cache-redis-ha-haproxy", "redis", east, ""),
		pair("checkout", "managed-cache.example.net", "redis", east, "shop"),
	})
	if len(units) != 4 {
		t.Fatalf("units: %d", len(units))
	}
	ties := tieFleet(units, f, map[string][]TopQuery{"orders-db.example.net": stmts}, digests)
	byKey := map[string]DBHostTie{}
	for _, ti := range ties {
		byKey[ti.Address+"|"+ti.Scope] = ti
	}
	mysql := byKey["orders-db.example.net|east"]
	if mysql.ServerID != "mysql~east~monitoring~mysql-exporter" || len(mysql.Services) != 2 || !strings.Contains(mysql.MatchedBy, "its callers'") {
		t.Errorf("mysql by statements: %+v", mysql)
	}
	redis := byKey["cache-redis-ha-haproxy|east, namespace shop"]
	if redis.ServerID != "redis~east~shop~cache-redis" || !strings.Contains(redis.MatchedBy, "cache-redis-ha-haproxy.shop") {
		t.Errorf("short name in the caller's namespace: %+v", redis)
	}
	// A tie names its server as the Databases page does; an untied host names none.
	if mysql.ServerName != "mysql-exporter" || redis.ServerName != "cache-redis" || byKey["managed-cache.example.net|east"].ServerName != "" {
		t.Errorf("server names: %q %q", mysql.ServerName, redis.ServerName)
	}
	// Without the caller's namespace a short name is not resolved.
	if un := byKey["cache-redis-ha-haproxy|east"]; un.ServerID != "" || un.Reason == "" {
		t.Errorf("short name without a namespace: %+v", un)
	}
	if managed := byKey["managed-cache.example.net|east"]; managed.ServerID != "" || !strings.Contains(managed.Reason, "none tied to this host") {
		t.Errorf("managed cache: %+v", managed)
	}

	// The same host name tied to two servers from two places is tied to neither.
	digestRes = append(digestRes, digestSeries(fxMySQLWest, "150")...)
	digests = digestsByServer(digestRes, f)
	units = tieUnits([]*dbCallPair{
		pair("checkout", "orders-db.example.net", "mysql", east, "shop"),
		pair("checkout-west", "orders-db.example.net", "mysql", west, "shop"),
	})
	for _, ti := range tieFleet(units, f, map[string][]TopQuery{"orders-db.example.net": stmts}, digests) {
		if ti.ServerID != "" || ti.ServerName != "" || !strings.Contains(ti.Reason, "2 different servers") {
			t.Errorf("conflicting ties: %+v", ti)
		}
	}
	svcs, hosts := serverServices(DBTiesResponse{Hosts: ties}, "mysql~east~monitoring~mysql-exporter")
	if len(svcs) != 2 || len(hosts) != 1 {
		t.Errorf("server services: %+v %+v", svcs, hosts)
	}
}

func TestResolvePlace(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	a.otelCfg.Labels.DeploymentEnv = "deployment_environment"
	places := a.runtimePlaces([]queries.PromResult{promRes("3", labelsOf("app", "checkout", "namespace", "shop", "cluster", "east"))})
	envs := a.parseEnvTopology([]queries.PromResult{promRes("1", labelsOf("cluster", "west", "deployment_environment", "prod-west"))})
	p := &dbCallPair{call: DBServiceCall{Service: "checkout", Namespace: "shop"}}
	resolvePlace(p, places, envs, "deployment_environment")
	if p.topology["cluster"] != "east" || p.k8sNs != "shop" {
		t.Errorf("runtime place: %+v", p)
	}
	q := &dbCallPair{call: DBServiceCall{Service: "worker", Namespace: "jobs", Environment: "prod-west"}}
	resolvePlace(q, places, envs, "deployment_environment")
	if q.topology["cluster"] != "west" || q.k8sNs != "" {
		t.Errorf("environment place: %+v", q)
	}
}

// The same service in two clusters calling a short host name: each cluster's calls are tied
// where they run, never summed into one tie in one place.
func TestTiesKeepAServiceInTwoClustersApart(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	a.otelCfg.Labels.DeploymentEnv = "deployment_environment"
	l, rl := a.otelCfg.Labels, a.otelCfg.Runtime.Labels
	pairsOf := func() []*dbCallPair {
		calls := func(env string) smSeries {
			return smSeries{labels: map[string]string{l.ServiceName: "checkout", l.ServiceNamespace: "shop", l.DeploymentEnv: env,
				l.ServerAddress: "cache-redis-ha-haproxy", l.DBSystem: "redis", l.StatusCode: "STATUS_CODE_UNSET"}, points: []smPoint{{0, 60000, 100}}}
		}
		latency := func(env, le string) smSeries {
			return smSeries{labels: map[string]string{l.ServiceName: "checkout", l.ServiceNamespace: "shop", l.DeploymentEnv: env,
				l.ServerAddress: "cache-redis-ha-haproxy", l.DBSystem: "redis", l.Le: le}, points: []smPoint{{0, 60000, 100}}}
		}
		return a.buildCallPairs(spanMetricsData{"dbCalls": {calls("east"), calls("west")},
			"dbLatency": {latency("east", "0.01"), latency("east", "+Inf")}}, 60, "s")
	}
	if pairs := pairsOf(); len(pairs) != 2 || pairs[0].call.Calls != 100 || pairs[0].call.P95Ms == 0 || pairs[1].call.P95Ms != 0 {
		t.Fatalf("one pair per environment, each with its own latency: %+v", pairs)
	}
	runtime := func(env, cluster string) queries.PromResult {
		m := labelsOf(rl.App, "checkout", rl.Namespace, "shop", "cluster", cluster)
		if env != "" {
			m[l.DeploymentEnv] = env
		}
		return promRes("3", m)
	}
	f := discoverServers(parseExporterTargets(fleetTargetsFixture()))
	for _, c := range []struct {
		name   string
		places []queries.PromResult
		envs   envTopology
	}{
		{"runtime metrics carry the environment", []queries.PromResult{runtime("east", "east"), runtime("west", "west")}, envTopology{}},
		{"where the environments run", []queries.PromResult{runtime("", "east"), runtime("", "west")}, a.parseEnvTopology([]queries.PromResult{
			promRes("5", labelsOf("cluster", "east", l.DeploymentEnv, "east")), promRes("5", labelsOf("cluster", "west", l.DeploymentEnv, "west"))})},
	} {
		pairs := pairsOf()
		places := a.runtimePlaces(c.places)
		for _, p := range pairs {
			resolvePlace(p, places, c.envs, l.DeploymentEnv)
		}
		byScope := map[string]DBHostTie{}
		for _, ti := range tieFleet(tieUnits(pairs), f, nil, nil) {
			byScope[ti.Scope] = ti
		}
		east, west := byScope["east, namespace shop"], byScope["west, namespace shop"]
		if len(byScope) != 2 || east.ServerID != "redis~east~shop~cache-redis" || len(east.Services) != 1 || east.Services[0].Environment != "east" ||
			west.ServerID != "" || len(west.Services) != 1 || west.Services[0].Environment != "west" {
			t.Errorf("%s: ties %+v", c.name, byScope)
		}
	}
}

func TestStatementServices(t *testing.T) {
	digests := []mysqlDigest{
		{schema: "shop", digest: "d0", text: tieDigestTexts[0], calls: 500},
		{schema: "shop", digest: "d1", text: tieDigestTexts[1], calls: 10},
	}
	stmts := map[string][]hostStatement{
		"orders-db.example.net": {
			{service: "checkout", namespace: "shop", statement: tieStatements[0], count: 200, raw: "SELECT id, total FROM orders WHERE customer_id = 1", rawAttr: "span.db.query.text"},
			{service: "billing", namespace: "shop", statement: tieStatements[0], count: 100, raw: "SELECT id, total FROM orders WHERE customer_id = 2", rawAttr: "span.db.query.text"},
			// The server ran this one far less often than the services sent it: not its digest.
			{service: "checkout", namespace: "shop", statement: tieStatements[1], count: 100},
			{service: "checkout", namespace: "shop", statement: "SELECT `a` FROM `b`", count: 5},
		},
	}
	got := statementServices(stmts, digests, func(svc, ns string) string { return `resource.service.name="` + svc + `"` })
	if got.Matched != 1 || got.Unmatched != 2 || len(got.Statements) != 1 {
		t.Fatalf("statement services: %+v", got)
	}
	s := got.Statements[0]
	if s.Digest != "d0" || len(s.Services) != 2 || s.Services[0].Service != "checkout" || s.Services[0].Calls != 200 ||
		!strings.Contains(s.Services[0].TraceQL, `span.server.address="orders-db.example.net"`) || !strings.Contains(s.Services[0].TraceQL, "span.db.query.text=~") {
		t.Errorf("services of d0: %+v", s)
	}
	// Two statements fitting one cut digest: neither gets it.
	cut := []mysqlDigest{{schema: "shop", digest: "x", text: "SELECT `id` , `total` FROM `orders` WHERE", calls: 1000},
		{schema: "shop", digest: "y", text: "SELECT `zz` , `total` FROM `orders` WHERE", calls: 1000}}
	amb := statementServices(map[string][]hostStatement{"h": {
		{service: "a", statement: "SELECT `id`, `total` FROM `orders` WHERE `customer_id` = ?", count: 1},
		{service: "b", statement: "SELECT `id`, `total` FROM `orders` WHERE `status` = ?", count: 1},
	}}, cut, func(svc, ns string) string { return "" })
	if amb.Matched != 0 || amb.Ambiguous != 2 {
		t.Errorf("ambiguous: %+v", amb)
	}
}

func TestBuildStatements(t *testing.T) {
	stat := func(digest, key, v string) queries.PromResult {
		return promRes(v, labelsOf("schema", "shop", "digest", digest, "stat", key))
	}
	res := []queries.PromResult{
		promRes("100", labelsOf("schema", "shop", "digest", "a", "digest_text", "SELECT * FROM `orders` WHERE `status` = ?", "stat", "text")),
		stat("a", "calls", "100"), stat("a", "seconds", "3"), stat("a", "examined", "500000"), stat("a", "sent", "100"),
		stat("a", "noindex", "100"), stat("a", "tmpdisk", "10"), stat("a", "errors", "2"),
		promRes("1000", labelsOf("schema", "shop", "digest", "b", "digest_text", "SELECT `id` FROM `items` WHERE `id` = ?", "stat", "text")),
		stat("b", "calls", "1000"), stat("b", "seconds", "1"), stat("b", "examined", "1000"), stat("b", "sent", "1000"),
	}
	got := buildStatements(res, 10)
	if got.Digests != 2 || got.TotalTimeMs != 4000 || len(got.Statements) != 2 {
		t.Fatalf("statements: %+v", got)
	}
	a := got.Statements[0]
	if a.Digest != "a" || a.TimeShare != 0.75 || a.RowsExaminedPerReturned != 5000 || a.AvgLatencyMs != 30 || len(a.Flags) < 3 {
		t.Errorf("statement a: %+v", a)
	}
	if b := got.Statements[1]; b.RowsExaminedPerReturned != 1 || len(b.Flags) != 0 {
		t.Errorf("statement b: %+v", b)
	}
}

func TestBuildTables(t *testing.T) {
	res := []queries.PromResult{
		promRes("30", labelsOf(dbStatLabel, "secs", "schema", "shop", "name", "orders")),
		promRes("10", labelsOf(dbStatLabel, "secs", "schema", "shop", "name", "items")),
		promRes("5000", labelsOf(dbStatLabel, "ops", "schema", "shop", "name", "orders", "operation", "fetch")),
		promRes("50", labelsOf(dbStatLabel, "ops", "schema", "shop", "name", "orders", "operation", "insert")),
		promRes("0", labelsOf(dbStatLabel, "unused", "schema", "shop", "name", "orders", "index", "idx_status")),
		promRes("0", labelsOf(dbStatLabel, "unused", "schema", "shop", "name", "archive", "index", "idx_created")),
		promRes("12", labelsOf(dbStatLabel, "indexes")),
	}
	got := buildTables(res, true)
	if len(got.Tables) != 2 || got.Tables[0].Table != "orders" || got.Tables[0].Share != 0.75 || got.Tables[0].Fetch != 5000 {
		t.Errorf("tables: %+v", got.Tables)
	}
	if got.UnusedTotal != 2 || got.UnusedIndexes[0].Index != "idx_status" || got.UnusedIndexes[0].TableIdle || !got.UnusedIndexes[1].TableIdle {
		t.Errorf("unused: %+v", got.UnusedIndexes)
	}
	if none := buildTables(res[:4], true); none.UnusedIndexes != nil || !strings.Contains(none.UnusedNote, "indexiowaits") {
		t.Errorf("no index data: %+v", none)
	}
	if short := buildTables(res, false); short.UnusedIndexes != nil {
		t.Errorf("a short window lists no unused index: %+v", short)
	}
	q := tablesQuery(`job="mysql-exporter"`, "86400s", true, true)
	if !strings.Contains(q, `index!~"NONE|PRIMARY"`) || !strings.Contains(q, `"apm_s", "ix"`) || !strings.Contains(q, "[86400s] anchored") {
		t.Errorf("tables query: %s", q)
	}
}

func TestQueryDBTies(t *testing.T) {
	from := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	to := from.Add(10 * time.Minute)
	plan := planSpanMetrics(from, to, true)
	var vals []queries.PromValue
	for ts := plan.first; !ts.After(plan.last); ts = ts.Add(plan.step) {
		vals = append(vals, queries.NewPromValue(float64(ts.Unix()), "60"))
	}
	call := func(svc, addr, system string) queries.PromResult {
		return queries.PromResult{Metric: labelsOf("apm_q", "dbCalls", "service", svc, "service_namespace", "shop", "deployment_environment", "prod",
			"server_address", addr, "db_system", system, "status_code", "STATUS_CODE_UNSET"), Values: vals}
	}
	var digests []queries.PromResult
	digests = append(digests, digestSeries(fxMySQLEastNew, "900")...)
	prom := mockPromServer(t, map[string][]queries.PromResult{
		`"apm_db"`:            fleetTargetsFixture(),
		`"apm_q", "dbCalls"`:  {call("checkout", "orders-db.example.net", "mysql"), call("checkout", "cache-redis-ha-haproxy", "redis")},
		"count by (app":       {promRes("5", labelsOf("app", "checkout", "namespace", "shop", "cluster", "east"))},
		"digest_text":         digests,
		"count by (cluster, ": {promRes("5", labelsOf("cluster", "east", "deployment_environment", "prod"))},
	})
	defer prom.Close()
	var tempoQueries []string
	tempo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("q")
		tempoQueries = append(tempoQueries, q)
		var series []string
		for i, s := range tieStatements {
			series = append(series, fmt.Sprintf(`{"labels":[{"key":"resource.service.name","value":{"stringValue":"checkout"}},{"key":"span.db.query.text","value":{"stringValue":%q}}],"value":%d}`, s, 100+i))
		}
		_, _ = fmt.Fprintf(w, `{"series":[%s]}`, strings.Join(series, ","))
	}))
	defer tempo.Close()
	a := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache()}
	a.otelCfg.Labels.ServiceName, a.otelCfg.Labels.ServiceNamespace, a.otelCfg.Labels.DeploymentEnv = "service", "service_namespace", "deployment_environment"
	ctx := withAuthContext(context.Background(), queries.NewPrometheusClient(prom.URL, ""))
	caps := defaultCaps()
	caps.SpanMetrics.Anchored = true
	api := &tempoAPI{base: tempo.URL, client: tempo.Client()}
	resp := a.queryDBTies(ctx, a.dbProm(ctx), api, caps, "prod", from, to, log.DefaultLogger)
	if len(resp.Incomplete) > 0 || len(resp.Hosts) != 2 {
		t.Fatalf("ties: %+v", resp)
	}
	byAddr := map[string]DBHostTie{}
	for _, h := range resp.Hosts {
		byAddr[h.Address] = h
	}
	if h := byAddr["orders-db.example.net"]; h.ServerID != "mysql~east~monitoring~mysql-exporter" || h.Services[0].Calls != 600 || h.Services[0].Rate != 1 {
		t.Errorf("mysql host: %+v", h)
	}
	if h := byAddr["cache-redis-ha-haproxy"]; h.ServerID != "redis~east~shop~cache-redis" {
		t.Errorf("redis host: %+v", h)
	}
	if len(tempoQueries) != 1 || !strings.Contains(tempoQueries[0], `span.server.address="orders-db.example.net"`) {
		t.Errorf("tempo queries: %v", tempoQueries)
	}
	// The settled hour's statements are kept: a second read asks Tempo nothing.
	tieFrom, tieTo := time.UnixMilli(resp.TieFrom), time.UnixMilli(resp.TieTo)
	if _, err := a.hostStatements(ctx, api, "orders-db.example.net", "mysql", tieFrom, tieTo); err != nil || len(tempoQueries) != 1 {
		t.Errorf("memoised statements: %v, %d queries", err, len(tempoQueries))
	}
}

func TestFormatDBTool(t *testing.T) {
	snap := fleetFixture()
	list := databasesResponse(snap, "")
	ties := DBTiesResponse{Hosts: []DBHostTie{
		{Address: "orders-db.example.net", System: "mysql", ServerID: "mysql~east~monitoring~mysql-exporter", Services: []DBServiceCall{{Service: "checkout", Calls: 10}}},
		{Address: "managed-cache.example.net", System: "redis", Reason: "No exporter carries its address."},
	}}
	from, to := snap.plan.from, snap.plan.to
	text := formatDBList(list, ties, from, to)
	for _, want := range []string{"Database servers", `mysql "mysql-exporter"`, "BUSY (warning)", "Used by: checkout (via orders-db.example.net)", "managed-cache.example.net (redis): No exporter"} {
		if !strings.Contains(text, want) {
			t.Errorf("list text lacks %q:\n%s", want, text)
		}
	}
	row, cands := resolveDBServer(list.Servers, "mysql-exporter")
	if row != nil || len(cands) != 2 {
		t.Errorf("a name of two servers: %v %v", row, cands)
	}
	row, _ = resolveDBServer(list.Servers, "mysql~east~monitoring~mysql-exporter")
	stmts := &DBStatementsResponse{Digests: 1, Statements: []DBStatementRow{{MySQLStatementStats: MySQLStatementStats{Statement: "SELECT ? FROM `orders`", Calls: 5,
		Flags: []StatementFlag{{Kind: "full_scan", Text: "Full scan / no index"}}}, TimeShare: 0.5}}}
	detail := formatDBServer(*row, DBServerDetailResponse{Found: true}, stmts, ties, from, to)
	for _, want := range []string{"Version 8.4.0", "Top statements by time", "50.0% of time", "[Full scan / no index]", "Used by: checkout"} {
		if !strings.Contains(detail, want) {
			t.Errorf("server text lacks %q:\n%s", want, detail)
		}
	}
}
