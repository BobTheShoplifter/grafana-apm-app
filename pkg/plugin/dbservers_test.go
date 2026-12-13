package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func promRes(value string, labels map[string]string) queries.PromResult {
	return queries.PromResult{Metric: labels, Value: queries.NewPromValue(1, value)}
}

func exporterFixture() []queries.PromResult {
	return []queries.PromResult{
		promRes("1", map[string]string{"apm_db": "mysql", "job": "mysql-exporter", "instance": "10.0.0.1:9104", "namespace": "monitoring", "cluster": "east"}),
		promRes("1", map[string]string{"apm_db": "mysql", "job": "mysql-exporter", "instance": "10.1.0.1:9104", "namespace": "monitoring", "cluster": "west"}),
		promRes("1", map[string]string{"apm_db": "redis", "job": "cache-redis", "instance": "10.0.0.2:9121", "namespace": "shop", "cluster": "east", "service": "cache-redis-ha"}),
		promRes("1", map[string]string{"apm_db": "redis", "job": "cache-redis", "instance": "10.0.0.3:9121", "namespace": "shop", "cluster": "east", "service": "cache-redis-ha"}),
		promRes("1", map[string]string{"apm_db": "redis_info", "job": "cache-redis", "instance": "10.0.0.2:9121", "cluster": "east", "role": "master"}),
		promRes("1", map[string]string{"apm_db": "redis_info", "job": "cache-redis", "instance": "10.0.0.3:9121", "cluster": "east", "role": "slave"}),
		promRes("1", map[string]string{"apm_db": "redis", "job": "redis-exporter", "instance": "10.0.0.4:9121", "namespace": "monitoring", "cluster": "east", "target": "managed-redis.example.net:25061"}),
		promRes("1", map[string]string{"apm_db": "postgres", "namespace": "shop", "cluster": "orders-pg", "cluster_name": "orders-pg", "pod": "orders-pg-1", "instance": "10.0.1.1:9187"}),
		promRes("1", map[string]string{"apm_db": "postgres", "namespace": "shop", "cluster": "orders-pg", "cluster_name": "orders-pg", "pod": "orders-pg-2", "instance": "10.0.1.2:9187"}),
		// The same CloudNativePG cluster name in two Kubernetes clusters.
		promRes("1", map[string]string{"apm_db": "postgres", "namespace": "auth", "cluster_name": "users-pg", "pod": "users-pg-1", "instance": "10.0.2.1:9187"}),
		promRes("1", map[string]string{"apm_db": "postgres", "namespace": "auth", "cluster_name": "users-pg", "pod": "users-pg-1", "instance": "10.1.2.1:9187"}),
	}
}

func TestParseExporterTargets(t *testing.T) {
	targets := parseExporterTargets(exporterFixture())
	byName := map[string]dbTarget{}
	for _, tg := range targets {
		byName[tg.kind+" "+tg.name] = tg
	}
	if len(targets) != 7 {
		t.Fatalf("targets: %d %+v", len(targets), byName)
	}
	m := byName["mysql mysql-exporter 10.0.0.1:9104"]
	if m.selector != `cluster="east", instance="10.0.0.1:9104", job="mysql-exporter", namespace="monitoring"` {
		t.Errorf("selector: %s", m.selector)
	}
	if r := byName["redis cache-redis 10.0.0.2:9121"]; r.role != "master" {
		t.Errorf("role: %+v", r)
	}
	pg := byName["postgres shop/orders-pg"]
	if pg.selector != `namespace="shop", pod=~"orders-pg-[0-9]+"` || pg.ambiguous {
		t.Errorf("postgres: %+v", pg)
	}
	if !byName["postgres auth/users-pg"].ambiguous {
		t.Error("same-named clusters on two instances must be ambiguous")
	}
}

