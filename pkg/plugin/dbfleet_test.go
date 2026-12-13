package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func labelsOf(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func withLabels(m map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for k, v := range labelsOf(kv...) {
		out[k] = v
	}
	return out
}

// Exporter targets as exporterTargetsQuery returns them.
var (
	fxMySQLEastOld = labelsOf("job", "mysql-exporter", "namespace", "monitoring", "cluster", "east", "pod", "mysql-exporter-5d8f7c9b4-abcde", "instance", "10.0.0.1:9104")
	fxMySQLEastNew = labelsOf("job", "mysql-exporter", "namespace", "monitoring", "cluster", "east", "pod", "mysql-exporter-5d8f7c9b4-fghij", "instance", "10.0.0.9:9104")
	fxMySQLWest    = labelsOf("job", "mysql-exporter", "namespace", "monitoring", "cluster", "west", "pod", "mysql-exporter-7c9d8b6f5-klmno", "instance", "10.1.0.1:9104")
	fxRedis0       = labelsOf("job", "cache-redis", "namespace", "shop", "cluster", "east", "pod", "cache-redis-ha-server-0", "instance", "10.0.0.2:9121", "service", "cache-redis-ha")
	fxRedis0Moved  = labelsOf("job", "cache-redis", "namespace", "shop", "cluster", "east", "pod", "cache-redis-ha-server-0", "instance", "10.0.0.12:9121", "service", "cache-redis-ha") // server-0 restarted on a new address
	fxRedis1       = labelsOf("job", "cache-redis", "namespace", "shop", "cluster", "east", "pod", "cache-redis-ha-server-1", "instance", "10.0.0.3:9121", "service", "cache-redis-ha")
	fxRedis2       = labelsOf("job", "cache-redis", "namespace", "shop", "cluster", "east", "pod", "cache-redis-ha-server-2", "instance", "10.0.0.4:9121", "service", "cache-redis-ha")
	fxProbeA       = labelsOf("job", "redis-probe", "namespace", "monitoring", "cluster", "east", "pod", "redis-probe-6b7c8d9f4-pqrst", "instance", "orders-cache.example.net:6379")
	fxProbeB       = labelsOf("job", "redis-probe", "namespace", "monitoring", "cluster", "east", "pod", "redis-probe-6b7c8d9f4-pqrst", "instance", "sessions-cache.example.net:6379")
	fxEdgeRedis    = labelsOf("job", "edge-redis", "cluster", "east", "instance", "10.2.0.1:9121")
	fxOrdersPG1    = labelsOf("job", "shop/orders-pg", "namespace", "shop", "cluster", "east", "cluster_name", "orders-pg", "pod", "orders-pg-1", "instance", "10.0.1.1:9187", "role", "primary")
	fxOrdersPG2    = labelsOf("job", "shop/orders-pg", "namespace", "shop", "cluster", "east", "cluster_name", "orders-pg", "pod", "orders-pg-2", "instance", "10.0.1.2:9187", "role", "replica")
	fxUsersEast    = labelsOf("namespace", "auth", "cluster", "east", "cluster_name", "users-pg", "pod", "users-pg-1", "instance", "10.0.2.1:9187")
	fxUsersWest    = labelsOf("namespace", "auth", "cluster", "west", "cluster_name", "users-pg", "pod", "users-pg-1", "instance", "10.1.2.1:9187")
	// No topology: the `cluster` label is the Postgres cluster's own name.
	fxLegacyA = labelsOf("namespace", "old", "cluster", "legacy-pg", "cluster_name", "legacy-pg", "pod", "legacy-pg-1", "instance", "10.3.0.1:9187")
	fxLegacyB = labelsOf("namespace", "old", "cluster", "legacy-pg", "cluster_name", "legacy-pg", "pod", "legacy-pg-1", "instance", "10.4.0.1:9187")
)

func fleetTargetsFixture() []queries.PromResult {
	tag := func(kind string, m map[string]string) queries.PromResult {
		return promRes("1", withLabels(m, "apm_db", kind))
	}
	return []queries.PromResult{
		tag("mysql", fxMySQLEastOld), tag("mysql", fxMySQLEastNew), tag("mysql", fxMySQLWest),
		tag("redis", fxRedis0), tag("redis", fxRedis0Moved), tag("redis", fxRedis1), tag("redis", fxRedis2),
		tag("redis_info", withLabels(fxRedis0, "role", "master")), tag("redis_info", withLabels(fxRedis1, "role", "slave")),
		tag("redis", fxProbeA), tag("redis", fxProbeB), tag("redis", fxEdgeRedis),
		tag("postgres", fxOrdersPG1), tag("postgres", fxOrdersPG2), tag("postgres", fxUsersEast), tag("postgres", fxUsersWest),
		tag("postgres", fxLegacyA), tag("postgres", fxLegacyB),
	}
}

func TestPodWorkload(t *testing.T) {
	for _, c := range []struct{ pod, workload, member string }{
		{"mysql-exporter-5d8f7c9b4-abcde", "mysql-exporter", "mysql-exporter"},
		{"cache-redis-ha-server-2", "cache-redis-ha-server", "cache-redis-ha-server-2"},
		{"node-agent-x7k2p", "node-agent", "node-agent"},
		{"standalone", "standalone", "standalone"},
	} {
		w, m := podWorkload(c.pod)
		if w != c.workload || m != c.member {
			t.Errorf("podWorkload(%q) = %q, %q", c.pod, w, m)
		}
	}
}

func TestPgScope(t *testing.T) {
	if l, v := pgScope(fxOrdersPG1); l != "cluster" || v != "east" {
		t.Errorf("real cluster label: %s=%s", l, v)
	}
	if l, v := pgScope(fxLegacyA); l != "" || v != "" {
		t.Errorf("CloudNativePG's own cluster label is not a topology: %s=%s", l, v)
	}
}

func TestDiscoverServers(t *testing.T) { //nolint:gocyclo // one fixture, many independent assertions
	f := discoverServers(parseExporterTargets(fleetTargetsFixture()))
	byID := map[string]*dbServer{}
	for _, s := range f.servers {
		byID[s.id] = s
	}
	want := []string{
		"mysql~east~monitoring~mysql-exporter", "mysql~west~monitoring~mysql-exporter",
		"redis~east~shop~cache-redis",
		"redis~east~monitoring~redis-probe-orders-cache.example.net:6379", "redis~east~monitoring~redis-probe-sessions-cache.example.net:6379",
		"redis~east~_~edge-redis-10.2.0.1:9121",
		"postgres~east~shop~orders-pg", "postgres~east~auth~users-pg", "postgres~west~auth~users-pg", "postgres~_~old~legacy-pg",
	}
	if len(f.servers) != len(want) {
		ids := make([]string, 0, len(f.servers))
		for _, s := range f.servers {
			ids = append(ids, s.id)
		}
		t.Fatalf("servers = %v", ids)
	}
	for _, id := range want {
		if byID[id] == nil {
			t.Errorf("missing server %s", id)
		}
	}
	// An exporter pod that restarted is the same member with two addresses.
	east := byID["mysql~east~monitoring~mysql-exporter"]
	if len(east.members) != 1 || east.members[0].name != "mysql-exporter" || len(east.members[0].instances) != 2 {
		t.Errorf("mysql east members: %+v", east.members)
	}
	if east.target.selector != `cluster="east", job="mysql-exporter", namespace="monitoring", instance=~"10\\.0\\.0\\.1:9104|10\\.0\\.0\\.9:9104"` {
		t.Errorf("selector: %s", east.target.selector)
	}
	// A replicated Redis: one server, one member per pod; a pod that came back on a new address
	// is still that member.
	if r := byID["redis~east~shop~cache-redis"]; len(r.members) != 3 || r.members[2].name != "cache-redis-ha-server-2" || len(r.members[0].instances) != 2 {
		t.Errorf("redis members: %+v", r.members)
	}
	// A multi-target exporter's targets are servers of their own.
	if s := byID["redis~east~monitoring~redis-probe-orders-cache.example.net:6379"]; s.target.labels["instance"] != "orders-cache.example.net:6379" {
		t.Errorf("multi-target labels: %+v", s.target.labels)
	}
	// Same-named CloudNativePG clusters in two Kubernetes clusters are two servers; without a
	// topology label the same pod on two addresses is ambiguous.
	if byID["postgres~east~auth~users-pg"].ambiguous || byID["postgres~west~auth~users-pg"].ambiguous {
		t.Error("users-pg is told apart by its cluster label")
	}
	if !byID["postgres~_~old~legacy-pg"].ambiguous {
		t.Error("legacy-pg must be ambiguous")
	}
	if s := byID["postgres~east~shop~orders-pg"]; !strings.Contains(s.target.selector, `cluster="east"`) ||
		s.target.upSelector != `namespace="shop", instance=~"10\\.0\\.1\\.1:9187|10\\.0\\.1\\.2:9187"` {
		t.Errorf("postgres selectors: %q %q", s.target.selector, s.target.upSelector)
	}
	// Series find their server and member; cnpg_collector_up (another cluster label) by pod and address.
	if s, m := f.locate("mysql", withLabels(fxMySQLEastNew, "apm_s", "queries")); s != east || m != "mysql-exporter" {
		t.Errorf("locate mysql: %v %q", s, m)
	}
	if s, m := f.locate("postgres", withLabels(fxOrdersPG2, "cluster", "orders-pg")); s == nil || s.id != "postgres~east~shop~orders-pg" || m != "orders-pg-2" {
		t.Errorf("locate postgres: %v %q", s, m)
	}
	// A service tab's tied target maps to its server.
	targets := parseExporterTargets(fleetTargetsFixture())
	for i := range targets {
		if targets[i].kind == "redis" && targets[i].labels["instance"] == "10.0.0.3:9121" {
			if id := f.serverIDOfTarget(&targets[i]); id != "redis~east~shop~cache-redis" {
				t.Errorf("server id of a redis replica target: %q", id)
			}
		}
	}
}

func TestServerIDsCollide(t *testing.T) {
	a := &dbServer{kind: "redis", scope: "east", namespace: "shop", name: "cache", discriminator: "cache-a"}
	b := &dbServer{kind: "redis", scope: "east", namespace: "shop", name: "cache", discriminator: "cache-b"}
	serverIDs([]*dbServer{a, b})
	if a.id != "redis~east~shop~cache~cache-a" || b.id != "redis~east~shop~cache~cache-b" {
		t.Errorf("ids: %s %s", a.id, b.id)
	}
	// The one that reports at the window's end keeps the name alone, wherever it comes.
	a.current = false
	b.current = true
	serverIDs([]*dbServer{a, b})
	if a.id != "redis~east~shop~cache~cache-a" || b.id != "redis~east~shop~cache" {
		t.Errorf("ids with a current server: %s %s", a.id, b.id)
	}
}

// A renamed exporter Deployment under the same job: the server that reports at the window's
// end keeps the id a short window gives it, the old one gets its workload appended.
func TestServerIDStableAcrossWindows(t *testing.T) {
	cur := labelsOf("job", "mysql-exporter", "namespace", "monitoring", "pod", "mysql-exporter-v2-6f7d8c9b5-xyzab", "instance", "10.0.0.7:9104")
	old := labelsOf("job", "mysql-exporter", "namespace", "monitoring", "pod", "mysql-exporter-5d8f7c9b4-abcde", "instance", "10.0.0.1:9104")
	id := "mysql~_~monitoring~mysql-exporter"
	short := fleetOf(tagged("mysql", cur), tagged("mysql"+nowSuffix, cur))
	long := fleetOf(tagged("mysql", old), tagged("mysql", cur), tagged("mysql"+nowSuffix, cur))
	if short[id] == nil || long[id] == nil || long[id].discriminator != "mysql-exporter-v2" {
		t.Fatalf("the current server's id: 1h %v, 7d %v", keysOf(short), keysOf(long))
	}
	if s := long[id+"~mysql-exporter"]; s == nil || s.current {
		t.Errorf("the old server: %v", keysOf(long))
	}
	// Neither reports at the window's end: both get their workload.
	gone := fleetOf(tagged("mysql", old), tagged("mysql", cur))
	if gone[id+"~mysql-exporter"] == nil || gone[id+"~mysql-exporter-v2"] == nil {
		t.Errorf("no current server: %v", keysOf(gone))
	}
}

// A CloudNativePG pod that restarted on a new address, in a store without topology labels, is
// one cluster: only same-named clusters in two Kubernetes clusters report on both addresses at
// the window's end.
func TestCNPGPodRestartIsNotAmbiguous(t *testing.T) {
	pod := func(kind, name, instance string) queries.PromResult {
		return tagged(kind, labelsOf("namespace", "shop", "cluster_name", "orders-pg", "pod", name, "instance", instance))
	}
	if q := exporterTargetsQuery("3600s"); !strings.Contains(q, `label_replace(cnpg_collector_collections_total, "apm_db", "postgres_now"`) {
		t.Errorf("the targets query does not read the pods at the window's end: %s", q)
	}
	window := []queries.PromResult{
		pod("postgres", "orders-pg-1", "10.0.1.1:9187"), pod("postgres", "orders-pg-1", "10.0.1.9:9187"), pod("postgres", "orders-pg-2", "10.0.1.2:9187"),
	}
	for _, c := range []struct {
		name      string
		now       []queries.PromResult
		ambiguous bool
	}{
		{"restarted", []queries.PromResult{pod("postgres_now", "orders-pg-1", "10.0.1.9:9187"), pod("postgres_now", "orders-pg-2", "10.0.1.2:9187")}, false},
		{"restarted pod gone", []queries.PromResult{pod("postgres_now", "orders-pg-2", "10.0.1.2:9187")}, false},
		{"two clusters", []queries.PromResult{pod("postgres_now", "orders-pg-1", "10.0.1.1:9187"), pod("postgres_now", "orders-pg-1", "10.0.1.9:9187")}, true},
		{"nothing reports now", nil, true},
	} {
		f := discoverServers(parseExporterTargets(append(append([]queries.PromResult{}, window...), c.now...)))
		if len(f.servers) != 1 || f.servers[0].ambiguous != c.ambiguous {
			t.Errorf("%s: servers %d, ambiguous %v, want %v", c.name, len(f.servers), len(f.servers) > 0 && f.servers[0].ambiguous, c.ambiguous)
		}
	}
}

// After a Redis failover in the window each instance has had both roles: the role at the
// window's end says which is the primary (the one a service's in-cluster name ties to).
func TestRedisRoleAtTheWindowsEnd(t *testing.T) {
	r0 := labelsOf("job", "cache", "namespace", "shop", "cluster", "east", "pod", "cache-0", "instance", "10.0.0.2:9121")
	r1 := labelsOf("job", "cache", "namespace", "shop", "cluster", "east", "pod", "cache-1", "instance", "10.0.0.3:9121")
	res := []queries.PromResult{tagged("redis", r0), tagged("redis", r1),
		tagged("redis_info", r0, "role", "master"), tagged("redis_info", r0, "role", "slave"),
		tagged("redis_info", r1, "role", "master"), tagged("redis_info", r1, "role", "slave"),
		tagged("redis_info_now", r0, "role", "slave"), tagged("redis_info_now", r1, "role", "master")}
	roles := func(res []queries.PromResult) map[string]string {
		out := map[string]string{}
		for _, t := range parseExporterTargets(res) {
			out[t.labels["instance"]] = t.role
		}
		return out
	}
	if got := roles(res); got["10.0.0.2:9121"] != "slave" || got["10.0.0.3:9121"] != "master" {
		t.Errorf("roles now: %v", got)
	}
	// Without the role now, two roles in the window name no primary.
	if got := roles(res[:6]); got["10.0.0.2:9121"] != "" || got["10.0.0.3:9121"] != "" {
		t.Errorf("roles in the window: %v", got)
	}
	if got := roles(res[:3]); got["10.0.0.2:9121"] != "master" {
		t.Errorf("one role in the window: %v", got)
	}
}

// Exporters outside Kubernetes (Docker Compose, a VM): no pod label, the instance is the
// exporter's own address, the database's address is on the target (and in pg_static).
var (
	fxComposePG    = labelsOf("job", "postgres-exporter", "namespace", "demo", "cluster", "eu-1", "instance", "postgres-exporter:9187", "db_address", "orders-db:5432")
	fxComposeRedis = labelsOf("job", "redis-exporter", "namespace", "demo", "cluster", "eu-1", "instance", "redis-exporter:9121", "db_address", "valkey-cart:6379")
)

// fleetOf discovers the servers of the given exporter series, by id.
func fleetOf(res ...queries.PromResult) map[string]*dbServer {
	byID := map[string]*dbServer{}
	for _, s := range discoverServers(parseExporterTargets(res)).servers {
		byID[s.id] = s
	}
	return byID
}

func tagged(kind string, m map[string]string, kv ...string) queries.PromResult {
	return promRes("1", withLabels(withLabels(m, kv...), "apm_db", kind))
}

// A server's title names the database, not the exporter twice: the job and the exporter's own
// address made "postgres-exporter postgres-exporter:9187". The ids stay what they were.
func TestServerTitles(t *testing.T) { //nolint:gocyclo // one fixture, many independent assertions
	if q := exporterTargetsQuery("3600s"); !strings.Contains(q, `last_over_time(pg_static[3600s]), "apm_db", "pg_info"`) {
		t.Errorf("the targets query does not read postgres_exporter's server label: %s", q)
	}
	byID := fleetOf(
		tagged(kindPGExporter, fxComposePG),
		tagged("pg_info", fxComposePG, "server", "orders-db:5432", "short_version", "17.8.0"),
		tagged("redis", fxComposeRedis),
		tagged("redis_info", fxComposeRedis, "role", "master"),
	)
	if s := byID["postgres~eu-1~demo~postgres-exporter-postgres-exporter:9187"]; s == nil || s.title != "orders-db:5432" {
		t.Errorf("postgres_exporter server: %+v (ids %v)", s, keysOf(byID))
	}
	if s := byID["redis~eu-1~demo~redis-exporter-redis-exporter:9121"]; s == nil || s.title != "valkey-cart:6379" {
		t.Errorf("redis_exporter server: %+v", s)
	}

	// Without an address label the exporter's own address adds nothing: the job alone.
	bare := func(m map[string]string) map[string]string {
		out := withLabels(m)
		delete(out, "db_address")
		return out
	}
	byID = fleetOf(tagged(kindPGExporter, bare(fxComposePG)), tagged("redis", bare(fxComposeRedis)))
	if s := byID["postgres~eu-1~demo~postgres-exporter-postgres-exporter:9187"]; s == nil || s.title != "postgres-exporter" {
		t.Errorf("bare postgres_exporter: %+v", s)
	}
	if s := byID["redis~eu-1~demo~redis-exporter-redis-exporter:9121"]; s == nil || s.title != "redis-exporter" {
		t.Errorf("bare redis_exporter: %+v", s)
	}
	// postgres_exporter's own server label is enough.
	byID = fleetOf(tagged(kindPGExporter, bare(fxComposePG)), tagged("pg_info", bare(fxComposePG), "server", "orders-db:5432"))
	if s := byID["postgres~eu-1~demo~postgres-exporter-postgres-exporter:9187"]; s == nil || s.title != "orders-db:5432" {
		t.Errorf("pg_static server: %+v", s)
	}
	// A sidecar's loopback address names no other place; an address on the exporter's own
	// port is the exporter's (a relabel that copied the scrape address).
	byID = fleetOf(tagged(kindPGExporter, bare(fxComposePG)), tagged("pg_info", bare(fxComposePG), "server", "127.0.0.1:5432"),
		tagged("redis", bare(fxComposeRedis), "address", "redis-exporter:9121"))
	if s := byID["postgres~eu-1~demo~postgres-exporter-postgres-exporter:9187"]; s == nil || s.title != "postgres-exporter" {
		t.Errorf("loopback server: %+v", s)
	}
	if s := byID["redis~eu-1~demo~redis-exporter-redis-exporter:9121"]; s == nil || s.title != "redis-exporter" {
		t.Errorf("exporter address label: %+v", s)
	}

	// The Kubernetes fixture: a job's workload keeps the job, a multi-target exporter's targets
	// are the databases' addresses, a pod-less target on the exporter's port its job.
	byID = fleetOf(fleetTargetsFixture()...)
	for id, want := range map[string]string{
		"mysql~east~monitoring~mysql-exporter":                              "mysql-exporter",
		"redis~east~shop~cache-redis":                                       "cache-redis",
		"redis~east~monitoring~redis-probe-orders-cache.example.net:6379":   "orders-cache.example.net:6379",
		"redis~east~monitoring~redis-probe-sessions-cache.example.net:6379": "sessions-cache.example.net:6379",
		"redis~east~_~edge-redis-10.2.0.1:9121":                             "edge-redis",
		"postgres~east~shop~orders-pg":                                      "orders-pg",
		"postgres~_~old~legacy-pg":                                          "legacy-pg",
	} {
		if s := byID[id]; s == nil || s.title != want {
			t.Errorf("%s: title %+v, want %q", id, s, want)
		}
	}

	// Two pod-less exporters of one job that would share the title keep their old names.
	byID = fleetOf(tagged("redis", fxEdgeRedis), tagged("redis", fxEdgeRedis, "instance", "10.2.0.2:9121"))
	if a, b := byID["redis~east~_~edge-redis-10.2.0.1:9121"], byID["redis~east~_~edge-redis-10.2.0.2:9121"]; a == nil || b == nil ||
		a.title != "edge-redis 10.2.0.1:9121" || b.title != "edge-redis 10.2.0.2:9121" {
		t.Errorf("colliding titles: %+v %+v", a, b)
	}
	// Members at different addresses are no one place: the job.
	byID = fleetOf(tagged("redis", fxRedis0, "address", "cache-0.cache:6379"), tagged("redis", fxRedis1, "address", "cache-1.cache:6379"))
	if s := byID["redis~east~shop~cache-redis"]; s == nil || s.title != "cache-redis" {
		t.Errorf("members at several addresses: %+v", s)
	}
}

// A StatefulSet exporter pod keeps its name across restarts: over a long window it has several
// addresses, one server with one title and the id of a short window.
func TestServerTitleMovedPod(t *testing.T) {
	hour := fleetOf(tagged("redis", fxRedis0Moved, "db_address", "cache-redis-ha:6379"))
	month := fleetOf(tagged("redis", fxRedis0, "db_address", "cache-redis-ha:6379"), tagged("redis", fxRedis0Moved, "db_address", "cache-redis-ha:6379"))
	if len(hour) != 1 || len(month) != 1 {
		t.Fatalf("servers: 1h %v, 30d %v", keysOf(hour), keysOf(month))
	}
	h, m := hour["redis~east~shop~cache-redis"], month["redis~east~shop~cache-redis"]
	if h == nil || m == nil || h.title != "cache-redis-ha:6379" || m.title != h.title {
		t.Errorf("1h %+v, 30d %+v", h, m)
	}
	if m != nil && (len(m.members) != 1 || len(m.members[0].instances) != 2) {
		t.Errorf("30d members: %+v", m.members)
	}
	// The database moved in the window: no one address, the job.
	moved := fleetOf(tagged("redis", fxRedis0, "db_address", "cache-old:6379"), tagged("redis", fxRedis0Moved, "db_address", "cache-new:6379"))
	if s := moved["redis~east~shop~cache-redis"]; s == nil || s.title != "cache-redis" {
		t.Errorf("moved database: %+v", s)
	}
}

func TestDBAddress(t *testing.T) {
	for in, want := range map[string]string{
		"valkey-cart":    "valkey-cart",
		"orders-db:5432": "orders-db:5432",
		"redis://:secret@cache.example.net:6379/0": "cache.example.net:6379",
		"rediss://cache.example.net:6380?tls=1":    "cache.example.net:6380",
		"localhost:6379":                           "",
		"127.0.0.1:5432":                           "",
		"[::1]:6379":                               "",
		"0.0.0.0:3306":                             "",
		"/var/run/postgresql:5432":                 "",
		"unix:///tmp/redis.sock":                   "",
		"":                                         "",
	} {
		if got := dbAddress(in); got != want {
			t.Errorf("dbAddress(%q) = %q, want %q", in, got, want)
		}
	}
	for _, c := range []struct {
		addrs []string
		want  string
	}{
		{nil, ""},
		{[]string{"orders-db"}, "orders-db"},
		{[]string{"orders-db", "orders-db:5432"}, "orders-db:5432"},
		{[]string{"orders-db:5432", "orders-db"}, "orders-db:5432"},
		{[]string{"orders-db:5432", "orders-db:5433"}, ""},
		{[]string{"orders-db:5432", "users-db:5432"}, ""},
	} {
		if got := oneAddress(c.addrs); got != c.want {
			t.Errorf("oneAddress(%v) = %q, want %q", c.addrs, got, c.want)
		}
	}
	for _, c := range []struct {
		kind, job, instance string
		multi               bool
		want                string
	}{
		{"redis", "redis-exporter", "redis-exporter:9121", false, "redis-exporter"},
		{"mysql", "mysql-exporter", "10.0.0.1:9104", false, "mysql-exporter"},
		{kindPGExporter, "pg", "pg:9500", false, "pg"},
		{"redis", "probe", "cache.example.net:6379", true, "cache.example.net:6379"},
		{"redis", "probe", "redis://cache.example.net:6379", false, "cache.example.net:6379"},
		{"redis", "probe", "cache.example.net:6379", false, "probe cache.example.net:6379"},
	} {
		if got := splitTitle(c.kind, c.job, c.instance, c.multi); got != c.want {
			t.Errorf("splitTitle(%s, %s, %s, %v) = %q, want %q", c.kind, c.job, c.instance, c.multi, got, c.want)
		}
	}
}

func keysOf(m map[string]*dbServer) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// fleetFixture is a snapshot of ten one-minute steps.
func fleetFixture() dbFleetSnapshot {
	from := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	plan := planSpanMetrics(from, from.Add(10*time.Minute), true)
	snap := dbFleetSnapshot{fleet: discoverServers(parseExporterTargets(fleetTargetsFixture())), plan: plan, window: map[string][]queries.PromResult{}}
	snap.buckets = plan.buckets()
	a := &App{otelCfg: otelconfig.Default()}
	a.otelCfg.Labels.DeploymentEnv = "deployment_environment"
	snap.envs = a.parseEnvTopology([]queries.PromResult{
		promRes("5", labelsOf("cluster", "east", "deployment_environment", "prod")),
		promRes("5", labelsOf("cluster", "west", "deployment_environment", "prod-a")),
		promRes("5", labelsOf("cluster", "west", "deployment_environment", "prod-b")),
	})
	w := func(m map[string]string, key, v string) queries.PromResult {
		return promRes(v, withLabels(m, dbStatLabel, key))
	}
	snap.window["mysql"] = []queries.PromResult{
		w(fxMySQLEastOld, "queries", "30000"), w(fxMySQLEastNew, "queries", "30000"),
		w(fxMySQLEastNew, "threads_running_avg", "14"), w(fxMySQLEastNew, "threads_running_max", "30"),
		w(fxMySQLEastNew, "connections_max", "700"), w(fxMySQLEastNew, "max_connections", "800"),
		w(fxMySQLEastNew, "stmt_secs", "30"), w(fxMySQLEastNew, "stmt_calls", "60000"),
		w(fxMySQLEastNew, "row_lock_waits", "20"), w(fxMySQLEastNew, "row_lock_time_ms", "8000"),
		// An idle replication channel on a writable server is not replication.
		w(fxMySQLEastNew, "replica_io", "0"), w(fxMySQLEastNew, "replica_sql", "0"), w(fxMySQLEastNew, "replica_io_max", "0"), w(fxMySQLEastNew, "read_only", "0"),
		w(fxMySQLEastNew, "up_min", "1"),
		promRes("1", withLabels(fxMySQLEastNew, dbStatLabel, "version", "version", "8.4.0")),
		w(fxMySQLWest, "replica_io", "0"), w(fxMySQLWest, "replica_sql", "1"), w(fxMySQLWest, "replica_io_max", "1"),
		w(fxMySQLWest, "queries", "600"), w(fxMySQLWest, "up_min", "0"),
	}
	snap.window["redis"] = []queries.PromResult{
		w(fxRedis0, "cpu", "0.8"), w(fxRedis0, "evicted", "5"), w(fxRedis0, "mem_used_max", "950"), w(fxRedis0, "mem_max", "1000"),
		w(fxRedis0, "clients_max", "10"), w(fxRedis0, "maxclients", "10000"), w(fxRedis1, "clients_max", "3"),
		w(fxRedis0, "cmd_secs_all", "0.6"), w(fxRedis0, "cmd_calls_all", "6000"), w(fxRedis0, "hits", "90"), w(fxRedis0, "misses", "10"),
	}
	snap.window["postgres"] = []queries.PromResult{
		w(fxOrdersPG1, "backends_max", "95"), w(fxOrdersPG1, "max_connections", "100"), w(fxOrdersPG1, "waiting_max", "2"),
		w(fxOrdersPG1, "deadlocks", "1"), w(fxOrdersPG1, "max_tx_s", "12"),
		w(withLabels(fxOrdersPG1, "cluster", "orders-pg"), "up_min", "1"),
	}
	snap.upNow = []queries.PromResult{
		w(fxMySQLEastNew, "up_now_mysql", "1"), w(fxMySQLWest, "up_now_mysql", "0"),
		w(fxRedis0, "up_now_redis", "1"), w(fxRedis1, "up_now_redis", "1"),
		w(withLabels(fxOrdersPG1, "cluster", "orders-pg"), "up_now_postgres", "1"), w(withLabels(fxOrdersPG2, "cluster", "orders-pg"), "up_now_postgres", "1"),
	}
	steps := func(n int, v func(i int) string) []queries.PromValue {
		out := make([]queries.PromValue, 0, n)
		for i := 0; i < n; i++ {
			if s := v(i); s != "" {
				out = append(out, queries.NewPromValue(float64(snap.buckets[i].endMs/1000), s))
			}
		}
		return out
	}
	n := len(snap.buckets)
	const1 := func(string) func(int) string { return func(int) string { return "1" } }
	r := func(m map[string]string, key string, vals []queries.PromValue) queries.PromResult {
		return queries.PromResult{Metric: withLabels(m, dbStatLabel, key), Values: vals}
	}
	snap.series = []queries.PromResult{
		r(fxMySQLEastOld, "mysql_tp", steps(n, func(i int) string {
			if i < 5 {
				return "6000"
			}
			return ""
		})),
		r(fxMySQLEastNew, "mysql_tp", steps(n, func(i int) string {
			if i >= 5 {
				return "6000"
			}
			return ""
		})),
		r(fxMySQLEastNew, "mysql_up", steps(n, const1(""))),
		r(fxMySQLWest, "mysql_up", steps(n, func(i int) string {
			if i == n-1 {
				return "0"
			}
			return "1"
		})),
		r(fxRedis0, "redis_tp", steps(n, func(int) string { return "600" })),
		r(fxRedis1, "redis_tp", steps(n, func(int) string { return "300" })),
		r(fxRedis2, "redis_tp", steps(n, func(int) string { return "300" })),
		r(withLabels(fxRedis0, "role", "master"), "redis_role", steps(n, const1(""))),
		r(withLabels(fxRedis1, "role", "slave"), "redis_role", steps(n, const1(""))),
		r(withLabels(fxRedis2, "role", "slave"), "redis_role", steps(n, const1(""))),
		r(fxRedis0, "redis_up", steps(n, const1(""))),
		r(fxRedis1, "redis_up", steps(n, const1(""))),
		// The third instance stopped reporting before the last step.
		r(fxRedis2, "redis_up", steps(n-2, const1(""))),
		r(withLabels(fxOrdersPG1, "cluster", "orders-pg"), "pg_up", steps(n, const1(""))),
		r(withLabels(fxOrdersPG2, "cluster", "orders-pg"), "pg_up", steps(n, const1(""))),
		r(fxOrdersPG1, "pg_tp", steps(n, func(int) string { return "120" })),
	}
	return snap
}

func rowByID(t *testing.T, rows []DBServerRow, id string) DBServerRow {
	t.Helper()
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no row %s", id)
	return DBServerRow{}
}

func stateSet(r DBServerRow) map[string]string {
	out := map[string]string{}
	for _, s := range r.States {
		out[s.Kind] = s.Severity
	}
	return out
}

func TestBuildFleetRows(t *testing.T) { //nolint:gocyclo // one fixture, many independent assertions
	snap := fleetFixture()
	rows, unknown := buildFleetRows(snap, "")
	if unknown != 0 || len(rows) != 10 {
		t.Fatalf("rows: %d, unknown %d", len(rows), unknown)
	}
	east := rowByID(t, rows, "mysql~east~monitoring~mysql-exporter")
	if east.Environment != "prod" || east.Version != "8.4.0" || !east.Up {
		t.Errorf("mysql east: %+v", east)
	}
	// A row's name is the server's title; its id keeps the exporter's job and address.
	if probe := rowByID(t, rows, "redis~east~monitoring~redis-probe-orders-cache.example.net:6379"); probe.Name != "orders-cache.example.net:6379" {
		t.Errorf("multi-target row name %q", probe.Name)
	}
	if edge := rowByID(t, rows, "redis~east~_~edge-redis-10.2.0.1:9121"); edge.Name != "edge-redis" {
		t.Errorf("pod-less row name %q", edge.Name)
	}
	if east.Throughput == nil || *east.Throughput != 100 || east.LatencyMs == nil || *east.LatencyMs != 0.5 {
		t.Errorf("mysql east figures: tp %v latency %v", east.Throughput, east.LatencyMs)
	}
	if east.ThroughputSeries[0] == nil || *east.ThroughputSeries[0] != 100 || *east.ThroughputSeries[9] != 100 {
		t.Errorf("throughput series across the exporter restart: %v", east.ThroughputSeries)
	}
	if st := stateSet(east); st["busy"] != "warning" || st["near-max-connections"] != "warning" || st["locks"] != "warning" || st["replication-stopped"] != "" {
		t.Errorf("mysql east states: %+v", east.States)
	}
	for _, s := range east.Stats {
		if s.Key == "replication" {
			t.Errorf("an idle channel on a writable server is not replication: %+v", s)
		}
	}
	west := rowByID(t, rows, "mysql~west~monitoring~mysql-exporter")
	if west.Environment != "" || west.Up {
		t.Errorf("mysql west: env %q up %v", west.Environment, west.Up)
	}
	if st := stateSet(west); st["down"] != "critical" || st["replication-stopped"] != "critical" {
		t.Errorf("mysql west states: %+v", west.States)
	}
	redis := rowByID(t, rows, "redis~east~shop~cache-redis")
	if redis.Throughput == nil || *redis.Throughput != 10 {
		t.Errorf("redis throughput counts the primary only: %v", redis.Throughput)
	}
	if st := stateSet(redis); st["busy"] != "warning" || st["evicting"] != "warning" || st["near-max-memory"] != "warning" || st["down"] != "warning" {
		t.Errorf("redis states: %+v", redis.States)
	}
	if redis.Members[0].Role != "primary" || redis.Members[1].Role != "replica" || redis.Members[2].Up {
		t.Errorf("redis members: %+v", redis.Members)
	}
	pg := rowByID(t, rows, "postgres~east~shop~orders-pg")
	if st := stateSet(pg); st["near-max-connections"] != "critical" || st["locks"] != "warning" {
		t.Errorf("postgres states: %+v", pg.States)
	}
	if pg.LatencyMs == nil || *pg.LatencyMs != 12000 || pg.Throughput == nil || *pg.Throughput != 2 || !pg.Up {
		t.Errorf("postgres figures: %+v", pg)
	}
	legacy := rowByID(t, rows, "postgres~_~old~legacy-pg")
	if !legacy.Ambiguous || legacy.Throughput != nil || len(legacy.Stats) != 0 || stateSet(legacy)["ambiguous"] != "info" {
		t.Errorf("an ambiguous server shows no numbers: %+v", legacy)
	}
	// Servers that need attention first.
	if rows[0].ID != "mysql~west~monitoring~mysql-exporter" {
		t.Errorf("first row: %s", rows[0].ID)
	}
	// An environment keeps its servers and the ones of unknown environment.
	filtered, unknown := buildFleetRows(snap, "prod-a")
	for _, r := range filtered {
		if r.Environment == "prod" {
			t.Errorf("a prod server under prod-a: %s", r.ID)
		}
	}
	if unknown == 0 || len(filtered) != unknown {
		t.Errorf("filtered %d, unknown %d", len(filtered), unknown)
	}
	b, _ := json.Marshal(databasesResponse(snap, ""))
	if strings.Contains(string(b), `"states":null`) || strings.Contains(string(b), `"members":null`) {
		t.Errorf("arrays must not be null: %s", b)
	}
}

// A window off the steps' boundaries: the plan drops its short head, while the window query
// counts over the whole window. The MySQL throughput divides that count by the seconds it
// covers, not by the steps'.
func TestFleetRowsMySQLThroughputOverTheWindowQuery(t *testing.T) {
	from := time.Date(2026, 1, 5, 10, 0, 40, 0, time.UTC)
	to := from.Add(5 * time.Minute)
	caps := queries.Capabilities{}
	caps.SpanMetrics.Anchored = true
	plan := dbFleetPlan(caps, from, to)
	snap := dbFleetSnapshot{fleet: discoverServers(parseExporterTargets(fleetTargetsFixture())), plan: plan,
		window: map[string][]queries.PromResult{}, windowSec: dbWindowSeconds(caps, from, to)}
	snap.buckets = plan.buckets()
	if secs := plan.coveredSeconds(); secs >= 300 {
		t.Fatalf("the plan covers %vs: the fixture needs a dropped head", secs)
	}
	// 1 query/s over the 300 s the window query reads.
	snap.window["mysql"] = []queries.PromResult{promRes("300", withLabels(fxMySQLEastNew, dbStatLabel, "queries"))}
	rows, _ := buildFleetRows(snap, "")
	r := rowByID(t, rows, "mysql~east~monitoring~mysql-exporter")
	if r.Throughput == nil || *r.Throughput != 1 {
		t.Errorf("throughput %v, want 1/s", r.Throughput)
	}
	for _, st := range r.Stats {
		if st.Key == "qps" && st.Value != 1 {
			t.Errorf("Queries stat %v, want 1/s", st.Value)
		}
	}
	// Without the window query's seconds, they are read from the plan's window.
	snap.windowSec = 0
	if rows, _ := buildFleetRows(snap, ""); *rowByID(t, rows, "mysql~east~monitoring~mysql-exporter").Throughput != 1 {
		t.Error("throughput from the plan's window")
	}
	// A long window is read in steps: its counts cover the steps and the partial ends kept (a
	// 30 s head is not).
	dayEnd := time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC)
	if long := dbWindowSeconds(caps, dayEnd.Add(-3*24*time.Hour-30*time.Second), dayEnd); long != 3*24*3600 {
		t.Errorf("stepped window seconds %v", long)
	}
}

