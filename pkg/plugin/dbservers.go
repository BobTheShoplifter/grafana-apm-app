package plugin

import (
	"context"
	"encoding/json"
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

// Database servers — the databases' own numbers next to the app's (issue #119).
//
// The app's side comes from its database client spans (TraceQL metrics: calls, errors and p95
// per host). The database's side comes from the exporters already scraped into the metrics
// store: mysqld_exporter (mysql_*), redis_exporter (redis_*), CloudNativePG (cnpg_*) and
// postgres_exporter (pg_*).
//
// A server is shown only when it can be tied to a host the service calls, and the response says
// how it was tied. The rules, strongest first:
//
//  1. Address: a label of the exporter's target carries the address the app connects to (a
//     scrape config can add one), so the tie is exact.
//  2. In-cluster name: the app connects to a Kubernetes service name (<name>.<namespace>.svc…)
//     and an exporter target in that namespace is named after it (job, service, or the
//     CloudNativePG cluster).
//  3. MySQL statements: the server ran this service's statements — their digest texts match and
//     the server ran each at least about as often as the service did — and no other server in
//     reach did. Servers in another cluster than the service (a cluster label on both sides) are
//     out of reach.
//
// Anything else is listed as not tied, with the reason: a server that may be another one is
// never shown as the service's.

const (
	// minDigestMatches is how many of the service's statements a MySQL server must have run to be
	// tied by rule 3 (fewer when the service has fewer statements).
	minDigestMatches = 3
	// digestCallsFloor: a server must have run a statement at least this share of the times the
	// service did (the server's count is an extrapolated increase, the service's exact).
	digestCallsFloor = 0.5
	// minEvidenceTokens is how long a statement must be (in tokens) to count as evidence that a
	// server ran this service's queries.
	minEvidenceTokens = 8
	// maxDigestDetails caps the digests whose detailed counters are read.
	maxDigestDetails = 60
)

// dbTopologyLabels name where a series comes from: on both the service's own metrics and an
// exporter's, a different value means another cluster.
var dbTopologyLabels = []string{"cluster", "k8s_cluster_name", "k8s_cluster", "region"}

// DatabaseHost is a database host the service calls: the app's side of it.
type DatabaseHost struct {
	System  string `json:"system"`
	Address string `json:"address"`
	// Namespaces are the databases or schemas the spans name (db.namespace).
	Namespaces []string `json:"namespaces,omitempty"`
	Calls      float64  `json:"calls"`
	Errors     float64  `json:"errors"`
	P95Ms      float64  `json:"p95Ms"`
	// Reason says why no server could be tied to the host (unmatched hosts only).
	Reason string `json:"reason,omitempty"`
}

// DatabaseServer is a database server tied to one of the service's hosts.
type DatabaseServer struct {
	Host DatabaseHost `json:"host"`
	// Kind is mysql, redis or postgres; Target names the exporter's target (job and instance, or
	// namespace and CloudNativePG cluster); MatchedBy says how it was tied to the host.
	Kind      string            `json:"kind"`
	Target    string            `json:"target"`
	Labels    map[string]string `json:"labels"`
	MatchedBy string            `json:"matchedBy"`
	Up        bool              `json:"up"`
	Stats     []ServerStat      `json:"stats"`
	// Commands are a Redis server's numbers for the commands this service sends.
	Commands []RedisCommandStat `json:"commands,omitempty"`
	// ServerID is the server's id on the Databases page (/databases/{id}).
	ServerID string `json:"serverId,omitempty"`
}

// ServerStat is one number of a server over the window.
type ServerStat struct {
	Key   string  `json:"key"`
	Label string  `json:"label"`
	Value float64 `json:"value"`
	// Unit: count, percent (0..100), ms, s, bytes, ops (per second), or text when Text is set.
	Unit string `json:"unit"`
	Text string `json:"text,omitempty"`
	// Status is "", "warn" or "bad".
	Status string `json:"status,omitempty"`
	Help   string `json:"help,omitempty"`
}

// RedisCommandStat is a Redis server's numbers for one command this service sends.
type RedisCommandStat struct {
	Command string `json:"command"`
	// Calls on the server from every client; ClientCalls from this service.
	Calls       float64 `json:"calls"`
	ClientCalls float64 `json:"clientCalls"`
	AvgUs       float64 `json:"avgUs"`
	P99Us       float64 `json:"p99Us,omitempty"`
	Failed      float64 `json:"failed,omitempty"`
}

// DatabaseServersResponse is the /database/servers payload.
type DatabaseServersResponse struct {
	// Mode is "ok", or "unavailable" when neither traces nor metrics answered.
	Mode      string           `json:"mode"`
	Servers   []DatabaseServer `json:"servers"`
	Unmatched []DatabaseHost   `json:"unmatched"`
	// Statements are the MySQL server's numbers for the service's statements matched to exactly
	// one digest. AmbiguousStatements matched more than one, UnmatchedStatements none.
	Statements          []MySQLStatementStats `json:"statements"`
	AmbiguousStatements int                   `json:"ambiguousStatements"`
	UnmatchedStatements int                   `json:"unmatchedStatements"`
	// DigestTextLimit is where the exporter cuts digest texts (0 when nothing looks cut).
	DigestTextLimit int      `json:"digestTextLimit,omitempty"`
	WindowSeconds   int      `json:"windowSeconds"`
	Note            string   `json:"note,omitempty"`
	Incomplete      []string `json:"incomplete,omitempty"`
}

func (r DatabaseServersResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

func emptyDatabaseServers(note string) DatabaseServersResponse {
	return DatabaseServersResponse{Mode: "unavailable", Servers: []DatabaseServer{}, Unmatched: []DatabaseHost{},
		Statements: []MySQLStatementStats{}, Note: note}
}

// handleDatabaseServers serves the database servers the service talks to.
// GET /services/{namespace}/{service}/database/servers?from=&to=&tracesUid=&environment=
func (a *App) handleDatabaseServers(w http.ResponseWriter, req *http.Request) {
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
		writeJSON(w, emptyDatabaseServers("traces datasource not configured"))
		return
	}
	env := parseEnvironment(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("dbservers", orgID, roundedUnix(from), roundedUnix(to), namespace, service, tracesUID, env)
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying database servers failed", func(ctx context.Context) (any, error) {
		return a.queryDatabaseServers(ctx, headers, tracesUID, namespace, service, env, from, to), nil
	})
}

// topQueriesCacheKey is the response-cache key of /database/queries, shared with the servers
// endpoint so both read one TraceQL answer.
func topQueriesCacheKey(orgID, namespace, service, tracesUID string, from, to time.Time) string {
	return cacheKey("dbqueries", orgID, roundedUnix(from), roundedUnix(to), namespace, service, tracesUID)
}

// cachedTopQueries is /database/queries' answer, from the cache or computed (and cached).
func (a *App) cachedTopQueries(ctx context.Context, headers http.Header, tracesUID, namespace, service string, from, to time.Time) TopQueriesResponse {
	ck := topQueriesCacheKey(headers.Get("X-Grafana-Org-Id"), namespace, service, tracesUID, from, to)
	data, err := a.respCache.getOrCompute(ctx, ck, func(ctx context.Context) (any, error) {
		return a.topQueriesAnswer(ctx, headers, tracesUID, namespace, service, from, to), nil
	})
	var r TopQueriesResponse
	if err != nil || json.Unmarshal(data, &r) != nil {
		return TopQueriesResponse{Mode: "unavailable"}
	}
	return r
}

func (a *App) topQueriesAnswer(ctx context.Context, headers http.Header, tracesUID, namespace, service string, from, to time.Time) TopQueriesResponse {
	api := a.newTempoAPI(ctx, headers, tracesUID)
	if api == nil {
		return TopQueriesResponse{Mode: "unavailable", Queries: []TopQuery{}, Note: "traces datasource not configured"}
	}
	return a.queryTopDatabaseQueries(ctx, api, namespace, service, from, to)
}

// dbTarget is one exporter target: a database server as its exporter sees it.
type dbTarget struct {
	kind string // mysql, redis, postgres (CloudNativePG) or kindPGExporter
	// labels identify it (job, instance and topology; namespace and cluster name for
	// CloudNativePG), selector is them as PromQL matchers.
	labels   map[string]string
	selector string
	name     string
	// raw are the label sets of its series, for the address rule.
	raw []map[string]string
	// role is a Redis instance's replication role; ambiguous marks a CloudNativePG cluster whose
	// name appears in more than one Kubernetes cluster.
	role      string
	ambiguous bool
	// current: the target reports at the window's end (MySQL, Redis and postgres_exporter).
	current bool
	// upSelector selects a CloudNativePG cluster's cnpg_collector_* series (by address).
	upSelector string
	// serverAddrs are the addresses postgres_exporter reads its database at (pg_static's server
	// label), for the server's title.
	serverAddrs []string
}