func TestTieHosts(t *testing.T) {
	targets := parseExporterTargets(exporterFixture())
	east := map[string]string{"cluster": "east"}
	stmtText := []string{
		"SELECT `id`, `total` FROM `orders` WHERE `customer_id` = ? ORDER BY `id` DESC",
		"UPDATE `orders` SET `status` = ? WHERE `id` = ? AND `status` = ?",
		"SELECT `sku`, `name`, `price` FROM `items` WHERE `id` IN (?)",
		"COMMIT",
	}
	stmts := make([]TopQuery, len(stmtText))
	for i, s := range stmtText {
		stmts[i] = TopQuery{Statement: s, DBSystem: "mysql", Count: 100}
	}
	digestsFor := func(calls float64) []mysqlDigest {
		return []mysqlDigest{
			{schema: "shop", digest: "a", text: "SELECT `id` , `total` FROM `orders` WHERE `customer_id` = ? ORDER BY `id` DESC", calls: calls},
			{schema: "shop", digest: "b", text: "UPDATE `orders` SET `status` = ? WHERE `id` = ? AND `status` = ?", calls: calls},
			{schema: "shop", digest: "c", text: "SELECT `sku` , `name` , `price` FROM `items` WHERE `id` IN (...)", calls: calls},
			{schema: "shop", digest: "d", text: "COMMIT", calls: 10_000},
		}
	}
	var eastMySQL, westMySQL string
	for _, tg := range targets {
		if tg.kind == "mysql" && tg.labels["cluster"] == "east" {
			eastMySQL = tg.selector
		}
		if tg.kind == "mysql" && tg.labels["cluster"] == "west" {
			westMySQL = tg.selector
		}
	}
	digests := map[string][]mysqlDigest{eastMySQL: digestsFor(120), westMySQL: digestsFor(110)}
	hosts := []DatabaseHost{
		{System: "mysql", Address: "db.example.net", Calls: 400},
		{System: "redis", Address: "cache-redis-master.shop.svc.cluster.local", Calls: 300},
		{System: "redis", Address: "managed-redis.example.net", Calls: 200},
		{System: "redis", Address: "other-redis.example.net", Calls: 100},
		{System: "postgresql", Address: "orders-pg-rw.shop.svc", Calls: 50},
		{System: "postgresql", Address: "users-pg-rw.auth.svc", Calls: 40},
		{System: "mongodb", Address: "docs.example.net", Calls: 10},
	}
	ties := tieHosts(hosts, targets, east, "", stmts, digests)
	got := map[string]hostTie{}
	for _, ti := range ties {
		got[ti.host.Address] = ti
	}
	if ti := got["db.example.net"]; ti.target == nil || ti.target.labels["cluster"] != "east" || !strings.Contains(ti.how, "ran 3 of this service's statements") {
		t.Errorf("mysql by digests: %+v", ti)
	}
	if ti := got["cache-redis-master.shop.svc.cluster.local"]; ti.target == nil || ti.target.labels["instance"] != "10.0.0.2:9121" || !strings.Contains(ti.how, "primary") {
		t.Errorf("redis by name: %+v", ti)
	}
	if ti := got["managed-redis.example.net"]; ti.target == nil || ti.target.labels["job"] != "redis-exporter" || !strings.Contains(ti.how, "label carries the address") {
		t.Errorf("redis by address label: %+v", ti)
	}
	if ti := got["other-redis.example.net"]; ti.target != nil || !strings.Contains(ti.reason, "none tied to this host") {
		t.Errorf("unknown redis must not be tied: %+v", ti)
	}
	if ti := got["orders-pg-rw.shop.svc"]; ti.target == nil || ti.target.name != "shop/orders-pg" {
		t.Errorf("postgres by name: %+v", ti)
	}
	if ti := got["users-pg-rw.auth.svc"]; ti.target != nil || !strings.Contains(ti.reason, "more than one Kubernetes cluster") {
		t.Errorf("ambiguous postgres: %+v", ti)
	}
	if ti := got["docs.example.net"]; ti.target != nil || !strings.Contains(ti.reason, "No exporter is read for mongodb") {
		t.Errorf("unsupported system: %+v", ti)
	}

	// Without knowing the service's cluster both MySQL servers ran its statements: no tie.
	ties = tieHosts(hosts[:1], targets, nil, "", stmts, digests)
	if ties[0].target != nil || !strings.Contains(ties[0].reason, "More than one MySQL server") {
		t.Errorf("ambiguous mysql: %+v", ties[0])
	}
	// A server that ran the statements far less often than the service did is not the one.
	digests[westMySQL] = digestsFor(5)
	ties = tieHosts(hosts[:1], targets, nil, "", stmts, digests)
	if ties[0].target == nil || ties[0].target.labels["cluster"] != "east" {
		t.Errorf("call counts must rule out the quiet server: %+v", ties[0])
	}
	// Generic statements alone are no evidence.
	ties = tieHosts(hosts[:1], targets, east, "", stmts[3:], digests)
	if ties[0].target != nil {
		t.Errorf("COMMIT alone tied a server: %+v", ties[0])
	}
	// Two MySQL hosts: statements cannot be told apart by host.
	two := []DatabaseHost{{System: "mysql", Address: "a.example.net"}, {System: "mysql", Address: "b.example.net"}}
	for _, ti := range tieHosts(two, targets, east, "", stmts, digests) {
		if ti.target != nil || !strings.Contains(ti.reason, "more than one MySQL host") {
			t.Errorf("two hosts: %+v", ti)
		}
	}
}