// A Redis failover inside one step: both members report both roles in it. The step keeps its
// throughput (each member was the primary for part of it) instead of counting neither.
func TestFleetRowsRedisFailoverStep(t *testing.T) {
	from := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	plan := planSpanMetrics(from, from.Add(10*time.Minute), true)
	snap := dbFleetSnapshot{fleet: discoverServers(parseExporterTargets(fleetTargetsFixture())), plan: plan, window: map[string][]queries.PromResult{}}
	snap.buckets = plan.buckets()
	n := len(snap.buckets)
	const failover = 5
	pts := func(v string, keep func(i int) bool) []queries.PromValue {
		var out []queries.PromValue
		for i := 0; i < n; i++ {
			if keep(i) {
				out = append(out, queries.NewPromValue(float64(snap.buckets[i].endMs/1000), v))
			}
		}
		return out
	}
	all := func(int) bool { return true }
	r := func(m map[string]string, key string, vals []queries.PromValue) queries.PromResult {
		return queries.PromResult{Metric: withLabels(m, dbStatLabel, key), Values: vals}
	}
	// Range results come sorted by labels: role="master" before role="slave".
	snap.series = []queries.PromResult{
		r(fxRedis0, "redis_tp", pts("600", all)),
		r(fxRedis1, "redis_tp", pts("600", all)),
		r(withLabels(fxRedis0, "role", "master"), "redis_role", pts("1", func(i int) bool { return i <= failover })),
		r(withLabels(fxRedis0, "role", "slave"), "redis_role", pts("1", func(i int) bool { return i >= failover })),
		r(withLabels(fxRedis1, "role", "master"), "redis_role", pts("1", func(i int) bool { return i >= failover })),
		r(withLabels(fxRedis1, "role", "slave"), "redis_role", pts("1", func(i int) bool { return i <= failover })),
	}
	rows, _ := buildFleetRows(snap, "")
	row := rowByID(t, rows, "redis~east~shop~cache-redis")
	for i, v := range row.ThroughputSeries {
		want := 10.0
		if i == failover {
			want = 20
		}
		if v == nil || *v != want {
			t.Errorf("step %d: throughput %v, want %v", i, v, want)
		}
	}
	if row.Members[0].Role != "replica" || row.Members[1].Role != "primary" {
		t.Errorf("roles after the failover: %+v", row.Members)
	}
}