// dbKind is the exporter family read for a db.system value, "" when none is.
func dbKind(system string) string {
	switch strings.ToLower(system) {
	case "mysql", "mariadb":
		return "mysql"
	case "redis", "valkey", "keydb", "dragonfly":
		return "redis"
	case "postgresql", "postgres":
		return "postgres"
	}
	return ""
}

var dbKindNames = map[string]string{"mysql": "MySQL", "redis": "Redis", "postgres": "PostgreSQL", kindPGExporter: "PostgreSQL"}

// queryDatabaseServers ties the service's hosts to exporter targets and reads their numbers.
func (a *App) queryDatabaseServers(ctx context.Context, headers http.Header, tracesUID, namespace, service, env string, from, to time.Time) DatabaseServersResponse {
	top := func() TopQueriesResponse {
		return a.cachedTopQueries(ctx, headers, tracesUID, namespace, service, from, to)
	}
	return a.databaseServers(ctx, a.newTempoAPI(ctx, headers, tracesUID), a.prom(ctx), top, namespace, service, env, from, to)
}

// databaseServers ties the hosts to servers and reads their numbers. top returns the service's
// statements (Top queries).
func (a *App) databaseServers(ctx context.Context, api *tempoAPI, prom *queries.PrometheusClient, topQueries func() TopQueriesResponse, namespace, service, env string, from, to time.Time) DatabaseServersResponse {
	logger := log.DefaultLogger.With("handler", "database-servers", "service", sanitizeLogValue(service))
	resp := emptyDatabaseServers("")
	resp.WindowSeconds = int(to.Sub(from).Seconds())
	if api == nil || prom == nil {
		resp.Note = "traces or metrics datasource not configured"
		return resp
	}
	window := promWindow(from, to)

	var (
		wg               sync.WaitGroup
		hosts            []DatabaseHost
		hostsErr         error
		top              TopQueriesResponse
		targets          []dbTarget
		targetsErr       error
		topology         map[string]string
		k8sNs            string
		mysqlDigestsRaw  []queries.PromResult
		mysqlDigestsErr  error
		mysqlDigestsDone = make(chan struct{})
	)
	wg.Add(4)
	go func() {
		defer wg.Done()
		hosts, hostsErr = a.serviceDBHosts(ctx, api, namespace, service, from, to)
	}()
	go func() {
		defer wg.Done()
		top = topQueries()
	}()
	go func() {
		defer wg.Done()
		var res []queries.PromResult
		res, targetsErr = prom.InstantQuery(ctx, exporterTargetsQuery(window), to)
		targets = parseExporterTargets(res)
	}()
	go func() {
		defer wg.Done()
		topology, k8sNs = a.serviceTopology(ctx, prom, namespace, service, env, to)
	}()
	// The digests are read alongside: a MySQL server is tied by them, and the statements need them.
	go func() {
		defer close(mysqlDigestsDone)
		mysqlDigestsRaw, mysqlDigestsErr = prom.InstantQuery(ctx, mysqlDigestCallsQuery(window), to)
	}()
	wg.Wait()
	<-mysqlDigestsDone

	if hostsErr != nil {
		logger.Warn("database hosts query failed", "error", hostsErr)
		resp.Note = "Tempo did not answer which databases the service calls; try a shorter range."
		return resp
	}
	resp.Mode = "ok"
	if targetsErr != nil {
		logger.Warn("exporter targets query failed", "error", targetsErr)
		resp.Incomplete = append(resp.Incomplete, "database exporters")
	}
	digestsByTarget := map[string][]mysqlDigest{}
	if mysqlDigestsErr != nil {
		// Without the digests a MySQL host reads as "no server ran this service's statements".
		logger.Warn("mysql digests query failed", "error", mysqlDigestsErr)
		resp.Incomplete = append(resp.Incomplete, "MySQL digests")
	} else {
		digestsByTarget = groupDigests(mysqlDigestsRaw, targets)
	}

	stmts := sqlStatementsOf(top, "mysql", "mariadb")
	ties := tieHosts(hosts, targets, topology, k8sNs, stmts, digestsByTarget)
	fleet := discoverServers(targets)
	for _, t := range ties {
		if t.target == nil {
			h := t.host
			h.Reason = t.reason
			resp.Unmatched = append(resp.Unmatched, h)
		}
	}

	// The servers' numbers and the statements' digest counters, in parallel.
	var mu sync.Mutex
	var swg sync.WaitGroup
	var tiedMySQL []*dbTarget
	for i := range ties {
		t := ties[i]
		if t.target == nil {
			continue
		}
		if t.target.kind == "mysql" {
			tiedMySQL = append(tiedMySQL, t.target)
		}
		swg.Add(1)
		go func() {
			defer swg.Done()
			srv, err := a.readServer(ctx, prom, t, top, window, to)
			srv.ServerID = fleet.serverIDOfTarget(t.target)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				logger.Warn("server stats query failed", "target", t.target.name, "error", err)
				resp.Incomplete = append(resp.Incomplete, "numbers of "+t.target.name)
			}
			resp.Servers = append(resp.Servers, srv)
		}()
	}
	swg.Add(1)
	go func() {
		defer swg.Done()
		st, amb, un, limit, err := a.statementStats(ctx, prom, tiedMySQL, stmts, digestsByTarget, window, to)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			logger.Warn("digest stats query failed", "error", err)
			resp.Incomplete = append(resp.Incomplete, "statement numbers")
		}
		resp.Statements = st
		resp.AmbiguousStatements, resp.UnmatchedStatements, resp.DigestTextLimit = amb, un, limit
	}()
	swg.Wait()
	sort.Slice(resp.Servers, func(i, j int) bool { return resp.Servers[i].Host.Calls > resp.Servers[j].Host.Calls })
	sort.Slice(resp.Unmatched, func(i, j int) bool { return resp.Unmatched[i].Calls > resp.Unmatched[j].Calls })
	return resp
}

// promWindow is the range of a window for a PromQL range selector, in whole seconds.
func promWindow(from, to time.Time) string {
	return strconv.Itoa(promWindowSeconds(from, to)) + "s"
}

// promWindowSeconds is promWindow's length: the window in whole seconds, at least a minute.
func promWindowSeconds(from, to time.Time) int {
	return int(math.Max(60, math.Round(to.Sub(from).Seconds())))
}

// promStr quotes a label value for a PromQL matcher.
func promStr(s string) string { return strconv.Quote(s) }

// ---------------------------------------------------------------------------
// The app's side
// ---------------------------------------------------------------------------

// serviceDBHosts are the database hosts the service calls, with calls, errors and p95 from
// every client span (TraceQL metrics).
func (a *App) serviceDBHosts(ctx context.Context, api *tempoAPI, namespace, service string, from, to time.Time) ([]DatabaseHost, error) {
	sel := "{" + a.serviceSelectors(namespace, service).svc + ` && span:kind=client && (span.db.system.name != nil || span.db.system != nil)}`
	var (
		wg               sync.WaitGroup
		counts, p95s     []tmSeries
		countErr, p95Err error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		counts, countErr = api.metricsInstant(ctx, sel+` | count_over_time() by (span.db.system.name, span.db.system, span.server.address, span.db.namespace, status)`, from, to)
	}()
	go func() {
		defer wg.Done()
		p95s, p95Err = api.metricsInstant(ctx, sel+` | quantile_over_time(span:duration, .95) by (span.db.system.name, span.db.system, span.server.address)`, from, to)
	}()
	wg.Wait()
	if countErr != nil {
		return nil, countErr
	}
	if p95Err != nil {
		p95s = nil
	}
	return buildDBHosts(counts, p95s), nil
}