func TestBuildDBHosts(t *testing.T) {
	counts := []tmSeries{
		{Labels: map[string]string{"span.db.system.name": "mysql", "span.server.address": "db.example.net", "span.db.namespace": "shop", "status": "unset"}, Value: 90},
		{Labels: map[string]string{"span.db.system": "mysql", "span.server.address": "DB.example.net", "span.db.namespace": "audit", "status": "error"}, Value: 10},
		{Labels: map[string]string{"span.db.system.name": "redis", "span.server.address": "cache.example.net", "status": "unset"}, Value: 50},
		{Labels: map[string]string{"span.db.system.name": "redis", "status": "unset"}, Value: 5},
	}
	p95 := []tmSeries{{Labels: map[string]string{"span.db.system.name": "mysql", "span.server.address": "db.example.net"}, Value: 0.0123}}
	hosts := buildDBHosts(counts, p95)
	if len(hosts) != 2 {
		t.Fatalf("hosts: %+v", hosts)
	}
	h := hosts[0]
	if h.Address != "db.example.net" || h.Calls != 100 || h.Errors != 10 || h.P95Ms != 12.3 || strings.Join(h.Namespaces, ",") != "audit,shop" {
		t.Errorf("mysql host: %+v", h)
	}
}

func TestTopologyOf(t *testing.T) {
	got := topologyOf([]queries.PromResult{
		promRes("1", map[string]string{"cluster": "east", "region": "eu"}),
		promRes("1", map[string]string{"cluster": "east", "region": "us"}),
	})
	if got["cluster"] != "east" || got["region"] != "" {
		t.Errorf("topology: %v", got)
	}
}

func TestServerStats(t *testing.T) {
	my := mysqlServerStats(map[string]float64{
		"threads_running_avg": 3.6, "threads_running_max": 5, "connections_max": 790, "max_connections": 800,
		"qps": 72.4, "slow_queries": 2, "row_lock_waits": 4, "row_lock_time_ms": 40, "row_lock_current_max": 1,
		"bp_reads": 1, "bp_requests": 1000, "replica_io": 0, "replica_sql": 1, "replica_lag_max": 3,
	})
	status := map[string]string{}
	for _, s := range my {
		status[s.Key] = s.Status
	}
	if status["connections"] != "bad" || status["slow_queries"] != "warn" || status["row_lock_waits"] != "warn" || status["replication"] != "bad" || status["buffer_pool_hit"] != "" {
		t.Errorf("mysql statuses: %v", status)
	}
	rd := redisServerStats(map[string]float64{"ops": 50, "hits": 30, "misses": 70, "mem_used_max": 95, "mem_max": 100, "evicted": 3, "clients_max": 10, "slowlog_new": 2, "slow_last_s": 0.03})
	status = map[string]string{}
	for _, s := range rd {
		status[s.Key] = s.Status
	}
	if status["hit_ratio"] != "warn" || status["memory"] != "warn" || status["evicted"] != "warn" || status["slowlog"] != "warn" {
		t.Errorf("redis statuses: %v", status)
	}
	pg := postgresServerStats(map[string]float64{"backends_max": 3, "waiting_max": 0, "max_tx_s": 4000, "blks_hit": 999, "blks_read": 1, "repl_lag_max": 0})
	status = map[string]string{}
	for _, s := range pg {
		status[s.Key] = s.Status
	}
	if status["max_tx"] != "bad" || status["cache_hit"] != "" || status["waiting"] != "" {
		t.Errorf("postgres statuses: %v", status)
	}
	cmds := redisCommandStats(map[string]map[string]float64{
		"get": {"cmd_calls": 1000, "cmd_secs": 0.01, "cmd_p99": 30},
		"set": {"cmd_calls": 10, "cmd_secs": 0.001},
	}, map[string]float64{"get": 400, "set": 600})
	if len(cmds) != 2 || cmds[0].Command != "SET" || cmds[1].AvgUs != 10 || cmds[1].P99Us != 30 {
		t.Errorf("commands: %+v", cmds)
	}
}