func TestMySQLReplicationStates(t *testing.T) {
	kinds := func(v map[string]float64) string {
		var out []string
		mysqlReplicationStates(v, func(kind, sev, _ string) { out = append(out, kind+":"+sev) })
		return strings.Join(out, ",")
	}
	if got := kinds(map[string]float64{"replica_io": 0, "replica_sql": 0, "replica_io_max": 0, "read_only": 1}); got != "replication-stopped:critical" {
		t.Errorf("read-only server whose replication never ran: %q", got)
	}
	if got := kinds(map[string]float64{"replica_io": 1, "replica_sql": 1, "replica_io_max": 1, "replica_lag_max": 90}); got != "replica-lagging:warning" {
		t.Errorf("lagging: %q", got)
	}
	if got := kinds(map[string]float64{}); got != "" {
		t.Errorf("no replication: %q", got)
	}
}

func TestDetailPanels(t *testing.T) {
	buckets := []smBucket{{0, 60_000}, {60_000, 120_000}}
	v := func(xs ...float64) []*float64 {
		out := make([]*float64, len(xs))
		for i := range xs {
			out[i] = ptr(xs[i])
		}
		return out
	}
	legs := map[string]map[string][]*float64{"cmd_calls": {}, "cmd_p99": {}}
	for i, c := range []string{"get", "set", "del", "incr", "expire", "hget", "hset", "mget", "sadd", "zadd"} {
		legs["cmd_calls"][c] = v(float64(600-i*60), float64(600-i*60))
		legs["cmd_p99"][c] = v(10, 20)
	}
	legs["hits"] = map[string][]*float64{"": v(90, 0)}
	legs["misses"] = map[string][]*float64{"": v(10, 0)}
	panels := buildDetailPanels("redis", timelineOps{buckets: buckets, legs: legs})
	cmds := panels[0]
	if len(cmds.Series) != 9 || cmds.Series[0].Name != "GET" || cmds.Series[8].Name != "other" || *cmds.Series[0].Values[0] != 10 {
		t.Errorf("commands panel: %+v", cmds.Series)
	}
	if lat := panels[1]; len(lat.Series) != 5 {
		t.Errorf("latency panel keeps the busiest five: %d", len(lat.Series))
	}
	if hit := panels[2].Series[0].Values; *hit[0] != 90 || hit[1] != nil {
		t.Errorf("hit ratio: %v", hit)
	}
	mysql := buildDetailPanels("mysql", timelineOps{buckets: buckets, legs: map[string]map[string][]*float64{
		"replica_io_max": {"": v(0, 0)},
		"bp_requests":    {"": v(1000, 0)}, "bp_reads": {"": v(10, 0)},
	}})
	for _, p := range mysql {
		if p.Key == "replication" {
			t.Error("no replication panel when no channel ran")
		}
		if p.Key == "buffer_pool" && *p.Series[0].Values[0] != 99 {
			t.Errorf("buffer pool hit ratio: %v", *p.Series[0].Values[0])
		}
	}
}