// buildDBHosts joins the per-host series, busiest first. Pure, for tests.
func buildDBHosts(counts, p95s []tmSeries) []DatabaseHost {
	key := func(l map[string]string) (string, string) {
		return strings.ToLower(firstNonEmpty(l["span.db.system.name"], l["span.db.system"])), strings.ToLower(l["span.server.address"])
	}
	byKey := map[string]*DatabaseHost{}
	var order []string
	for _, s := range counts {
		system, addr := key(s.Labels)
		if system == "" || addr == "" {
			continue
		}
		k := system + "\x00" + addr
		h, ok := byKey[k]
		if !ok {
			h = &DatabaseHost{System: system, Address: addr}
			byKey[k] = h
			order = append(order, k)
		}
		v := finite(s.Value)
		h.Calls += v
		if s.Labels["status"] == "error" {
			h.Errors += v
		}
		if ns := s.Labels["span.db.namespace"]; ns != "" && !containsString(h.Namespaces, ns) {
			h.Namespaces = append(h.Namespaces, ns)
		}
	}
	for _, s := range p95s {
		system, addr := key(s.Labels)
		if h, ok := byKey[system+"\x00"+addr]; ok {
			h.P95Ms = roundTo(math.Max(h.P95Ms, finite(s.Value)*1000), 2)
		}
	}
	out := make([]DatabaseHost, 0, len(order))
	for _, k := range order {
		h := byKey[k]
		h.Calls, h.Errors = math.Round(h.Calls), math.Round(h.Errors)
		sort.Strings(h.Namespaces)
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Calls != out[j].Calls {
			return out[i].Calls > out[j].Calls
		}
		return out[i].Address < out[j].Address
	})
	return out
}

// serviceTopology is where the service runs, from its own runtime metrics' topology labels,
// and the Kubernetes namespace its pods run in ("" when not one). Without runtime metrics, the
// topology is where its environment runs when that is one place (the services that do export
// runtime metrics say where); empty when unknown.
//
// service and namespace may come from the Investigate model (the database_queries tool): they
// are quoted as PromQL strings, never pasted in.
func (a *App) serviceTopology(ctx context.Context, prom *queries.PrometheusClient, namespace, service, env string, at time.Time) (map[string]string, string) {
	rl := a.otelCfg.Runtime.Labels
	filter := rl.App + "=" + promStr(service)
	if namespace != "" {
		filter += ", " + rl.Namespace + "=" + promStr(namespace)
	}
	if m := envMatcher(a.otelCfg.Labels.DeploymentEnv, env); m != "" {
		filter += ", " + m
	}
	nsLabel := a.otelCfg.Runtime.Labels.Namespace
	q := fmt.Sprintf(`count by (%s, %s) ({%s, __name__=~"%s"})`, strings.Join(dbTopologyLabels, ", "), nsLabel, filter, runtimeMetricNames)
	res, err := prom.InstantQuery(ctx, q, at)
	if err != nil {
		return nil, ""
	}
	if len(res) > 0 {
		k8sNs := ""
		for _, r := range res {
			if v := r.Metric[nsLabel]; v != "" && (k8sNs == "" || k8sNs == v) {
				k8sNs = v
			} else if v != "" {
				k8sNs = "\x00"
			}
		}
		if k8sNs == "\x00" {
			k8sNs = ""
		}
		return topologyOf(res), k8sNs
	}
	if env == "" || strings.Contains(env, ",") {
		return nil, ""
	}
	q = fmt.Sprintf(`count by (%s) ({%s, __name__=~"%s"})`, strings.Join(dbTopologyLabels, ", "), envMatcher(a.otelCfg.Labels.DeploymentEnv, env), runtimeMetricNames)
	if res, err = prom.InstantQuery(ctx, q, at); err != nil {
		return nil, ""
	}
	return topologyOf(res), ""
}

// topologyOf keeps the topology labels that have one value across the results. Pure.
func topologyOf(res []queries.PromResult) map[string]string {
	out := map[string]string{}
	multi := map[string]bool{}
	for _, r := range res {
		for _, l := range dbTopologyLabels {
			v := r.Metric[l]
			if v == "" {
				continue
			}
			if cur, ok := out[l]; ok && cur != v {
				multi[l] = true
			}
			out[l] = v
		}
	}
	for l := range multi {
		delete(out, l)
	}
	return out
}