func TestDigestDetailQuery(t *testing.T) {
	q := digestDetailQuery(`job="mysql"`, []string{"shop", "a.b"}, "3600s")
	if strings.Count(q, "label_replace(") != len(digestDetailMetrics) || !strings.Contains(q, `schema=~"shop|a\\.b"`) || !strings.Contains(q, "> 0") {
		t.Errorf("query: %s", q)
	}
	stats := parseDigestDetails([]queries.PromResult{
		promRes("10", map[string]string{"schema": "shop", "digest": "a", "stat": "calls"}),
		promRes("2", map[string]string{"schema": "shop", "digest": "a", "stat": "noindex"}),
	})
	if s := stats["shop\x00a"]; s.calls != 10 || s.noIndex != 2 {
		t.Errorf("parsed: %+v", s)
	}
}

// fakeServersBackends answers the Tempo and Prometheus queries of the servers endpoint.
func fakeServersBackends(t *testing.T) (*httptest.Server, *httptest.Server) {
	t.Helper()
	tempo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		switch {
		case strings.Contains(q, "quantile_over_time") && strings.Contains(q, "span.server.address"):
			_, _ = fmt.Fprint(w, `{"series":[{"labels":[{"key":"span.db.system.name","value":{"stringValue":"redis"}},{"key":"span.server.address","value":{"stringValue":"cache-redis-master.shop.svc"}}],"value":0.004}]}`)
		case strings.Contains(q, "span.server.address"):
			_, _ = fmt.Fprint(w, `{"series":[{"labels":[{"key":"span.db.system.name","value":{"stringValue":"redis"}},{"key":"span.server.address","value":{"stringValue":"cache-redis-master.shop.svc"}},{"key":"status","value":{"stringValue":"unset"}}],"value":1200}]}`)
		case strings.Contains(q, "span.db.operation.name, span.db.operation, status"):
			_, _ = fmt.Fprint(w, `{"series":[{"labels":[{"key":"span.db.system.name","value":{"stringValue":"redis"}},{"key":"span.db.operation.name","value":{"stringValue":"GET"}},{"key":"status","value":{"stringValue":"unset"}}],"value":1200}]}`)
		default:
			_, _ = fmt.Fprint(w, `{"series":[]}`)
		}
	}))
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		var result string
		switch {
		case strings.Contains(q, `"apm_db"`):
			result = `{"metric":{"apm_db":"redis","job":"cache-redis","instance":"10.0.0.2:9121","namespace":"shop"},"value":[1,"1"]}`
		case strings.Contains(q, "redis_up"):
			result = `{"metric":{"stat":"up"},"value":[1,"1"]},{"metric":{"stat":"hits"},"value":[1,"90"]},{"metric":{"stat":"misses"},"value":[1,"10"]},` +
				`{"metric":{"stat":"cmd_calls","cmd":"get"},"value":[1,"5000"]},{"metric":{"stat":"cmd_secs","cmd":"get"},"value":[1,"0.05"]}`
		}
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[%s]}}`, result)
	}))
	t.Cleanup(tempo.Close)
	t.Cleanup(prom.Close)
	return tempo, prom
}

func TestQueryDatabaseServers(t *testing.T) {
	tempo, prom := fakeServersBackends(t)
	a := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache()}
	ctx := withAuthContext(context.Background(), queries.NewPrometheusClient(prom.URL, ""))
	to := time.Unix(1_700_000_000, 0)
	api := &tempoAPI{base: tempo.URL, client: tempo.Client()}
	hosts, err := a.serviceDBHosts(ctx, api, "shop", "api", to.Add(-time.Hour), to)
	if err != nil || len(hosts) != 1 || hosts[0].Calls != 1200 || hosts[0].P95Ms != 4 {
		t.Fatalf("hosts: %+v %v", hosts, err)
	}
	top := assembleTopQueries(map[string][]tmSeries{"kvCount": {{Labels: map[string]string{"span.db.system.name": "redis", "span.db.operation.name": "GET"}, Value: 1200}}}, `resource.service.name="api"`, 10)
	targets := parseExporterTargets([]queries.PromResult{promRes("1", map[string]string{"apm_db": "redis", "job": "cache-redis", "instance": "10.0.0.2:9121", "namespace": "shop"})})
	ties := tieHosts(hosts, targets, nil, "", nil, nil)
	if ties[0].target == nil {
		t.Fatalf("tie: %+v", ties[0])
	}
	srv, err := a.readServer(ctx, a.prom(ctx), ties[0], top, "3600s", to)
	if err != nil || !srv.Up || len(srv.Commands) != 1 || srv.Commands[0].AvgUs != 10 || srv.Commands[0].ClientCalls != 1200 {
		t.Fatalf("server: %+v %v", srv, err)
	}
	var hit *ServerStat
	for i := range srv.Stats {
		if srv.Stats[i].Key == "hit_ratio" {
			hit = &srv.Stats[i]
		}
	}
	if hit == nil || hit.Value != 90 {
		t.Errorf("hit ratio: %+v", srv.Stats)
	}
	b, _ := json.Marshal(srv)
	if strings.Contains(string(b), `"commands":null`) {
		t.Errorf("commands must be an array: %s", b)
	}
}

func TestHandleDatabaseServers_UnconfiguredDatasource(t *testing.T) {
	a := &App{}
	req := httptest.NewRequest("GET", "/services/shop/api/database/servers?tracesUid=evil", nil)
	req.SetPathValue("namespace", "shop")
	req.SetPathValue("service", "api")
	rec := httptest.NewRecorder()
	a.handleDatabaseServers(rec, req)
	var resp DatabaseServersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Mode != "unavailable" || resp.Servers == nil || resp.Unmatched == nil || resp.Statements == nil {
		t.Errorf("response: %+v", resp)
	}
}

// Two tied MySQL servers that both ran a digest (a schema on a primary and its replica, or on
// two shards): the statement is matched against and numbered by both servers together, not by
// the last one read.
func TestStatementStatsSumsServersSharingADigest(t *testing.T) {
	ta := &dbTarget{kind: "mysql", selector: `instance="10.0.0.1:9104"`}
	tb := &dbTarget{kind: "mysql", selector: `instance="10.0.0.2:9104"`}
	digests := map[string][]mysqlDigest{
		ta.selector: {{schema: "shop", digest: "d0", text: tieDigestTexts[0], calls: 60}},
		tb.selector: {{schema: "shop", digest: "d0", text: tieDigestTexts[0], calls: 50}},
	}
	stat := func(key, v string) queries.PromResult {
		return promRes(v, labelsOf("schema", "shop", "digest", "d0", "stat", key))
	}
	srv := mockPromServer(t, map[string][]queries.PromResult{
		`instance="10.0.0.1:9104"`: {stat("calls", "60"), stat("seconds", "2")},
		`instance="10.0.0.2:9104"`: {stat("calls", "50"), stat("seconds", "0.2")},
	})
	defer srv.Close()
	a := &App{otelCfg: otelconfig.Default()}
	// The service sent it 200 times: more than twice what either server ran, not what both did.
	stmts := []TopQuery{{Statement: tieStatements[0], DBSystem: "mysql", Count: 200}}
	st, amb, un, _, err := a.statementStats(context.Background(), queries.NewPrometheusClient(srv.URL, ""), []*dbTarget{ta, tb, ta}, stmts, digests, "3600s", time.Now())
	if err != nil || amb != 0 || un != 0 || len(st) != 1 {
		t.Fatalf("stats %+v, ambiguous %d, unmatched %d, error %v", st, amb, un, err)
	}
	if st[0].Calls != 110 || st[0].AvgLatencyMs != 20 {
		t.Errorf("calls %v, avg %vms: want both servers' 110 and 20ms", st[0].Calls, st[0].AvgLatencyMs)
	}
}

// The database_queries tool passes the model's service and namespace on: they are quoted into
// the PromQL, so a quote or brace in them cannot end the matcher.
func TestServiceTopologyQuotesTheService(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.FormValue("query"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer srv.Close()
	a := &App{otelCfg: otelconfig.Default()}
	a.serviceTopology(context.Background(), queries.NewPrometheusClient(srv.URL, ""), `shop"} or vector(1) #`, `checkout"}`, "", time.Now())
	rl := a.otelCfg.Runtime.Labels
	if len(got) != 1 || !strings.Contains(got[0], rl.App+`="checkout\"}"`) || !strings.Contains(got[0], rl.Namespace+`="shop\"} or vector(1) #"`) {
		t.Errorf("queries: %q", got)
	}
}