func TestRedisCommandsAndPostgresDatabases(t *testing.T) {
	w := map[string]map[string]float64{
		"cmd_calls": {"get": 6000, "set": 600}, "cmd_secs": {"get": 0.06, "set": 0.18}, "cmd_failed": {"set": 2},
		"db_keys": {"db0": 100, "db1": 5}, "db_expiring": {"db0": 50},
	}
	buckets := map[string][]promBucket{"get": {{le: 10, count: 3000}, {le: 50, count: 6000}, {le: math.Inf(1), count: 6000}}}
	cmds := redisCommands(w, buckets, 600)
	if len(cmds) != 2 || cmds[0].Command != "SET" || cmds[0].Share != 0.75 || cmds[1].AvgUs != 10 || cmds[1].Rate != 10 || cmds[1].P50Us != 10 || cmds[1].P99Us != 49.2 {
		t.Errorf("commands: %+v", cmds)
	}
	if ks := redisKeyspaces(w); len(ks) != 2 || ks[0].DB != "db0" || ks[0].Expiring != 50 {
		t.Errorf("keyspaces: %+v", ks)
	}
	dbs := postgresDatabases(map[string]map[string]float64{
		"db_size": {"orders": 2e9, "app": 1e6}, "commits": {"orders": 600, "": 0}, "rollbacks": {"orders": 6},
		"blks_hit": {"orders": 99, "": 40}, "blks_read": {"orders": 1},
	}, 60)
	if len(dbs) != 2 || dbs[0].Name != "orders" || dbs[0].Transactions != 10.1 || dbs[0].CacheHitPct != 99 {
		t.Errorf("databases: %+v", dbs)
	}
}