// sqlStatementsOf are the Top queries statements of the given systems, with their calls.
func sqlStatementsOf(top TopQueriesResponse, systems ...string) []TopQuery {
	var out []TopQuery
	for _, q := range top.Queries {
		for _, s := range systems {
			if strings.EqualFold(q.DBSystem, s) && q.Statement != "" {
				out = append(out, q)
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Exporter targets
// ---------------------------------------------------------------------------

// exporterTargetsQuery lists every exporter target seen in the window, tagged by family.
// CloudNativePG pods are found by cnpg_collector_collections_total: cnpg_collector_up carries
// CloudNativePG's own `cluster` label (the Postgres cluster's name), which hides the Kubernetes
// cluster the other series carry. The legs tagged <family>_now are what reports at the window's
// end (an instant selector): which targets are current, each Redis instance's role now, and
// which CloudNativePG pods run on which address now.
func exporterTargetsQuery(window string) string {
	return fmt.Sprintf(`label_replace(last_over_time(mysql_up[%[1]s]), "apm_db", "mysql", "", "")`+
		` or label_replace(last_over_time(redis_up[%[1]s]), "apm_db", "redis", "", "")`+
		` or label_replace(last_over_time(redis_instance_info[%[1]s]), "apm_db", "redis_info", "", "")`+
		` or label_replace(last_over_time(cnpg_collector_collections_total[%[1]s]), "apm_db", "postgres", "", "")`+
		` or label_replace(last_over_time(pg_up[%[1]s]), "apm_db", "`+kindPGExporter+`", "", "")`+
		` or label_replace(last_over_time(pg_static[%[1]s]), "apm_db", "pg_info", "", "")`+
		` or label_replace(mysql_up, "apm_db", "mysql`+nowSuffix+`", "", "")`+
		` or label_replace(redis_up, "apm_db", "redis`+nowSuffix+`", "", "")`+
		` or label_replace(pg_up, "apm_db", "`+kindPGExporter+nowSuffix+`", "", "")`+
		` or label_replace(redis_instance_info, "apm_db", "redis_info`+nowSuffix+`", "", "")`+
		` or label_replace(cnpg_collector_collections_total, "apm_db", "postgres`+nowSuffix+`", "", "")`, window)
}

// nowSuffix tags the exporter targets query's legs read at the window's end.
const nowSuffix = "_now"

// pgTargetKey is the CloudNativePG target a series belongs to: its namespace, cluster name and
// topology. ok is false for a series that names no cluster.
func pgTargetKey(m map[string]string) (key, ns, name, scopeLabel, scope string, ok bool) {
	ns, name = m["namespace"], m["cluster_name"]
	if name == "" {
		if mm := rePodOrdinal.FindStringSubmatch(m["pod"]); mm != nil {
			name = mm[1]
		}
	}
	if ns == "" || name == "" {
		return "", "", "", "", "", false
	}
	scopeLabel, scope = pgScope(m)
	return "postgres\x00" + ns + "\x00" + name + "\x00" + scopeLabel + "=" + scope, ns, name, scopeLabel, scope, true
}

// addDistinct appends v to the list at m[k] unless it is empty or there already.
func addDistinct(m map[string][]string, k, v string) {
	if v != "" && !containsString(m[k], v) {
		m[k] = append(m[k], v)
	}
}

// oneOf is the single value of a list, "" for none or several.
func oneOf(vals []string) string {
	if len(vals) == 1 {
		return vals[0]
	}
	return ""
}

var (
	rePodOrdinal   = regexp.MustCompile(`^(.+)-\d+$`)
	reRedisCommand = regexp.MustCompile(`^[a-z][a-z0-9._-]*$`)
)

// addPGNow notes the instance a CloudNativePG pod reports on at the window's end, by target.
func addPGNow(pgNow map[string]map[string][]string, m map[string]string) {
	k, _, _, _, _, ok := pgTargetKey(m)
	if !ok || m["pod"] == "" {
		return
	}
	if pgNow[k] == nil {
		pgNow[k] = map[string][]string{}
	}
	addDistinct(pgNow[k], m["pod"], m["instance"])
}

// parseExporterTargets groups the series into targets. MySQL and Redis targets are one per job
// and instance (and topology); a CloudNativePG target is one cluster (its pods) in a namespace.
// Pure, for tests.
func parseExporterTargets(res []queries.PromResult) []dbTarget {
	byKey := map[string]*dbTarget{}
	var order []string
	// A Redis instance's roles in the window and at its end (a failover leaves two).
	roles, rolesNow := map[string][]string{}, map[string][]string{}
	current := map[string]bool{}
	pgServers := map[string][]string{}
	type pgPod struct{ pod, instance string }
	pgPods := map[string][]pgPod{}
	// The instances each CloudNativePG pod reports on at the window's end, by target.
	pgNow := map[string]map[string][]string{}
	for _, r := range res {
		m := r.Metric
		kind := m["apm_db"]
		switch kind {
		case "redis_info":
			addDistinct(roles, m["job"]+"\x00"+m["instance"]+"\x00"+topoKey(m), m["role"])
			continue
		case "redis_info" + nowSuffix:
			addDistinct(rolesNow, m["job"]+"\x00"+m["instance"]+"\x00"+topoKey(m), m["role"])
			continue
		case "mysql" + nowSuffix, "redis" + nowSuffix, kindPGExporter + nowSuffix:
			current[strings.TrimSuffix(kind, nowSuffix)+"\x00"+m["job"]+"\x00"+m["instance"]+"\x00"+topoKey(m)] = true
			continue
		case "postgres" + nowSuffix:
			addPGNow(pgNow, m)
			continue
		case "pg_info":
			k := m["job"] + "\x00" + m["instance"] + "\x00" + topoKey(m)
			if v := m["server"]; v != "" && !containsString(pgServers[k], v) {
				pgServers[k] = append(pgServers[k], v)
			}
			continue
		case "mysql", "redis", kindPGExporter:
			labels := map[string]string{}
			for _, l := range append([]string{"job", "instance", "namespace"}, dbTopologyLabels...) {
				if v := m[l]; v != "" {
					labels[l] = v
				}
			}
			if labels["job"] == "" && labels["instance"] == "" {
				continue
			}
			k := kind + "\x00" + labels["job"] + "\x00" + labels["instance"] + "\x00" + topoKey(m)
			t, ok := byKey[k]
			if !ok {
				t = &dbTarget{kind: kind, labels: labels, selector: selectorOf(labels), name: firstNonEmpty(labels["job"], kind) + " " + labels["instance"]}
				byKey[k] = t
				order = append(order, k)
			}
			t.raw = append(t.raw, stripMeta(m))
		case "postgres":
			k, ns, name, scopeLabel, scope, ok := pgTargetKey(m)
			if !ok {
				continue
			}
			t, ok := byKey[k]
			if !ok {
				labels := map[string]string{"namespace": ns, "cluster_name": name}
				sel := fmt.Sprintf(`namespace=%s, pod=~%s`, promStr(ns), promStr(regexp.QuoteMeta(name)+`-[0-9]+`))
				tname := ns + "/" + name
				if scope != "" {
					labels[scopeLabel] = scope
					sel += ", " + scopeLabel + "=" + promStr(scope)
					tname += " (" + scope + ")"
				}
				t = &dbTarget{kind: kind, labels: labels, name: tname, selector: sel}
				byKey[k] = t
				order = append(order, k)
			}
			t.raw = append(t.raw, stripMeta(m))
			pgPods[k] = append(pgPods[k], pgPod{m["pod"], m["instance"]})
		}
	}
	out := make([]dbTarget, 0, len(order))
	for _, k := range order {
		t := byKey[k]
		tk := t.labels["job"] + "\x00" + t.labels["instance"] + "\x00" + topoKey(t.labels)
		t.current = current[t.kind+"\x00"+tk]
		if t.kind == "redis" {
			// The role now; the window's only role when the instance does not report now. After a
			// failover in the window an instance has had both: unknown without the role now.
			t.role = oneOf(rolesNow[tk])
			if t.role == "" && len(rolesNow[tk]) == 0 {
				t.role = oneOf(roles[tk])
			}
		}
		if t.kind == kindPGExporter {
			t.serverAddrs = pgServers[tk]
		}
		if t.kind == "postgres" {
			// Without a topology label, the same pod name on two instances may be same-named
			// clusters in several Kubernetes clusters, which the labels cannot tell apart, or one
			// pod that restarted on a new address. Same-named clusters run at once: the pod reports
			// on both addresses at the window's end. When the cluster does not report then, it
			// cannot be told.
			byPod := map[string][]string{}
			var insts []string
			for _, p := range pgPods[k] {
				addDistinct(byPod, p.pod, p.instance)
				if p.instance != "" && !containsString(insts, regexp.QuoteMeta(p.instance)) {
					insts = append(insts, regexp.QuoteMeta(p.instance))
				}
			}
			if topoKey(t.labels) == topoKey(nil) {
				for pod, in := range byPod {
					if len(in) > 1 && (len(pgNow[k]) == 0 || len(pgNow[k][pod]) > 1) {
						t.ambiguous = true
					}
				}
			}
			// cnpg_collector_* may carry CloudNativePG's own `cluster` label: read them by address.
			sort.Strings(insts)
			t.upSelector = fmt.Sprintf(`namespace=%s, instance=~%s`, promStr(t.labels["namespace"]), promStr(strings.Join(insts, "|")))
		}
		out = append(out, *t)
	}
	return out
}

func topoKey(m map[string]string) string {
	parts := make([]string, 0, len(dbTopologyLabels))
	for _, l := range dbTopologyLabels {
		parts = append(parts, m[l])
	}
	return strings.Join(parts, "\x00")
}

func stripMeta(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		if k != "__name__" && k != "apm_db" {
			out[k] = v
		}
	}
	return out
}

func selectorOf(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+promStr(labels[k]))
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// Tying hosts to targets
// ---------------------------------------------------------------------------

type hostTie struct {
	host   DatabaseHost
	target *dbTarget
	how    string
	reason string
}

// tieHosts ties each host the service calls to at most one exporter target. k8sNs is the
// Kubernetes namespace the service runs in, where a short host name resolves ("" when not
// known). Pure, for tests.
func tieHosts(hosts []DatabaseHost, targets []dbTarget, topology map[string]string, k8sNs string, stmts []TopQuery, digests map[string][]mysqlDigest) []hostTie {
	mysqlHosts := 0
	for _, h := range hosts {
		if dbKind(h.System) == "mysql" {
			mysqlHosts++
		}
	}
	out := make([]hostTie, 0, len(hosts))
	for _, h := range hosts {
		kind := dbKind(h.System)
		tie := hostTie{host: h}
		if kind == "" {
			tie.reason = fmt.Sprintf("No exporter is read for %s (MySQL, Redis and PostgreSQL are).", h.System)
			out = append(out, tie)
			continue
		}
		var cands []*dbTarget
		for i := range targets {
			if dbEngine(targets[i].kind) == kind {
				cands = append(cands, &targets[i])
			}
		}
		if len(cands) == 0 {
			tie.reason = fmt.Sprintf("No %s exporter metrics found.", dbKindNames[kind])
			out = append(out, tie)
			continue
		}
		if t, how, ok := tieByAddress(h, cands); ok {
			tie.target, tie.how = t, how
			out = append(out, tie)
			continue
		}
		reach := inReach(cands, topology)
		named := h
		named.Address = qualifyHost(h.Address, k8sNs)
		if t, how, why := tieByName(named, reach); t != nil {
			tie.target, tie.how = t, how
			out = append(out, tie)
			continue
		} else if why != "" {
			tie.reason = why
			out = append(out, tie)
			continue
		}
		if kind == "mysql" {
			t, how, why := tieByDigests(reach, stmts, digests, mysqlHosts)
			if t != nil {
				tie.target, tie.how = t, how
			} else {
				tie.reason = why
			}
			out = append(out, tie)
			continue
		}
		tie.reason = fmt.Sprintf("%d %s exporter target(s) found, none tied to this host: none carries the address in a label "+
			"and none is named after it. Add a label with the address the app connects to (%s) to the exporter's scrape target to tie it.",
			len(cands), dbKindNames[kind], h.Address)
		out = append(out, tie)
	}
	return out
}

// tieByAddress: a target label equal to the host (with or without a port).
func tieByAddress(h DatabaseHost, cands []*dbTarget) (*dbTarget, string, bool) {
	var hit []*dbTarget
	for _, t := range cands {
		if targetCarriesAddress(t, h.Address) {
			hit = append(hit, t)
		}
	}
	if len(hit) == 1 {
		return hit[0], "An exporter label carries the address " + h.Address + ".", true
	}
	return nil, "", false
}

func targetCarriesAddress(t *dbTarget, addr string) bool {
	addr = strings.ToLower(strings.TrimSuffix(addr, "."))
	for _, m := range t.raw {
		for _, v := range m {
			v = strings.ToLower(v)
			if v == addr || strings.HasPrefix(v, addr+":") {
				return true
			}
		}
	}
	return false
}

// inReach drops targets in another cluster than the service (a topology label on both with
// different values). A CloudNativePG target carries a topology only when its series have one
// besides CloudNativePG's own `cluster` label (pgScope).
func inReach(cands []*dbTarget, topology map[string]string) []*dbTarget {
	var out []*dbTarget
	for _, t := range cands {
		ok := true
		for l, v := range topology {
			if tv := t.labels[l]; tv != "" && tv != v {
				ok = false
			}
		}
		if ok {
			out = append(out, t)
		}
	}
	return out
}

var reK8sName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// qualifyHost turns a short host name, which resolves in the caller's own Kubernetes namespace,
// into name.namespace; other addresses are kept. Pure.
func qualifyHost(addr, k8sNs string) string {
	a := strings.ToLower(strings.TrimSuffix(addr, "."))
	if k8sNs == "" || !reK8sName.MatchString(a) {
		return addr
	}
	return a + "." + k8sNs
}

var reK8sHost = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?)\.([a-z0-9]([a-z0-9-]*[a-z0-9])?)(\.svc(\.[a-z0-9.-]+)?)?$`)

// nameSuffixes are the role suffixes of service and exporter names, stripped before comparing.
var nameSuffixes = []string{"-headless", "-master", "-primary", "-leader", "-replicas", "-replica", "-rw", "-ro", "-r", "-exporter", "-metrics", "-haproxy", "-ha"}

func baseName(s string) string {
	s = strings.ToLower(s)
	for changed := true; changed; {
		changed = false
		for _, suf := range nameSuffixes {
			if strings.HasSuffix(s, suf) && len(s) > len(suf) {
				s = strings.TrimSuffix(s, suf)
				changed = true
			}
		}
	}
	return s
}

// tieByName: the host is a Kubernetes service name, and a target in its namespace is named after
// it. why is set when name evidence exists but cannot single out one target.
func tieByName(h DatabaseHost, cands []*dbTarget) (*dbTarget, string, string) {
	m := reK8sHost.FindStringSubmatch(strings.ToLower(strings.TrimSuffix(h.Address, ".")))
	if m == nil {
		return nil, "", ""
	}
	name, ns := baseName(m[1]), m[3]
	var hit []*dbTarget
	for _, t := range cands {
		if t.labels["namespace"] != ns && !rawHasNamespace(t, ns) {
			continue
		}
		names := []string{t.labels["cluster_name"], t.labels["job"]}
		for _, r := range t.raw {
			names = append(names, r["service"], r["job"])
		}
		for _, n := range names {
			// A job may be "namespace/name".
			if i := strings.LastIndex(n, "/"); i >= 0 {
				n = n[i+1:]
			}
			if n != "" && baseName(n) == name {
				hit = append(hit, t)
				break
			}
		}
	}
	switch {
	case len(hit) == 0:
		return nil, "", ""
	case len(hit) == 1 && hit[0].ambiguous:
		return nil, "", fmt.Sprintf("A %s named %s in namespace %s exists in more than one Kubernetes cluster and the metrics "+
			"cannot tell them apart.", dbKindNames[hit[0].kind], name, ns)
	case len(hit) == 1:
		return hit[0], fmt.Sprintf("The app connects to the in-cluster service %s, and the exporter target %s in namespace %s is named after it.", h.Address, hit[0].name, ns), ""
	}
	// Several instances named after it (a replicated Redis): the primary, when there is one.
	var primaries []*dbTarget
	for _, t := range hit {
		if t.role == "master" {
			primaries = append(primaries, t)
		}
	}
	if len(primaries) == 1 {
		return primaries[0], fmt.Sprintf("The app connects to the in-cluster service %s; of the %d instances named after it, "+
			"%s is the primary.", h.Address, len(hit), primaries[0].name), ""
	}
	return nil, "", fmt.Sprintf("%d exporter targets are named after %s and none is the single primary.", len(hit), h.Address)
}

func rawHasNamespace(t *dbTarget, ns string) bool {
	for _, r := range t.raw {
		if r["namespace"] == ns {
			return true
		}
	}
	return false
}

// tieByDigests: the MySQL server in reach that ran the service's statements.
func tieByDigests(reach []*dbTarget, stmts []TopQuery, digests map[string][]mysqlDigest, mysqlHosts int) (*dbTarget, string, string) {
	if mysqlHosts > 1 {
		return nil, "", "The service calls more than one MySQL host, and its statements cannot be told apart by host."
	}
	if len(stmts) == 0 {
		return nil, "", "No exporter carries this host's address, and the service has no statements to match the servers' digests against."
	}
	// Only statements specific enough to name a schema's tables count: COMMIT or SELECT ? run on
	// every server.
	var specific []TopQuery
	for _, s := range stmts {
		if len(sqlTokens(s.Statement)) >= minEvidenceTokens {
			specific = append(specific, s)
		}
	}
	stmts = specific
	if len(stmts) == 0 {
		return nil, "", "No exporter carries this host's address, and the service has no statements specific enough to match the servers' digests against."
	}
	texts := make([]string, len(stmts))
	for i, s := range stmts {
		texts[i] = s.Statement
	}
	need := min(minDigestMatches, len(stmts))
	type scored struct {
		t *dbTarget
		n int
	}
	var ok []scored
	for _, t := range reach {
		ds := digests[t.selector]
		if len(ds) == 0 {
			continue
		}
		n := 0
		for i, m := range matchDigests(texts, ds) {
			if m.digest != nil && m.digest.calls >= digestCallsFloor*float64(stmts[i].Count) {
				n++
			}
		}
		if n >= need {
			ok = append(ok, scored{t, n})
		}
	}
	switch len(ok) {
	case 1:
		return ok[0].t, fmt.Sprintf("The server ran %d of this service's statements: their digest texts match and the server "+
			"ran each about as often as the service did or more. No other MySQL server in reach did.", ok[0].n), ""
	case 0:
		return nil, "", fmt.Sprintf("No MySQL server in reach (%d) carries this host's address or ran enough of this service's statements (%d needed).", len(reach), need)
	}
	names := make([]string, 0, len(ok))
	for _, s := range ok {
		names = append(names, s.t.name)
	}
	sort.Strings(names)
	return nil, "", "More than one MySQL server ran this service's statements (" + strings.Join(names, ", ") + "); add a label with the host's address to the exporter's scrape target to tell them apart."
}

// ---------------------------------------------------------------------------
// MySQL digests
// ---------------------------------------------------------------------------

func mysqlDigestCallsQuery(window string) string {
	return fmt.Sprintf(`sum by (job, instance, namespace, %s, schema, digest, digest_text) (increase(mysql_perf_schema_events_statements_total{digest!=""}[%s]))`,
		strings.Join(dbTopologyLabels, ", "), window)
}

// groupDigests files each digest under the MySQL target it came from (by selector).
func groupDigests(res []queries.PromResult, targets []dbTarget) map[string][]mysqlDigest {
	out := map[string][]mysqlDigest{}
	for _, r := range res {
		m := r.Metric
		for i := range targets {
			t := &targets[i]
			if t.kind != "mysql" || !labelsMatch(t.labels, m) {
				continue
			}
			out[t.selector] = append(out[t.selector], mysqlDigest{schema: m["schema"], digest: m["digest"], text: m["digest_text"], calls: finite(r.Value.Float())})
		}
	}
	return out
}

func labelsMatch(want, got map[string]string) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// statementStats matches the service's MySQL statements to the tied servers' digests and reads
// the matched digests' counters. A digest two tied servers both ran (a schema on a primary and
// its replica, or on two shards) is one statement: its calls and counters are the servers' sum.
func (a *App) statementStats(ctx context.Context, prom promQuerier, tied []*dbTarget, stmts []TopQuery, digests map[string][]mysqlDigest, window string, at time.Time) ([]MySQLStatementStats, int, int, int, error) {
	if len(tied) == 0 || len(stmts) == 0 {
		return []MySQLStatementStats{}, 0, 0, 0, nil
	}
	all, owners := tiedDigests(tied, digests)
	texts := make([]string, len(stmts))
	for i, s := range stmts {
		texts[i] = s.Statement
	}
	matches := matchDigests(texts, all)
	limit := digestTextLimit(all)
	type hit struct {
		stmt TopQuery
		d    mysqlDigest
	}
	var hits []hit
	amb, un := 0, 0
	for i, m := range matches {
		switch {
		case m.digest != nil && m.digest.calls >= digestCallsFloor*float64(stmts[i].Count):
			hits = append(hits, hit{stmts[i], *m.digest})
		case m.ambiguous > 0:
			amb++
		default:
			un++
		}
	}
	if len(hits) > maxDigestDetails {
		hits = hits[:maxDigestDetails]
	}
	out := []MySQLStatementStats{}
	if len(hits) == 0 {
		return out, amb, un, limit, nil
	}
	// One query per server for the matched digests' counters, summed over the servers.
	byOwner := map[*dbTarget][]string{}
	var order []*dbTarget
	for _, h := range hits {
		for _, t := range owners[h.d.schema+"\x00"+h.d.digest] {
			if _, ok := byOwner[t]; !ok {
				order = append(order, t)
			}
			if !containsString(byOwner[t], h.d.schema) {
				byOwner[t] = append(byOwner[t], h.d.schema)
			}
		}
	}
	stats := map[string]digestStats{}
	var firstErr error
	for _, t := range order {
		res, err := prom.InstantQuery(ctx, digestDetailQuery(t.selector, byOwner[t], window), at)
		if err != nil {
			firstErr = err
			continue
		}
		for k, v := range parseDigestDetails(res) {
			stats[k] = stats[k].plus(v)
		}
	}
	for _, h := range hits {
		s, ok := stats[h.d.schema+"\x00"+h.d.digest]
		if !ok {
			continue
		}
		out = append(out, mysqlStatementStats(h.stmt.Statement, h.stmt.DBSystem, h.d, s))
	}
	return out, amb, un, limit, firstErr
}

// tiedDigests are the tied servers' digests, one per schema and digest with the servers' calls
// summed, and the servers that ran each. Pure.
func tiedDigests(tied []*dbTarget, digests map[string][]mysqlDigest) ([]mysqlDigest, map[string][]*dbTarget) {
	var all []mysqlDigest
	at := map[string]int{}
	owners := map[string][]*dbTarget{}
	seen := map[string]bool{}
	for _, t := range tied {
		if seen[t.selector] {
			continue
		}
		seen[t.selector] = true
		for _, d := range digests[t.selector] {
			k := d.schema + "\x00" + d.digest
			if i, ok := at[k]; ok {
				all[i].calls += d.calls
			} else {
				at[k] = len(all)
				all = append(all, d)
			}
			owners[k] = append(owners[k], t)
		}
	}
	return all, owners
}

var digestDetailMetrics = []struct{ key, metric string }{
	{"calls", "mysql_perf_schema_events_statements_total"},
	{"seconds", "mysql_perf_schema_events_statements_seconds_total"},
	{"errors", "mysql_perf_schema_events_statements_errors_total"},
	{"examined", "mysql_perf_schema_events_statements_rows_examined_total"},
	{"sent", "mysql_perf_schema_events_statements_rows_sent_total"},
	{"affected", "mysql_perf_schema_events_statements_rows_affected_total"},
	{"noindex", "mysql_perf_schema_events_statements_no_index_used_total"},
	{"tmpdisk", "mysql_perf_schema_events_statements_tmp_disk_tables_total"},
	{"tmp", "mysql_perf_schema_events_statements_tmp_tables_total"},
	{"sortmerge", "mysql_perf_schema_events_statements_sort_merge_passes_total"},
	{"lock", "mysql_perf_schema_events_statements_lock_time_seconds_total"},
	{"cpu", "mysql_perf_schema_events_statements_cpu_time_seconds_total"},
}

// digestDetailQuery reads the counters of a server's digests in the given schemas in one query:
// each counter's increase tagged with a "stat" label, only the non-zero ones. It filters by
// schema rather than by digest: a list of digests makes the URL longer than gateways accept.
func digestDetailQuery(selector string, schemas []string, window string) string {
	sel := selector + `, digest!=""`
	if len(schemas) > 0 {
		quoted := make([]string, len(schemas))
		for i, s := range schemas {
			quoted[i] = regexp.QuoteMeta(s)
		}
		sel += ", schema=~" + promStr(strings.Join(quoted, "|"))
	}
	return strings.Join(digestLegs(sel, window, false), " or ")
}

// digestLegs read each digestDetailMetrics counter of the digests matched by the matchers over
// w, by schema and digest, tagged with a "stat" label: only the non-zero ones.
func digestLegs(matchers, w string, anchored bool) []string {
	legs := make([]string, 0, len(digestDetailMetrics))
	for _, m := range digestDetailMetrics {
		legs = append(legs, tagSeries(fmt.Sprintf(`sum by (schema, digest) (%s) > 0`, windowFn("increase", m.metric, "{"+matchers+"}", w, anchored)), "stat", m.key))
	}
	return legs
}

// plus is two servers' numbers for one digest together.
func (s digestStats) plus(o digestStats) digestStats {
	return digestStats{calls: s.calls + o.calls, seconds: s.seconds + o.seconds, errors: s.errors + o.errors, examined: s.examined + o.examined,
		sent: s.sent + o.sent, affected: s.affected + o.affected, noIndex: s.noIndex + o.noIndex, tmpDisk: s.tmpDisk + o.tmpDisk,
		tmp: s.tmp + o.tmp, sortMerge: s.sortMerge + o.sortMerge, lock: s.lock + o.lock, cpu: s.cpu + o.cpu}
}

func parseDigestDetails(res []queries.PromResult) map[string]digestStats {
	out := map[string]digestStats{}
	for _, r := range res {
		k := r.Metric["schema"] + "\x00" + r.Metric["digest"]
		s := out[k]
		v := finite(r.Value.Float())
		switch r.Metric["stat"] {
		case "calls":
			s.calls = v
		case "seconds":
			s.seconds = v
		case "errors":
			s.errors = v
		case "examined":
			s.examined = v
		case "sent":
			s.sent = v
		case "affected":
			s.affected = v
		case "noindex":
			s.noIndex = v
		case "tmpdisk":
			s.tmpDisk = v
		case "tmp":
			s.tmp = v
		case "sortmerge":
			s.sortMerge = v
		case "lock":
			s.lock = v
		case "cpu":
			s.cpu = v
		}
		out[k] = s
	}
	return out
}

// ---------------------------------------------------------------------------
// Server numbers
// ---------------------------------------------------------------------------

type statExpr struct{ key, expr string }

// serverStatsQuery reads a server's numbers in one query: each expression tagged with a "stat"
// label (per-command ones keep their cmd label).
func serverStatsQuery(exprs []statExpr) string {
	parts := make([]string, 0, len(exprs))
	for _, e := range exprs {
		parts = append(parts, fmt.Sprintf(`label_replace(%s, "stat", %q, "", "")`, e.expr, e.key))
	}
	return strings.Join(parts, " or ")
}

func mysqlStatExprs(sel, w string) []statExpr {
	f := func(tmpl string) string { return fmt.Sprintf(tmpl, sel, w) }
	return []statExpr{
		{"up", f(`min(min_over_time(mysql_up{%s}[%s]))`)},
		{"threads_running_avg", f(`max(avg_over_time(mysql_global_status_threads_running{%s}[%s]))`)},
		{"threads_running_max", f(`max(max_over_time(mysql_global_status_threads_running{%s}[%s]))`)},
		{"connections_max", f(`max(max_over_time(mysql_global_status_threads_connected{%s}[%s]))`)},
		{"max_connections", f(`max(max_over_time(mysql_global_variables_max_connections{%s}[%s]))`)},
		{"qps", f(`sum(rate(mysql_global_status_queries{%s}[%s]))`)},
		{"slow_queries", f(`sum(increase(mysql_global_status_slow_queries{%s}[%s]))`)},
		{"row_lock_waits", f(`sum(increase(mysql_global_status_innodb_row_lock_waits{%s}[%s]))`)},
		{"row_lock_time_ms", f(`sum(increase(mysql_global_status_innodb_row_lock_time{%s}[%s]))`)},
		{"row_lock_current_max", f(`max(max_over_time(mysql_global_status_innodb_row_lock_current_waits{%s}[%s]))`)},
		{"bp_reads", f(`sum(increase(mysql_global_status_innodb_buffer_pool_reads{%s}[%s]))`)},
		{"bp_requests", f(`sum(increase(mysql_global_status_innodb_buffer_pool_read_requests{%s}[%s]))`)},
		{"aborted_connects", f(`sum(increase(mysql_global_status_aborted_connects{%s}[%s]))`)},
		{"replica_io", fmt.Sprintf(`min(min_over_time(mysql_slave_status_replica_io_running{%[1]s}[%[2]s]) or min_over_time(mysql_slave_status_slave_io_running{%[1]s}[%[2]s]))`, sel, w)},
		{"replica_sql", fmt.Sprintf(`min(min_over_time(mysql_slave_status_replica_sql_running{%[1]s}[%[2]s]) or min_over_time(mysql_slave_status_slave_sql_running{%[1]s}[%[2]s]))`, sel, w)},
		{"replica_io_max", fmt.Sprintf(`max(max_over_time(mysql_slave_status_replica_io_running{%[1]s}[%[2]s]) or max_over_time(mysql_slave_status_slave_io_running{%[1]s}[%[2]s]))`, sel, w)},
		{"read_only", f(`max(max_over_time(mysql_global_variables_read_only{%s}[%s]))`)},
		{"replica_lag_max", fmt.Sprintf(`max(max_over_time(mysql_slave_status_seconds_behind_source{%[1]s}[%[2]s]) or max_over_time(mysql_slave_status_seconds_behind_master{%[1]s}[%[2]s]))`, sel, w)},
	}
}

func redisStatExprs(sel, w string, cmds []string) []statExpr {
	f := func(tmpl string) string { return fmt.Sprintf(tmpl, sel, w) }
	out := []statExpr{
		{"up", f(`min(min_over_time(redis_up{%s}[%s]))`)},
		{"ops", f(`sum(rate(redis_commands_processed_total{%s}[%s]))`)},
		{"hits", f(`sum(increase(redis_keyspace_hits_total{%s}[%s]))`)},
		{"misses", f(`sum(increase(redis_keyspace_misses_total{%s}[%s]))`)},
		{"mem_used_max", f(`max(max_over_time(redis_memory_used_bytes{%s}[%s]))`)},
		{"mem_max", f(`max(max_over_time(redis_memory_max_bytes{%s}[%s]))`)},
		{"evicted", f(`sum(increase(redis_evicted_keys_total{%s}[%s]))`)},
		{"clients_max", f(`max(max_over_time(redis_connected_clients{%s}[%s]))`)},
		{"maxclients", f(`max(max_over_time(redis_config_maxclients{%s}[%s]))`)},
		{"blocked_max", f(`max(max_over_time(redis_blocked_clients{%s}[%s]))`)},
		{"rejected", f(`sum(increase(redis_rejected_connections_total{%s}[%s]))`)},
		{"slowlog_new", fmt.Sprintf(`max(max_over_time(redis_slowlog_last_id{%[1]s}[%[2]s]) - min_over_time(redis_slowlog_last_id{%[1]s}[%[2]s]))`, sel, w)},
		{"slow_last_s", f(`max(max_over_time(redis_last_slow_execution_duration_seconds{%s}[%s]))`)},
	}
	if len(cmds) > 0 {
		cs := sel + ", cmd=~" + promStr(strings.Join(cmds, "|"))
		g := func(tmpl string) string { return fmt.Sprintf(tmpl, cs, w) }
		out = append(out,
			statExpr{"cmd_calls", g(`sum by (cmd) (increase(redis_commands_total{%s}[%s]))`)},
			statExpr{"cmd_secs", g(`sum by (cmd) (increase(redis_commands_duration_seconds_total{%s}[%s]))`)},
			statExpr{"cmd_failed", g(`sum by (cmd) (increase(redis_commands_failed_calls_total{%s}[%s]))`)},
			statExpr{"cmd_p99", g(`histogram_quantile(0.99, sum by (le, cmd) (increase(redis_commands_latencies_usec_bucket{%s}[%s])))`)},
		)
	}
	return out
}

func postgresStatExprs(src pgSource, sel, upSel, w, step string) []statExpr {
	f := func(agg, fn string, m pgMetric) string { return fmt.Sprintf(`%s(%s(%s[%s]))`, agg, fn, m.in(sel), w) }
	if upSel == "" {
		upSel = sel
	}
	peak := func(m pgMetric) string { return fmt.Sprintf(`max_over_time(sum(%s)[%s:%s])`, m.in(sel), w, step) }
	exprs := []statExpr{
		{"up", fmt.Sprintf(`min(min_over_time(%s[%s]))`, src.up.in(upSel), w)},
		{"backends_max", peak(src.backends)},
	}
	if src.waiting.name != "" {
		exprs = append(exprs, statExpr{"waiting_max", peak(src.waiting)})
	}
	return append(exprs,
		statExpr{"max_tx_s", f("max", "max_over_time", src.maxTx)},
		statExpr{"blks_hit", f("sum", "increase", src.blksHit)},
		statExpr{"blks_read", f("sum", "increase", src.blksRead)},
		statExpr{"repl_lag_max", f("max", "max_over_time", src.replLag)},
	)
}

// readServer reads a tied server's numbers.
func (a *App) readServer(ctx context.Context, prom *queries.PrometheusClient, t hostTie, top TopQueriesResponse, window string, at time.Time) (DatabaseServer, error) {
	srv := DatabaseServer{Host: t.host, Kind: dbEngine(t.target.kind), Target: t.target.name, Labels: t.target.labels, MatchedBy: t.how, Stats: []ServerStat{}}
	var exprs []statExpr
	clientCalls := map[string]float64{}
	switch t.target.kind {
	case "mysql":
		exprs = mysqlStatExprs(t.target.selector, window)
	case "redis":
		var cmds []string
		for _, q := range sqlStatementsOf(top, t.host.System) {
			f := strings.Fields(q.Statement)
			if len(f) == 0 {
				continue
			}
			c := strings.ToLower(f[0])
			if !reRedisCommand.MatchString(c) {
				continue
			}
			if !containsString(cmds, c) {
				cmds = append(cmds, c)
			}
			clientCalls[c] += float64(q.Count)
		}
		exprs = redisStatExprs(t.target.selector, window, cmds)
	case "postgres", kindPGExporter:
		secs, _ := strconv.Atoi(strings.TrimSuffix(window, "s"))
		step := strconv.Itoa(max(60, secs/200)) + "s"
		exprs = postgresStatExprs(pgSourceOf(t.target.kind), t.target.selector, t.target.upSelector, window, step)
	}
	res, err := prom.InstantQuery(ctx, serverStatsQuery(exprs), at)
	if err != nil {
		return srv, err
	}
	vals := map[string]float64{}
	cmdVals := map[string]map[string]float64{}
	for _, r := range res {
		k := r.Metric["stat"]
		v := r.Value.Float()
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if cmd := r.Metric["cmd"]; cmd != "" && strings.HasPrefix(k, "cmd_") {
			if cmdVals[cmd] == nil {
				cmdVals[cmd] = map[string]float64{}
			}
			cmdVals[cmd][k] = v
			continue
		}
		vals[k] = v
	}
	srv.Up = vals["up"] >= 1
	switch t.target.kind {
	case "mysql":
		srv.Stats = mysqlServerStats(vals)
	case "redis":
		srv.Stats = redisServerStats(vals)
		srv.Commands = redisCommandStats(cmdVals, clientCalls)
	case "postgres", kindPGExporter:
		srv.Stats = postgresServerStats(vals)
	}
	return srv, nil
}

func has(vals map[string]float64, keys ...string) bool {
	for _, k := range keys {
		if _, ok := vals[k]; !ok {
			return false
		}
	}
	return true
}

// mysqlServerStats turns the raw numbers into stats with a status. Pure.
func mysqlServerStats(v map[string]float64) []ServerStat {
	var out []ServerStat
	if has(v, "threads_running_avg") {
		s := ServerStat{Key: "threads_running", Label: "Threads running", Value: roundTo(v["threads_running_avg"], 1), Unit: "count",
			Help: fmt.Sprintf("Average over the window; peak %.0f. Queries executing at the same time.", v["threads_running_max"])}
		out = append(out, s)
	}
	if has(v, "connections_max") {
		s := ServerStat{Key: "connections", Label: "Connections (peak)", Value: v["connections_max"], Unit: "count"}
		if mc := v["max_connections"]; mc > 0 {
			s.Help = fmt.Sprintf("Of max_connections %.0f.", mc)
			switch r := v["connections_max"] / mc; {
			case r >= 0.95:
				s.Status = "bad"
			case r >= 0.8:
				s.Status = "warn"
			}
		}
		out = append(out, s)
	}
	if has(v, "qps") {
		out = append(out, ServerStat{Key: "qps", Label: "Queries", Value: roundTo(v["qps"], 2), Unit: "ops", Help: "Every client's statements per second."})
	}
	if has(v, "slow_queries") {
		s := ServerStat{Key: "slow_queries", Label: "Slow queries", Value: math.Round(v["slow_queries"]), Unit: "count", Help: "Statements over long_query_time in the window."}
		if s.Value > 0 {
			s.Status = "warn"
		}
		out = append(out, s)
	}
	if has(v, "row_lock_waits") {
		s := ServerStat{Key: "row_lock_waits", Label: "Row lock waits", Value: math.Round(v["row_lock_waits"]), Unit: "count"}
		if t := v["row_lock_time_ms"]; s.Value > 0 && t > 0 {
			s.Help = fmt.Sprintf("%.0f ms waited in total, %.1f ms per wait.", t, t/s.Value)
		}
		if v["row_lock_current_max"] > 0 {
			s.Status = "warn"
			s.Help = strings.TrimSpace(s.Help + fmt.Sprintf(" Up to %.0f waiting at once.", v["row_lock_current_max"]))
		}
		out = append(out, s)
	}
	if req := v["bp_requests"]; req > 0 && has(v, "bp_reads") {
		hit := 1 - v["bp_reads"]/req
		s := ServerStat{Key: "buffer_pool_hit", Label: "Buffer pool hit ratio", Value: roundTo(hit*100, 2), Unit: "percent", Help: "Page reads served from memory."}
		switch {
		case hit < 0.95:
			s.Status = "bad"
		case hit < 0.99:
			s.Status = "warn"
		}
		out = append(out, s)
	}
	if v["aborted_connects"] > 0 {
		out = append(out, ServerStat{Key: "aborted_connects", Label: "Failed connection attempts", Value: math.Round(v["aborted_connects"]), Unit: "count", Status: "warn"})
	}
	// A replication channel that never ran in the window on a writable server is not
	// replication (some managed services keep an idle one): it is left out.
	idle := has(v, "replica_io_max") && v["replica_io_max"] < 1 && v["read_only"] < 1
	if (has(v, "replica_io") || has(v, "replica_sql")) && !idle {
		running := v["replica_io"] >= 1 && v["replica_sql"] >= 1
		s := ServerStat{Key: "replication", Label: "Replication", Unit: "text", Text: "running"}
		if !running {
			s.Text, s.Status = "stopped at some point in the window", "bad"
		}
		if lag, ok := v["replica_lag_max"]; ok {
			s.Help = fmt.Sprintf("Peak lag %.0f s.", lag)
			if lag > 30 && s.Status == "" {
				s.Status = "warn"
			}
		}
		out = append(out, s)
	}
	return out
}

func redisServerStats(v map[string]float64) []ServerStat {
	var out []ServerStat
	if has(v, "ops") {
		out = append(out, ServerStat{Key: "ops", Label: "Commands", Value: roundTo(v["ops"], 2), Unit: "ops", Help: "Every client's commands per second."})
	}
	if total := v["hits"] + v["misses"]; total > 0 {
		r := v["hits"] / total
		s := ServerStat{Key: "hit_ratio", Label: "Hit ratio", Value: roundTo(r*100, 2), Unit: "percent", Help: "Key lookups that found their key."}
		if r < 0.5 {
			s.Status = "warn"
		}
		out = append(out, s)
	}
	if has(v, "mem_used_max") {
		s := ServerStat{Key: "memory", Label: "Memory (peak)", Value: v["mem_used_max"], Unit: "bytes"}
		if m := v["mem_max"]; m > 0 {
			s.Help = fmt.Sprintf("Of maxmemory %s.", fmtBytes(m))
			switch r := v["mem_used_max"] / m; {
			case r >= 0.98:
				s.Status = "bad"
			case r >= 0.9:
				s.Status = "warn"
			}
		} else {
			s.Help = "No maxmemory limit set."
		}
		out = append(out, s)
	}
	if has(v, "evicted") {
		s := ServerStat{Key: "evicted", Label: "Evicted keys", Value: math.Round(v["evicted"]), Unit: "count", Help: "Keys dropped to stay under maxmemory."}
		if s.Value > 0 {
			s.Status = "warn"
		}
		out = append(out, s)
	}
	if has(v, "clients_max") {
		s := ServerStat{Key: "clients", Label: "Clients (peak)", Value: v["clients_max"], Unit: "count"}
		if mc := v["maxclients"]; mc > 0 {
			s.Help = fmt.Sprintf("Of maxclients %.0f.", mc)
			if v["clients_max"]/mc >= 0.8 {
				s.Status = "warn"
			}
		}
		out = append(out, s)
	}
	if v["blocked_max"] > 0 {
		out = append(out, ServerStat{Key: "blocked", Label: "Blocked clients (peak)", Value: v["blocked_max"], Unit: "count", Status: "warn",
			Help: "Clients waiting in a blocking command (BLPOP and the like)."})
	}
	if v["rejected"] > 0 {
		out = append(out, ServerStat{Key: "rejected", Label: "Rejected connections", Value: math.Round(v["rejected"]), Unit: "count", Status: "bad"})
	}
	if has(v, "slowlog_new") {
		s := ServerStat{Key: "slowlog", Label: "Slow log entries", Value: math.Max(0, math.Round(v["slowlog_new"])), Unit: "count", Help: "New entries in the window."}
		if s.Value > 0 {
			s.Status = "warn"
			if last := v["slow_last_s"]; last > 0 {
				s.Help += fmt.Sprintf(" Slowest recent: %s.", fmtMs(last*1000))
			}
		}
		out = append(out, s)
	}
	return out
}

func redisCommandStats(cmdVals map[string]map[string]float64, clientCalls map[string]float64) []RedisCommandStat {
	out := make([]RedisCommandStat, 0, len(cmdVals))
	for cmd, v := range cmdVals {
		c := RedisCommandStat{Command: strings.ToUpper(cmd), Calls: math.Round(v["cmd_calls"]), ClientCalls: clientCalls[cmd], Failed: math.Round(v["cmd_failed"])}
		if c.Calls > 0 {
			c.AvgUs = roundTo(v["cmd_secs"]/v["cmd_calls"]*1e6, 1)
		}
		c.P99Us = roundTo(v["cmd_p99"], 1)
		if c.Calls <= 0 && c.ClientCalls <= 0 {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ClientCalls != out[j].ClientCalls {
			return out[i].ClientCalls > out[j].ClientCalls
		}
		return out[i].Command < out[j].Command
	})
	return out
}

func postgresServerStats(v map[string]float64) []ServerStat {
	var out []ServerStat
	if has(v, "backends_max") {
		out = append(out, ServerStat{Key: "backends", Label: "Connections (peak)", Value: v["backends_max"], Unit: "count", Help: "Backends across the cluster's instances."})
	}
	if has(v, "waiting_max") {
		s := ServerStat{Key: "waiting", Label: "Waiting on locks (peak)", Value: v["waiting_max"], Unit: "count"}
		if s.Value > 0 {
			s.Status = "warn"
		}
		out = append(out, s)
	}
	if has(v, "max_tx_s") {
		s := ServerStat{Key: "max_tx", Label: "Longest transaction", Value: roundTo(v["max_tx_s"], 1), Unit: "s", Help: "Longest open transaction seen in the window."}
		switch {
		case s.Value > 3600:
			s.Status = "bad"
		case s.Value > 300:
			s.Status = "warn"
		}
		out = append(out, s)
	}
	if total := v["blks_hit"] + v["blks_read"]; total > 0 {
		r := v["blks_hit"] / total
		s := ServerStat{Key: "cache_hit", Label: "Cache hit ratio", Value: roundTo(r*100, 2), Unit: "percent", Help: "Blocks read from shared buffers."}
		switch {
		case r < 0.9:
			s.Status = "bad"
		case r < 0.99:
			s.Status = "warn"
		}
		out = append(out, s)
	}
	if has(v, "repl_lag_max") {
		s := ServerStat{Key: "replication_lag", Label: "Replication lag (peak)", Value: roundTo(v["repl_lag_max"], 1), Unit: "s"}
		if s.Value > 30 {
			s.Status = "warn"
		}
		out = append(out, s)
	}
	return out
}
