package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Which services use which database server, for the Databases page, a server's page and a
// database host's dependency page.
//
// The services' database calls come from span metrics (every client span with a db_system,
// by server address). Each host is tied to a server with the rules of a service's Database
// tab (dbservers.go: an address label, an in-cluster name, or for MySQL the statements the
// server ran), applied once per host and the place its callers run:
//
//   - callers in another Kubernetes cluster reach other servers, so a host is tied once per
//     topology its callers run in (their runtime metrics' labels, else where their
//     environment runs when that is one place);
//   - a short host name resolves in the caller's own namespace, so it is tied once per namespace;
//   - a MySQL host's statements are read from traces over the last hour of the window (cached
//     once settled) and compared with the digests the servers ran in the same hour.
//
// A host name that ties to different servers from different places is tied to none.

// DBServiceCall is a service's calls to a database host over the window (span metrics).
type DBServiceCall struct {
	Service     string  `json:"service"`
	Namespace   string  `json:"namespace,omitempty"`
	Environment string  `json:"environment,omitempty"`
	Calls       float64 `json:"calls"`
	Errors      float64 `json:"errors"`
	Rate        float64 `json:"rate"`
	P95Ms       float64 `json:"p95Ms,omitempty"`
}

// DBHostTie is a database host the services call and the server it is tied to.
type DBHostTie struct {
	Address string `json:"address"`
	System  string `json:"system"`
	// Scope is where the callers run (their Kubernetes cluster), with the namespace a short
	// host name resolves in.
	Scope    string `json:"scope,omitempty"`
	ServerID string `json:"serverId,omitempty"`
	// ServerName is the tied server's title (DBServerRow.Name).
	ServerName string          `json:"serverName,omitempty"`
	MatchedBy  string          `json:"matchedBy,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	Services   []DBServiceCall `json:"services"`
}

// DBTiesResponse is the /databases/ties payload.
type DBTiesResponse struct {
	Hosts []DBHostTie `json:"hosts"`
	// TieFrom and TieTo (unix ms) are the hour the MySQL statement evidence was read over.
	TieFrom int64 `json:"tieFrom,omitempty"`
	TieTo   int64 `json:"tieTo,omitempty"`
	// Source is "spanmetrics", or "traces" when span metrics carry no database calls (then the
	// calls are the tie hour's).
	Source     string   `json:"source"`
	Note       string   `json:"note,omitempty"`
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r DBTiesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

const (
	// dbTieWindow is how much trace evidence a MySQL tie reads, from the window's end.
	dbTieWindow = time.Hour
	// dbTieAlign cuts the tie window's end, so the loads of a few minutes share it.
	dbTieAlign = 5 * time.Minute
	// dbHostStatementsKeep is how long a settled hour's statements are kept; a recent hour's
	// for dbHostStatementsFresh.
	dbHostStatementsKeep  = time.Hour
	dbHostStatementsFresh = 5 * time.Minute
	// dbTieConcurrency caps the hosts whose statements are read from Tempo at once.
	dbTieConcurrency = 3
)

// dbTieWindowOf is the hour of trace evidence for a window ending at to.
func dbTieWindowOf(to, now time.Time) (time.Time, time.Time) {
	end := to
	if end.After(now) {
		end = now
	}
	end = end.Truncate(dbTieAlign)
	return end.Add(-dbTieWindow), end
}

// hostStatement is a service's normalized statement to one host, from traces.
type hostStatement struct {
	service, namespace string
	statement          string
	count              float64
	// raw and rawAttr are the busiest raw text and its attribute, for the trace link.
	raw, rawAttr string
}

var dbHostStatementsMemo = newChangeMemo[[]hostStatement]()

// hostStatements are the statements every service sent to a host over [from, to], by service
// (TraceQL metrics over every span). Kept for a while: never modify what it returns.
func (a *App) hostStatements(ctx context.Context, api *tempoAPI, address, system string, from, to time.Time) ([]hostStatement, error) {
	keep := dbHostStatementsFresh
	if time.Since(to) > changeSettled {
		keep = dbHostStatementsKeep
	}
	key := strings.Join([]string{api.base, httpHeaders(ctx).Get("X-Grafana-Org-Id"), address, system, strconv.FormatInt(from.Unix(), 10), strconv.FormatInt(to.Unix(), 10)}, "|")
	return dbHostStatementsMemo.do(ctx, key, keep, func(ctx context.Context) ([]hostStatement, error) {
		tq := a.otelCfg.TraceQL
		by := []string{tq.ServiceName}
		if tq.ServiceNamespace != "" {
			by = append(by, tq.ServiceNamespace)
		}
		by = append(by, "span.db.query.text", "span.db.statement")
		q := `{span:kind=client && span.server.address=` + traceQLQuote(address) + ` && (span.db.system.name != nil || span.db.system != nil)}` +
			` | count_over_time() by (` + strings.Join(by, ", ") + `)`
		series, err := api.metricsInstant(ctx, q, from, to)
		if err != nil {
			return nil, err
		}
		return buildHostStatements(series, system, tq.ServiceName, tq.ServiceNamespace), nil
	})
}

// buildHostStatements normalizes the raw statements and joins them by service. Pure.
func buildHostStatements(series []tmSeries, system, svcAttr, nsAttr string) []hostStatement {
	type acc struct {
		hostStatement
		best float64
	}
	byKey := map[string]*acc{}
	var order []string
	for _, s := range series {
		g := dbSeriesGroup(s.Labels, false)
		if g.raw == "" {
			continue
		}
		stmt := normalizeStatement(system, g.raw)
		svc, ns := s.Labels[svcAttr], s.Labels[nsAttr]
		k := svc + "\x00" + ns + "\x00" + stmt
		x, ok := byKey[k]
		if !ok {
			x = &acc{hostStatement: hostStatement{service: svc, namespace: ns, statement: stmt}}
			byKey[k] = x
			order = append(order, k)
		}
		v := finite(s.Value)
		x.count += v
		if v > x.best {
			x.best, x.raw, x.rawAttr = v, g.raw, g.rawAttr
		}
	}
	out := make([]hostStatement, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k].hostStatement)
	}
	return out
}

// statementsOfHost are a host's statements across its callers, as Top queries rows.
func statementsOfHost(stmts []hostStatement, system string) []TopQuery {
	counts := map[string]float64{}
	var order []string
	for _, s := range stmts {
		if _, ok := counts[s.statement]; !ok {
			order = append(order, s.statement)
		}
		counts[s.statement] += s.count
	}
	out := make([]TopQuery, 0, len(order))
	for _, st := range order {
		out = append(out, TopQuery{Statement: st, DBSystem: system, Count: int(math.Round(counts[st]))})
	}
	return out
}

// digestsByServer files each digest under the server that ran it (summed over its instances),
// by the server target's selector. Pure.
func digestsByServer(res []queries.PromResult, f dbFleet) map[string][]mysqlDigest {
	type acc struct {
		d mysqlDigest
	}
	byServer := map[*dbServer]map[string]*acc{}
	orders := map[*dbServer][]string{}
	for _, r := range res {
		s, _ := f.locate("mysql", r.Metric)
		if s == nil {
			continue
		}
		if byServer[s] == nil {
			byServer[s] = map[string]*acc{}
		}
		k := r.Metric["schema"] + "\x00" + r.Metric["digest"]
		x, ok := byServer[s][k]
		if !ok {
			x = &acc{d: mysqlDigest{schema: r.Metric["schema"], digest: r.Metric["digest"], text: r.Metric["digest_text"]}}
			byServer[s][k] = x
			orders[s] = append(orders[s], k)
		}
		x.d.calls += finite(r.Value.Float())
	}
	out := map[string][]mysqlDigest{}
	for s, m := range byServer {
		for _, k := range orders[s] {
			out[s.target.selector] = append(out[s.target.selector], m[k].d)
		}
	}
	return out
}

// dbCallPair is one service calling one host, over the window.
type dbCallPair struct {
	call             DBServiceCall
	address, system  string
	hist             histogram
	topology         map[string]string
	k8sNs            string
	topologyResolved bool
}

// dbCallQueries are the span-metric queries of every service's database calls.
func (a *App) dbCallQueries(caps queries.Capabilities, env string) []smQuery {
	l := a.otelCfg.Labels
	filter := fmt.Sprintf(`%s="%s", %s!=""`, l.SpanKind, a.otelCfg.SpanKinds.Client, l.DBSystem)
	if m := envMatcher(l.DeploymentEnv, env); m != "" {
		filter += ", " + m
	}
	return []smQuery{
		{key: "dbCalls", batch: "dbcalls", metric: caps.SpanMetrics.CallsMetric, filter: filter,
			by: []string{l.ServiceName, l.ServiceNamespace, l.DeploymentEnv, l.ServerAddress, l.DBSystem, l.StatusCode}},
		{key: "dbLatency", batch: "dbcalls", metric: caps.SpanMetrics.DurationMetric, filter: filter,
			by: []string{l.ServiceName, l.ServiceNamespace, l.DeploymentEnv, l.ServerAddress, l.DBSystem, l.Le}},
	}
}

// buildCallPairs joins the call and latency series into pairs: one per service, environment
// and host (the same service in two clusters runs in two places, which reach different
// servers). secs is the window's length. Pure.
func (a *App) buildCallPairs(data spanMetricsData, secs float64, unit string) []*dbCallPair {
	l := a.otelCfg.Labels
	byKey := map[string]*dbCallPair{}
	var order []string
	key := func(m map[string]string) string {
		return m[l.ServiceName] + "\x00" + m[l.ServiceNamespace] + "\x00" + m[l.DeploymentEnv] + "\x00" +
			strings.ToLower(m[l.ServerAddress]) + "\x00" + strings.ToLower(m[l.DBSystem])
	}
	for _, s := range data["dbCalls"] {
		m := s.labels
		addr := strings.ToLower(strings.TrimSuffix(m[l.ServerAddress], "."))
		if addr == "" {
			continue
		}
		k := key(m)
		p, ok := byKey[k]
		if !ok {
			p = &dbCallPair{address: addr, system: strings.ToLower(m[l.DBSystem]), hist: histogram{},
				call: DBServiceCall{Service: m[l.ServiceName], Namespace: m[l.ServiceNamespace], Environment: m[l.DeploymentEnv]}}
			byKey[k] = p
			order = append(order, k)
		}
		v := s.total()
		p.call.Calls += v
		if m[l.StatusCode] == a.otelCfg.StatusCodes.Error {
			p.call.Errors += v
		}
	}
	for _, s := range data["dbLatency"] {
		if p, ok := byKey[key(s.labels)]; ok {
			p.hist.add(s.labels[l.Le], s.total())
		}
	}
	out := make([]*dbCallPair, 0, len(order))
	for _, k := range order {
		p := byKey[k]
		p.call.Calls, p.call.Errors = math.Round(p.call.Calls), math.Round(p.call.Errors)
		if p.call.Calls <= 0 {
			continue
		}
		p.call.Rate = roundTo(p.call.Calls/secs, 4)
		if len(p.hist) > 0 {
			_, p95, _ := p.hist.quantiles(unit)
			p.call.P95Ms = roundTo(p95, 2)
		}
		out = append(out, p)
	}
	return out
}

// tracePairs are the pairs from traces over the tie hour, when span metrics carry no database
// calls.
func (a *App) tracePairs(ctx context.Context, api *tempoAPI, from, to time.Time) ([]*dbCallPair, error) {
	tq := a.otelCfg.TraceQL
	by := []string{tq.ServiceName}
	if tq.ServiceNamespace != "" {
		by = append(by, tq.ServiceNamespace)
	}
	by = append(by, "span.server.address", "span.db.system.name", "span.db.system")
	q := `{span:kind=client && (span.db.system.name != nil || span.db.system != nil)} | count_over_time() by (` + strings.Join(by, ", ") + `)`
	series, err := api.metricsInstant(ctx, q, from, to)
	if err != nil {
		return nil, err
	}
	secs := math.Max(1, to.Sub(from).Seconds())
	byKey := map[string]*dbCallPair{}
	var order []string
	for _, s := range series {
		addr := strings.ToLower(strings.TrimSuffix(s.Labels["span.server.address"], "."))
		system := strings.ToLower(firstNonEmpty(s.Labels["span.db.system.name"], s.Labels["span.db.system"]))
		if addr == "" || system == "" {
			continue
		}
		k := s.Labels[tq.ServiceName] + "\x00" + s.Labels[tq.ServiceNamespace] + "\x00" + addr + "\x00" + system
		p, ok := byKey[k]
		if !ok {
			p = &dbCallPair{address: addr, system: system, call: DBServiceCall{Service: s.Labels[tq.ServiceName], Namespace: s.Labels[tq.ServiceNamespace]}}
			byKey[k] = p
			order = append(order, k)
		}
		p.call.Calls += finite(s.Value)
	}
	out := make([]*dbCallPair, 0, len(order))
	for _, k := range order {
		p := byKey[k]
		p.call.Calls = math.Round(p.call.Calls)
		p.call.Rate = roundTo(p.call.Calls/secs, 4)
		out = append(out, p)
	}
	return out, nil
}

// runtimeTopologyQuery lists where each service's processes run, by environment.
func (a *App) runtimeTopologyQuery(env string) string {
	rl := a.otelCfg.Runtime.Labels
	envLabel := a.otelCfg.Labels.DeploymentEnv
	sel := fmt.Sprintf(`__name__=~"%s", %s!=""`, runtimeMetricNames, rl.App)
	if m := envMatcher(envLabel, env); m != "" {
		sel += ", " + m
	}
	return fmt.Sprintf(`count by (%s, %s, %s, %s) ({%s})`, rl.App, rl.Namespace, envLabel, strings.Join(dbTopologyLabels, ", "), sel)
}

// runtimePlaces maps a service (app and namespace) to where its processes run.
func (a *App) runtimePlaces(res []queries.PromResult) map[string][]queries.PromResult {
	rl := a.otelCfg.Runtime.Labels
	out := map[string][]queries.PromResult{}
	for _, r := range res {
		k := r.Metric[rl.App] + "\x00" + r.Metric[rl.Namespace]
		out[k] = append(out[k], r)
	}
	return out
}

// resolvePlace sets where a pair's caller runs: its runtime metrics' topology (and the
// namespace its pods run in), else where its environment runs when that is one place. A
// service that runs in several places is read where the pair's environment runs. envLabel is
// the environment label. Pure.
func resolvePlace(p *dbCallPair, places map[string][]queries.PromResult, envs envTopology, envLabel string) {
	if res := placesOfEnv(places[p.call.Service+"\x00"+p.call.Namespace], p.call.Environment, envs, envLabel); len(res) > 0 {
		p.topology = topologyOf(res)
		p.k8sNs = p.call.Namespace
		p.topologyResolved = true
		return
	}
	if p.call.Environment != "" {
		p.topology = envs.topologyOfEnv(p.call.Environment)
		p.topologyResolved = len(p.topology) > 0
	}
}

// placesOfEnv narrows a service's runtime places to an environment's: those its runtime
// metrics label with it, else those in the topology the environment runs in. All of them when
// neither narrows them (no environment, or nothing matches). Pure.
func placesOfEnv(res []queries.PromResult, env string, envs envTopology, envLabel string) []queries.PromResult {
	if env == "" || len(res) < 2 {
		return res
	}
	var labelled, inTopo []queries.PromResult
	topo := envs.topologyOfEnv(env)
	for _, r := range res {
		if r.Metric[envLabel] == env {
			labelled = append(labelled, r)
		}
		fits := len(topo) > 0
		for l, v := range topo {
			if r.Metric[l] != "" && r.Metric[l] != v {
				fits = false
			}
		}
		if fits {
			inTopo = append(inTopo, r)
		}
	}
	switch {
	case len(labelled) > 0:
		return labelled
	case len(inTopo) > 0:
		return inTopo
	}
	return res
}

// isShortHost: a host name without a domain, which resolves in the caller's namespace.
func isShortHost(addr string) bool { return reK8sName.MatchString(strings.ToLower(addr)) }

// tieUnit is a host as callers in one place reach it.
type tieUnit struct {
	address, system string
	topology        map[string]string
	k8sNs           string
	pairs           []*dbCallPair
}

func (u tieUnit) scope() string {
	var parts []string
	keys := make([]string, 0, len(u.topology))
	for k := range u.topology {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, u.topology[k])
	}
	if u.k8sNs != "" {
		parts = append(parts, "namespace "+u.k8sNs)
	}
	return strings.Join(parts, ", ")
}

// tieUnits groups the pairs by host and place. Pure.
func tieUnits(pairs []*dbCallPair) []*tieUnit {
	byKey := map[string]*tieUnit{}
	var order []string
	for _, p := range pairs {
		ns := ""
		if isShortHost(p.address) {
			ns = p.k8sNs
		}
		k := p.address + "\x00" + p.system + "\x00" + topoKey(p.topology) + "\x00" + ns
		u, ok := byKey[k]
		if !ok {
			u = &tieUnit{address: p.address, system: p.system, topology: p.topology, k8sNs: ns}
			byKey[k] = u
			order = append(order, k)
		}
		u.pairs = append(u.pairs, p)
	}
	out := make([]*tieUnit, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	return out
}

// tieFleet ties each unit to at most one server. stmts are the MySQL hosts' statements by
// address, digests the servers' digests in the tie hour (digestsByServer). Pure.
func tieFleet(units []*tieUnit, f dbFleet, stmts map[string][]TopQuery, digests map[string][]mysqlDigest) []DBHostTie {
	targets := make([]dbTarget, len(f.servers))
	for i, s := range f.servers {
		targets[i] = s.target
	}
	out := make([]DBHostTie, 0, len(units))
	for _, u := range units {
		var calls float64
		for _, p := range u.pairs {
			calls += p.call.Calls
		}
		h := DatabaseHost{System: u.system, Address: u.address, Calls: calls}
		tie := tieHosts([]DatabaseHost{h}, targets, u.topology, u.k8sNs, stmts[u.address], digests)[0]
		ht := DBHostTie{Address: u.address, System: u.system, Scope: u.scope(), Services: []DBServiceCall{}}
		for i := range targets {
			if tie.target == &targets[i] {
				ht.ServerID, ht.ServerName, ht.MatchedBy = f.servers[i].id, firstNonEmpty(f.servers[i].title, f.servers[i].name), hostLevelText(tie.how)
			}
		}
		if ht.ServerID == "" {
			ht.Reason = hostLevelText(tie.reason)
		}
		for _, p := range u.pairs {
			ht.Services = append(ht.Services, p.call)
		}
		sort.Slice(ht.Services, func(i, j int) bool {
			if ht.Services[i].Calls != ht.Services[j].Calls {
				return ht.Services[i].Calls > ht.Services[j].Calls
			}
			return ht.Services[i].Service < ht.Services[j].Service
		})
		out = append(out, ht)
	}
	// A host name (not a short one) is one server: tied to different servers from different
	// places, it is tied to none.
	servers := map[string]map[string]bool{}
	for _, t := range out {
		if t.ServerID != "" && !isShortHost(t.Address) {
			if servers[t.Address] == nil {
				servers[t.Address] = map[string]bool{}
			}
			servers[t.Address][t.ServerID] = true
		}
	}
	for i := range out {
		if ids := servers[out[i].Address]; len(ids) > 1 && out[i].ServerID != "" {
			out[i].ServerID, out[i].ServerName, out[i].MatchedBy = "", "", ""
			out[i].Reason = fmt.Sprintf("Callers in different places tie %s to %d different servers, so it is tied to none.", out[i].Address, len(ids))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ci, cj := hostCalls(out[i]), hostCalls(out[j])
		if ci != cj {
			return ci > cj
		}
		return out[i].Address < out[j].Address
	})
	return out
}

// hostLevelText words a tie rule's text for a host and all its callers instead of one service.
func hostLevelText(s string) string {
	return strings.NewReplacer("this service's", "its callers'", "the service did", "its callers did",
		"the service has", "its callers have", "The app connects", "The callers connect").Replace(s)
}

func hostCalls(t DBHostTie) float64 {
	var c float64
	for _, s := range t.Services {
		c += s.Calls
	}
	return c
}

// queryDBTies reads which services use which servers. api may be nil (no traces: MySQL hosts
// are tied by address or name only).
func (a *App) queryDBTies(ctx context.Context, prom promQuerier, api *tempoAPI, caps queries.Capabilities, env string, from, to time.Time, logger log.Logger) DBTiesResponse {
	now := time.Now()
	if to.After(now) {
		to = now
	}
	resp := DBTiesResponse{Hosts: []DBHostTie{}, Source: "spanmetrics"}
	if prom == nil {
		resp.Note = "metrics datasource not configured"
		return resp
	}
	tieFrom, tieTo := dbTieWindowOf(to, now)
	resp.TieFrom, resp.TieTo = tieFrom.UnixMilli(), tieTo.UnixMilli()
	plan := planSpanMetrics(from, spanMetricsEnd(from, to, now), caps.SpanMetrics.Anchored)

	var (
		wg                                      sync.WaitGroup
		data                                    spanMetricsData
		smFailed                                []string
		fleet                                   dbFleet
		fleetErr, placesErr, envErr, digestsErr error
		placesRes, envRes, digestsRes           []queries.PromResult
	)
	wg.Add(5)
	go func() {
		defer wg.Done()
		if spanMetricsDetected(caps) {
			data, smFailed = runSpanMetricQueries(ctx, prom, a.dbCallQueries(caps, env), plan, logger)
		}
	}()
	go func() {
		defer wg.Done()
		fleet, fleetErr = dbDiscover(ctx, prom, from, to)
	}()
	go func() {
		defer wg.Done()
		placesRes, placesErr = sharedInstant(ctx, prom, a.runtimeTopologyQuery(env), to)
	}()
	go func() {
		defer wg.Done()
		envRes, envErr = sharedInstant(ctx, prom, a.envTopologyQuery(), to)
	}()
	go func() {
		defer wg.Done()
		digestsRes, digestsErr = sharedInstant(ctx, prom, mysqlDigestCallsQuery(promWindow(tieFrom, tieTo)), tieTo)
	}()
	wg.Wait()
	if fleetErr != nil {
		logger.Warn("exporter targets query failed", "error", fleetErr)
		resp.Incomplete = append(resp.Incomplete, "servers")
	}
	// Without where the services run, the ties to in-cluster servers and the environment of each
	// call are guesses: say which part is missing, which also keeps the answer out of the cache.
	if placesErr != nil {
		logger.Warn("runtime topology query failed", "error", placesErr)
		resp.Incomplete = append(resp.Incomplete, "where services run")
	}
	if envErr != nil {
		logger.Warn("environment topology query failed", "error", envErr)
		resp.Incomplete = append(resp.Incomplete, "environments")
	}
	if len(smFailed) > 0 {
		resp.Incomplete = append(resp.Incomplete, "span metrics")
	}
	pairs := a.buildCallPairs(data, plan.coveredSeconds(), caps.SpanMetrics.DurationUnit)
	if len(pairs) == 0 && len(smFailed) == 0 && api != nil {
		tp, err := a.tracePairs(ctx, api, tieFrom, tieTo)
		if err != nil {
			logger.Warn("database calls from traces failed", "error", err)
		} else if len(tp) > 0 {
			pairs, resp.Source = tp, "traces"
		}
	}
	places := a.runtimePlaces(placesRes)
	envs := a.parseEnvTopology(envRes)
	for _, p := range pairs {
		resolvePlace(p, places, envs, a.otelCfg.Labels.DeploymentEnv)
	}
	units := tieUnits(pairs)

	// The MySQL hosts' statements, a few hosts at a time.
	stmts := map[string][]TopQuery{}
	var mu sync.Mutex
	if api != nil {
		sem := make(chan struct{}, dbTieConcurrency)
		var swg sync.WaitGroup
		seen := map[string]bool{}
		traceFailed := false
		for _, u := range units {
			if dbKind(u.system) != "mysql" || seen[u.address] {
				continue
			}
			seen[u.address] = true
			swg.Add(1)
			go func(addr, system string) {
				defer swg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				hs, err := a.hostStatements(ctx, api, addr, system, tieFrom, tieTo)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					logger.Warn("host statements query failed", "host", sanitizeLogValue(addr), "error", err)
					traceFailed = true
					return
				}
				stmts[addr] = statementsOfHost(hs, system)
			}(u.address, u.system)
		}
		swg.Wait()
		if traceFailed {
			resp.Incomplete = append(resp.Incomplete, "statements")
		}
	}
	digests := map[string][]mysqlDigest{}
	if digestsErr != nil {
		logger.Warn("mysql digests query failed", "error", digestsErr)
		resp.Incomplete = append(resp.Incomplete, "MySQL digests")
	} else {
		digests = digestsByServer(digestsRes, fleet)
	}
	resp.Hosts = tieFleet(units, fleet, stmts, digests)
	if api == nil {
		resp.Note = "No traces datasource: MySQL servers are tied only by an address label or an in-cluster name."
	}
	if len(pairs) == 0 && resp.Note == "" {
		resp.Note = "No database client spans in the window: span metrics carry no calls with a database system, so no service is tied to a server."
	}
	return resp
}

func dbTiesCacheKey(orgID, env, tracesUID string, from, to time.Time) string {
	return cacheKey("dbties", orgID, roundedUnix(from), roundedUnix(to), env, tracesUID)
}

// dbTiesCached is the ties for a window, from the response cache or computed (and cached).
// Each call returns its own copy.
func (a *App) dbTiesCached(ctx context.Context, headers http.Header, env, tracesUID string, from, to time.Time) DBTiesResponse {
	var out DBTiesResponse
	data, err := a.respCache.getOrCompute(ctx, dbTiesCacheKey(headers.Get("X-Grafana-Org-Id"), env, tracesUID, from, to), func(ctx context.Context) (any, error) {
		return a.dbTiesAnswer(ctx, headers, env, tracesUID, from, to), nil
	})
	if err != nil || json.Unmarshal(data, &out) != nil {
		return DBTiesResponse{Hosts: []DBHostTie{}, Incomplete: []string{"servers"}}
	}
	return out
}

func (a *App) dbTiesAnswer(ctx context.Context, headers http.Header, env, tracesUID string, from, to time.Time) DBTiesResponse {
	var api *tempoAPI
	if tracesUID != "" && a.settings.TracesDataSource.Allows(tracesUID) {
		api = a.newTempoAPI(ctx, headers, tracesUID)
	}
	logger := log.DefaultLogger.With("handler", "database-ties")
	return a.queryDBTies(ctx, a.dbProm(ctx), api, a.cachedOrDetectCapabilities(ctx), env, from, to, logger)
}

// handleDatabaseTies serves GET /databases/ties?from=&to=&environment=&tracesUid=
func (a *App) handleDatabaseTies(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	headers := req.Header
	a.writeCached(ctx, w, dbTiesCacheKey(headers.Get("X-Grafana-Org-Id"), env, tracesUID, from, to), "querying database ties failed", func(ctx context.Context) (any, error) {
		return a.dbTiesAnswer(ctx, headers, env, tracesUID, from, to), nil
	})
}

// serverServices are the services tied to a server, busiest first, with the hosts they reach it
// by. Pure.
func serverServices(ties DBTiesResponse, id string) ([]DBServiceCall, []DBHostTie) {
	var hosts []DBHostTie
	byKey := map[string]*DBServiceCall{}
	var order []string
	for _, h := range ties.Hosts {
		if h.ServerID != id {
			continue
		}
		hosts = append(hosts, h)
		for _, s := range h.Services {
			k := s.Service + "\x00" + s.Namespace + "\x00" + s.Environment
			c, ok := byKey[k]
			if !ok {
				cp := s
				byKey[k] = &cp
				order = append(order, k)
				continue
			}
			c.Calls += s.Calls
			c.Errors += s.Errors
			c.Rate += s.Rate
			c.P95Ms = math.Max(c.P95Ms, s.P95Ms)
		}
	}
	out := make([]DBServiceCall, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Calls != out[j].Calls {
			return out[i].Calls > out[j].Calls
		}
		return out[i].Service < out[j].Service
	})
	return out, hosts
}