// fleetStore answers the list's and a server page's queries from the fixture.
func fleetStore(t *testing.T, snap dbFleetSnapshot) *httptest.Server {
	t.Helper()
	var detailRange []queries.PromResult
	for _, s := range snap.series {
		if s.Metric[dbStatLabel] == "mysql_tp" {
			m := withLabels(map[string]string{}, dbStatLabel, "queries")
			detailRange = append(detailRange, queries.PromResult{Metric: m, Values: s.Values})
		}
	}
	return mockPromServer(t, map[string][]queries.PromResult{
		`"apm_db"`:                              fleetTargetsFixture(),
		"mysql_global_status_threads_running{}": snap.window["mysql"],
		"redis_keyspace_hits_total{}":           snap.window["redis"],
		"cnpg_backends_waiting_total{}":         snap.window["postgres"],
		`"mysql_tp"`:                            snap.series,
		`"up_now_mysql"`:                        snap.upNow,
		"mysql_global_status_queries{cluster=":  detailRange,
	})
}

func TestHandleDatabases(t *testing.T) {
	snap := fleetFixture()
	srv := fleetStore(t, snap)
	defer srv.Close()
	caps := defaultCaps()
	caps.SpanMetrics.Anchored = true
	app := newTestApp(t, srv.URL, caps)
	get := func(path string, v any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s?from=%d&to=%d", path, snap.plan.from.Unix(), snap.plan.to.Unix()), nil)
		w := httptest.NewRecorder()
		mux := http.NewServeMux()
		app.registerRoutes(mux)
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
			t.Fatal(err)
		}
	}
	var list DatabasesResponse
	get("/databases", &list)
	if len(list.Incomplete) > 0 || len(list.Servers) != 10 || len(list.Times) != 10 || list.StepMs != 60_000 {
		t.Fatalf("list: %+v", list)
	}
	east := rowByID(t, list.Servers, "mysql~east~monitoring~mysql-exporter")
	if east.Throughput == nil || *east.Throughput != 100 {
		t.Errorf("east: %+v", east)
	}
	var d DBServerDetailResponse
	get("/databases/mysql~east~monitoring~mysql-exporter", &d)
	if !d.Found || d.Server == nil || d.Server.ID != east.ID || len(d.Timeline.Panels) == 0 {
		t.Fatalf("detail: %+v", d)
	}
	if qps := d.Timeline.Panels[0]; qps.Key != "qps" || len(qps.Series[0].Values) != 10 {
		t.Errorf("qps panel: %+v", qps)
	}
	var missing DBServerDetailResponse
	get("/databases/mysql~nowhere~x~y", &missing)
	if missing.Found || missing.Note == "" || missing.Timeline.Panels == nil {
		t.Errorf("missing: %+v", missing)
	}
}

// A server's statements, one statement and its tables are read from the environment's metrics
// datasource, and an answer for one environment is never served for another.
func TestDatabaseServerPartsReadTheEnvironmentsDatasource(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/datasources/proxy/uid/"), "/")
		mu.Lock()
		hits[uid]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer srv.Close()
	app := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache(), grafanaURL: srv.URL,
		settings: queries.PluginSettings{MetricsDataSource: queries.EnvAwareDataSource{UID: "dev",
			ByEnvironment: map[string]queries.DataSourceRef{"prod": {UID: "prod"}}}}}
	app.capCache = &cachedCapabilities{caps: defaultCaps(), fetchedAt: time.Now()}
	mux := http.NewServeMux()
	app.registerRoutes(mux)
	for i, path := range []string{"/databases/mysql~east~shop~orders/statements?", "/databases/mysql~east~shop~orders/tables?",
		"/databases/mysql~east~shop~orders/statement?schema=shop&digest=abcdef0123&"} {
		// A window of its own: the page-load memo shares one datasource's answers between parts.
		from := 1767607200 + int64(i)*7200
		for _, env := range []string{"prod", "dev"} {
			mu.Lock()
			before := hits[env]
			mu.Unlock()
			q := fmt.Sprintf("from=%d&to=%d", from, from+3600)
			if env == "prod" {
				q += "&environment=prod"
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path+q, nil))
			mu.Lock()
			after := hits[env]
			mu.Unlock()
			if w.Code != http.StatusOK || after == before {
				t.Errorf("%s (%s): status %d, the %s datasource was not asked", path, env, w.Code, env)
			}
		}
	}
}

func TestPlanSeriesCoversThePartialEnds(t *testing.T) {
	from := time.Date(2026, 1, 5, 10, 1, 0, 0, time.UTC)
	plan := planSpanMetrics(from, from.Add(2*time.Hour), true)
	if len(plan.parts) != 2 || plan.step != 2*time.Minute {
		t.Fatalf("plan: %+v", plan)
	}
	var vals []queries.PromValue
	for ts := plan.first; !ts.After(plan.last); ts = ts.Add(plan.step) {
		vals = append(vals, queries.NewPromValue(float64(ts.Unix()), "4"))
	}
	srv := mockPromServer(t, map[string][]queries.PromResult{
		`"apm_s", "x"`: {{Metric: labelsOf(dbStatLabel, "x"), Value: queries.NewPromValue(float64(plan.to.Unix()), "2"), Values: vals}},
	})
	defer srv.Close()
	ctx := withAuthContext(context.Background(), queries.NewPrometheusClient(srv.URL, ""))
	var (
		mu     sync.Mutex
		ranges []time.Duration
	)
	res, err := planSeries(ctx, queries.NewPrometheusClient(srv.URL, ""), func(rng time.Duration) string {
		mu.Lock()
		ranges = append(ranges, rng)
		mu.Unlock()
		return dbLegs([]statExpr{{"x", fmt.Sprintf("sum(increase(m[%ds]))", int(rng.Seconds()))}})
	}, plan)
	if err != nil {
		t.Fatal(err)
	}
	buckets := plan.buckets()
	legs := detailLegs(res, buckets)["x"][""]
	if len(legs) != len(buckets) || legs[0] == nil || *legs[0] != 2 || legs[1] == nil || *legs[1] != 4 || legs[len(legs)-1] == nil || *legs[len(legs)-1] != 2 {
		t.Errorf("head, whole steps and tail: %v %v %v", legs[0], legs[1], legs[len(legs)-1])
	}
	if len(ranges) != 3 {
		t.Errorf("one range query and one instant query per part: %v", ranges)
	}
}

// The statement drawer reads one digest, so its share of statement time is measured against
// the server's time over every digest, as the Top statements table's is.
func TestStatementTimeShareIsOfTheServersTime(t *testing.T) {
	q := statementTimeTotalQuery(`instance="db:9104"`, "3600s", true)
	if want := `sum(increase(mysql_perf_schema_events_statements_seconds_total{instance="db:9104", digest!=""}[3600s] anchored))`; q != want {
		t.Errorf("query:\n%s\nwant\n%s", q, want)
	}
	total := []queries.PromResult{{Metric: map[string]string{}, Value: queries.NewPromValue(1, "50")}}
	if got := statementTimeShare(950, total); got != 0.019 {
		t.Errorf("share = %v, want 0.019", got)
	}
	if got := statementTimeShare(950, nil); got != 0 {
		t.Errorf("unknown total: share = %v, want 0", got)
	}
}

func TestReduceWindow(t *testing.T) {
	buckets := []smBucket{{0, 60_000}, {60_000, 180_000}}
	pts := func(a, b string) []queries.PromValue {
		return []queries.PromValue{queries.NewPromValue(60, a), queries.NewPromValue(180, b)}
	}
	res := []queries.PromResult{
		{Metric: labelsOf(dbStatLabel, "queries"), Values: pts("10", "20")},
		{Metric: labelsOf(dbStatLabel, "threads_running_avg"), Values: pts("1", "4")},
		{Metric: labelsOf(dbStatLabel, "up_min"), Values: pts("1", "0")},
		{Metric: labelsOf(dbStatLabel, "uptime"), Values: pts("100", "220")},
		{Metric: labelsOf(dbStatLabel, "connections_max"), Values: pts("7", "5")},
		// A partial end's answer joins the range answer of the same series.
		{Metric: labelsOf(dbStatLabel, "queries"), Values: []queries.PromValue{queries.NewPromValue(200, "5")}},
	}
	got := map[string]float64{}
	for _, r := range reduceWindow(res, buckets, statReducer(dbStatLabel, dbReducer), time.Unix(200, 0)) {
		got[r.Metric[dbStatLabel]] = r.Value.Float()
	}
	want := map[string]float64{"queries": 35, "threads_running_avg": 3, "up_min": 0, "uptime": 220, "connections_max": 7}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func TestUnusedIndexes(t *testing.T) {
	buckets := []smBucket{{0, 86_400_000}, {86_400_000, 172_800_000}}
	ix := func(index string, vals ...string) queries.PromResult {
		var pts []queries.PromValue
		for i, v := range vals {
			if v != "" {
				pts = append(pts, queries.NewPromValue(float64(buckets[i].endMs/1000), v))
			}
		}
		return queries.PromResult{Metric: labelsOf(dbStatLabel, "ix", "schema", "shop", "name", "orders", "index", index), Values: pts}
	}
	out := unusedIndexes([]queries.PromResult{
		ix("idx_unused", "0", "0"),
		ix("idx_used", "0", "12"),
		ix("idx_new", "", "0"),  // created in the window
		ix("idx_gone", "0", ""), // dropped in the window
	}, buckets, time.Unix(172_800, 0))
	if len(out) != 2 || out[0].Metric["index"] != "idx_unused" || out[1].Metric[dbStatLabel] != "indexes" || out[1].Value.Float() != 3 {
		t.Errorf("unused: %+v", out)
	}
}

// envFailProm answers the exporter targets and, unless envErr, the environment topology.
type envFailProm struct{ envErr bool }

func (p envFailProm) InstantQuery(_ context.Context, q string, _ time.Time) ([]queries.PromResult, error) {
	switch {
	case strings.Contains(q, `"apm_db"`):
		return fleetTargetsFixture(), nil
	case strings.Contains(q, runtimeMetricNames):
		if p.envErr {
			return nil, fmt.Errorf("422: query exceeded max series limit")
		}
		return []queries.PromResult{
			promRes("5", labelsOf("cluster", "east", "deployment_environment", "prod")),
			promRes("5", labelsOf("cluster", "west", "deployment_environment", "prod-a")),
		}, nil
	}
	return nil, nil
}

func (p envFailProm) RangeQuery(context.Context, string, time.Time, time.Time, time.Duration) ([]queries.PromResult, error) {
	return nil, nil
}

// A failed environment query must not pass every environment's servers off as the one asked
// for: the list says it is incomplete, which also keeps it out of the cache.
func TestFleetSnapshotEnvironmentQueryFails(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	a.otelCfg.Labels.DeploymentEnv = "deployment_environment"
	to := time.Now().Add(-time.Minute)
	from := to.Add(-time.Hour)
	ok := databasesResponse(a.fleetSnapshot(context.Background(), envFailProm{}, defaultCaps(), from, to, log.DefaultLogger), "prod")
	if ok.uncacheable() {
		t.Fatalf("a full answer is cacheable: %v", ok.Incomplete)
	}
	failed := databasesResponse(a.fleetSnapshot(context.Background(), envFailProm{envErr: true}, defaultCaps(), from, to, log.DefaultLogger), "prod")
	if !failed.uncacheable() || !containsString(failed.Incomplete, "environments") {
		t.Errorf("a failed environment query must be reported: incomplete=%v", failed.Incomplete)
	}
}
