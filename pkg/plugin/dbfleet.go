package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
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

// The Databases page: every database server the exporters report (mysqld_exporter,
// redis_exporter, CloudNativePG, postgres_exporter: dbpostgres.go), in the manner of an APM
// tool's database monitoring. One row
// per server with its health in words (pills), its throughput, main latency figure and
// connections against the limit, and the services that use it where the tie is certain
// (dbfleet_ties.go).
//
// A server is what its exporter targets report, grouped so that it keeps one identity over the
// window:
//
//   - mysqld_exporter, redis_exporter and postgres_exporter targets are grouped by job, namespace, topology and the
//     pod's workload (the pod name without its ReplicaSet hash or StatefulSet ordinal). An
//     exporter pod that restarts (new instance address) stays the same member, and the pods of
//     a replicated Redis (one exporter sidecar per pod) are the members of one server. A target
//     without a pod, or a pod scraping several targets (a multi-target exporter), is a server of
//     its own.
//   - a CloudNativePG cluster is its pods in a namespace (and Kubernetes cluster, when its
//     series carry it).
//
// Every number is read for all servers at once: one range query (aligned steps, so the metrics
// store caches it) and one instant query per exporter family, grouped by target, attributed to
// servers here.

// Thresholds of the state pills.
const (
	// dbBusyThreadsRunning: MySQL statements executing at once, on average over the window.
	dbBusyThreadsRunning = 12.0
	// dbBusyRedisCPU: Redis runs commands on one thread; this much of a core on average.
	dbBusyRedisCPU = 0.7
	// Connections (clients, backends) against the server's limit.
	dbConnWarn = 0.8
	dbConnBad  = 0.95
	// MySQL row-lock waits: this many seconds waited in the window, or this long per wait.
	dbLockWaitTotalSec = 60.0
	dbLockWaitAvgMs    = 200.0
	dbLockWaitMinCount = 10.0
	// Replication lag peaks.
	dbReplicaLagSec      = 30.0
	dbRedisReplicaLagSec = 10.0
	// Redis memory against maxmemory.
	dbMemWarn = 0.9
	dbMemBad  = 0.98
)

// DBMember is one instance of a database server (an exporter target).
type DBMember struct {
	// Name is the pod (the workload's name for a Deployment's pods), else the target's address.
	Name      string   `json:"name"`
	Instances []string `json:"instances"`
	// Role is primary or replica, when the exporter says.
	Role string `json:"role,omitempty"`
	// Up: the exporter reached the database at the window's end; Reporting: it reported then.
	Up        bool `json:"up"`
	Reporting bool `json:"reporting"`
	// LastSeenMs is the end of the last step the member reported in.
	LastSeenMs int64 `json:"lastSeenMs,omitempty"`
}

// DBState is a condition a server is in, for the pills.
type DBState struct {
	// Kind: down, not-reporting, busy, locks, replica-lagging, replication-stopped,
	// near-max-connections, evicting, near-max-memory, ambiguous.
	Kind string `json:"kind"`
	// Severity is critical, warning or info.
	Severity string `json:"severity"`
	Detail   string `json:"detail"`
}

// DBServerRow is one database server on the Databases page.
type DBServerRow struct {
	// ID names the server in URLs: kind~scope~namespace~name (see serverIDs).
	ID string `json:"id"`
	// Kind is the database (mysql, redis, postgres); Source the exporter it is read from.
	Kind   string `json:"kind"`
	Source string `json:"source,omitempty"`
	// Name is the server's title: the database's address when its exporter says it, else the
	// exporter's job or the CloudNativePG cluster (serverTitles). Not the id's name part.
	Name string `json:"name"`
	// Namespace is the exporter's (or the CloudNativePG cluster's) Kubernetes namespace.
	Namespace string `json:"namespace,omitempty"`
	// Scope is the Kubernetes cluster (or other topology label) its series carry.
	Scope string `json:"scope,omitempty"`
	// Environment is the one environment the services in Scope report, "" when unknown.
	Environment string     `json:"environment,omitempty"`
	Version     string     `json:"version,omitempty"`
	Members     []DBMember `json:"members"`
	Up          bool       `json:"up"`
	States      []DBState  `json:"states"`
	// Throughput is per second (queries, commands or transactions: ThroughputUnit) over the
	// window; ThroughputSeries per step (the response's Times).
	Throughput       *float64   `json:"throughput,omitempty"`
	ThroughputUnit   string     `json:"throughputUnit"`
	ThroughputSeries []*float64 `json:"throughputSeries"`
	// LatencyMs is the main latency figure (LatencyLabel: the average statement or command time,
	// or a Postgres cluster's longest transaction).
	LatencyMs    *float64 `json:"latencyMs,omitempty"`
	LatencyLabel string   `json:"latencyLabel"`
	// Connections is the peak in the window (clients, backends) against MaxConnections.
	Connections      *float64 `json:"connections,omitempty"`
	MaxConnections   *float64 `json:"maxConnections,omitempty"`
	ConnectionsLabel string   `json:"connectionsLabel"`
	// Stats are the server's numbers over the window, as a service's Database tab shows them.
	Stats []ServerStat `json:"stats"`
	// Ambiguous: the metrics cannot tell this server from another of the same name, so no
	// numbers are shown (Note says why).
	Ambiguous bool   `json:"ambiguous,omitempty"`
	Note      string `json:"note,omitempty"`
}

// DatabasesResponse is the /databases payload.
type DatabasesResponse struct {
	Servers []DBServerRow `json:"servers"`
	// Times are the steps' starts (unix ms) the series cover, Seconds their lengths.
	Times   []int64   `json:"times"`
	Seconds []float64 `json:"seconds"`
	StepMs  int64     `json:"stepMs"`
	// UnknownEnvironment counts the servers listed although their environment is unknown (an
	// environment was asked for).
	UnknownEnvironment int    `json:"unknownEnvironment,omitempty"`
	Note               string `json:"note,omitempty"`
	// Incomplete names what did not answer: "servers", "mysql", "redis", "postgres", "series".
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r DatabasesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// ---------------------------------------------------------------------------
// Servers from exporter targets
// ---------------------------------------------------------------------------

// dbServer is one database server: the exporter targets that report it.
type dbServer struct {
	// name is the id's name part (serverIDs), kept as it was so ids stay stable; title is what
	// the pages show (serverTitles).
	id, kind, name, namespace string
	title                     string
	scopeLabel, scope         string
	// fallbackTitle is the title when the series name no database address; addrs are the
	// addresses they do name (targetAddresses).
	fallbackTitle string
	addrs         []string
	// target is the server as one exporter target, for the tie rules (tieHosts) and per-server
	// queries (its selector covers every member).
	target  dbTarget
	members []*dbServerMember
	// discriminator tells the server from another with the same id (pod workload or address).
	discriminator string
	ambiguous     bool
	// current: one of its targets reports at the window's end.
	current bool
}

type dbServerMember struct {
	name      string
	instances []string
}

func (s *dbServer) member(name string) *dbServerMember {
	for _, m := range s.members {
		if m.name == name {
			return m
		}
	}
	m := &dbServerMember{name: name}
	s.members = append(s.members, m)
	return m
}

var (
	// A Deployment's pod: <name>-<ReplicaSet hash>-<suffix>; a DaemonSet's: <name>-<suffix>.
	reDeploymentPod = regexp.MustCompile(`^(.+)-[a-z0-9]{6,10}-[a-z0-9]{5}$`)
	reDaemonSetPod  = regexp.MustCompile(`^(.+)-[a-z0-9]{5}$`)
)

// podWorkload is the workload a pod belongs to (its name without the ordinal or hash), and the
// member name it stands for: the pod itself for a StatefulSet (each ordinal is its own
// instance), the workload for a Deployment's or DaemonSet's pods (a replacement pod is the same
// instance). Pure.
func podWorkload(pod string) (workload, member string) {
	if m := reDeploymentPod.FindStringSubmatch(pod); m != nil {
		return m[1], m[1]
	}
	if m := rePodOrdinal.FindStringSubmatch(pod); m != nil {
		return m[1], pod
	}
	if m := reDaemonSetPod.FindStringSubmatch(pod); m != nil {
		return m[1], m[1]
	}
	return pod, pod
}

// pgScope is the topology label a CloudNativePG series carries, if any. CloudNativePG sets its
// own `cluster` label (the Postgres cluster's name) on some of its metrics, which then hides the
// Kubernetes cluster: a `cluster` equal to the cluster name is not a topology. Pure.
func pgScope(m map[string]string) (label, value string) {
	for _, l := range dbTopologyLabels {
		v := m[l]
		if v == "" || (l == "cluster" && v == pgClusterName(m)) {
			continue
		}
		return l, v
	}
	return "", ""
}

func pgClusterName(m map[string]string) string {
	if n := m["cluster_name"]; n != "" {
		return n
	}
	if mm := rePodOrdinal.FindStringSubmatch(m["pod"]); mm != nil {
		return mm[1]
	}
	return ""
}

// fleetSeriesKey names the exporter target a series comes from: job, instance and topology for
// MySQL and Redis; namespace, pod and instance for CloudNativePG (some of whose metrics carry a
// different `cluster` label than the others). Pure.
func fleetSeriesKey(kind string, m map[string]string) string {
	if kind == "postgres" {
		return "postgres\x00" + m["namespace"] + "\x00" + m["pod"] + "\x00" + m["instance"]
	}
	return kind + "\x00" + m["job"] + "\x00" + m["instance"] + "\x00" + topoKey(m)
}

func shortJob(job string) string {
	if i := strings.LastIndex(job, "/"); i >= 0 {
		return job[i+1:]
	}
	return job
}

func firstRaw(raw []map[string]string, label string) string {
	for _, r := range raw {
		if v := r[label]; v != "" {
			return v
		}
	}
	return ""
}

// dbFleet is the servers of a window and where each target's series belong.
type dbFleet struct {
	servers []*dbServer
	// byKey maps a target (fleetSeriesKey) to its server and member.
	byKey    map[string]*dbServer
	memberOf map[string]string
}

func (f dbFleet) server(id string) *dbServer {
	for _, s := range f.servers {
		if s.id == id {
			return s
		}
	}
	return nil
}

// locate is the server and member of a series of the given kind.
func (f dbFleet) locate(kind string, m map[string]string) (*dbServer, string) {
	k := fleetSeriesKey(kind, m)
	return f.byKey[k], f.memberOf[k]
}

// dbExporterPorts are the ports mysqld_exporter and redis_exporter listen on. A target there is
// the exporter pod's own address; a multi-target exporter's targets carry the database's.
var dbExporterPorts = map[string]string{"mysql": "9104", "redis": "9121", kindPGExporter: "9187"}

// podMoved: a pod scraped at several addresses that are each an IP on the exporter's own port is
// one exporter that came back on a new address (a StatefulSet pod keeps its name across
// restarts), not a multi-target exporter. Pure.
func podMoved(kind string, addrs map[string]bool) bool {
	port := dbExporterPorts[kind]
	if port == "" {
		return false
	}
	for a := range addrs {
		host, p, err := net.SplitHostPort(a)
		if err != nil || p != port || net.ParseIP(host) == nil {
			return false
		}
	}
	return true
}

// discoverServers groups exporter targets (parseExporterTargets) into servers. Pure.
func discoverServers(targets []dbTarget) dbFleet {
	f := dbFleet{byKey: map[string]*dbServer{}, memberOf: map[string]string{}}
	byGroup := map[string]*dbServer{}
	var order []string
	group := func(key string, mk func() *dbServer) *dbServer {
		s, ok := byGroup[key]
		if !ok {
			s = mk()
			byGroup[key] = s
			order = append(order, key)
		}
		return s
	}
	// A pod scraped as more than one target is a multi-target exporter: each target is a server,
	// unless the pod only moved to a new address (podMoved).
	podTargets := map[string]map[string]bool{}
	podKey := func(t *dbTarget, pod string) string {
		return t.kind + "\x00" + t.labels["job"] + "\x00" + topoKey(t.labels) + "\x00" + pod
	}
	for i := range targets {
		t := &targets[i]
		if t.kind == "postgres" {
			continue
		}
		if pod := firstRaw(t.raw, "pod"); pod != "" {
			k := podKey(t, pod)
			if podTargets[k] == nil {
				podTargets[k] = map[string]bool{}
			}
			podTargets[k][t.labels["instance"]] = true
		}
	}
	for i := range targets {
		t := &targets[i]
		if t.kind == "postgres" {
			addPostgresTarget(f, t, group)
			continue
		}
		instance := t.labels["instance"]
		pod := firstRaw(t.raw, "pod")
		base := map[string]string{}
		for k, v := range t.labels {
			if k != "instance" {
				base[k] = v
			}
		}
		key := t.kind + "\x00" + t.labels["job"] + "\x00" + t.labels["namespace"] + "\x00" + topoKey(t.labels)
		memberName, disc := instance, instance
		addrs := podTargets[podKey(t, pod)]
		split := pod == "" || (len(addrs) > 1 && !podMoved(t.kind, addrs))
		if split {
			key += "\x00" + instance
			base["instance"] = instance
		} else {
			workload, m := podWorkload(pod)
			key += "\x00" + workload
			memberName, disc = m, workload
		}
		s := group(key, func() *dbServer {
			sl, sv := scopeOf(t.labels)
			job := shortJob(t.labels["job"])
			if job == "" {
				job = t.kind
			}
			name, title := job, job
			if split {
				name += " " + instance
				title = splitTitle(t.kind, job, instance, pod != "")
			}
			return &dbServer{kind: t.kind, name: name, fallbackTitle: title, namespace: t.labels["namespace"], scopeLabel: sl, scope: sv,
				discriminator: disc, target: dbTarget{kind: t.kind, labels: base, name: name}}
		})
		s.current = s.current || t.current
		m := s.member(memberName)
		if !containsString(m.instances, instance) {
			m.instances = append(m.instances, instance)
		}
		s.target.raw = append(s.target.raw, t.raw...)
		for _, a := range targetAddresses(t) {
			if !containsString(s.addrs, a) {
				s.addrs = append(s.addrs, a)
			}
		}
		k := fleetSeriesKey(t.kind, t.labels)
		f.byKey[k], f.memberOf[k] = s, memberName
	}
	for _, k := range order {
		s := byGroup[k]
		finishServerTarget(s)
		f.servers = append(f.servers, s)
	}
	serverIDs(f.servers)
	serverTitles(f.servers)
	return f
}

// addPostgresTarget files a CloudNativePG target's pods under their server.
func addPostgresTarget(f dbFleet, t *dbTarget, group func(string, func() *dbServer) *dbServer) {
	s := group("postgres\x00"+t.labels["namespace"]+"\x00"+t.labels["cluster_name"]+"\x00"+topoKey(t.labels), func() *dbServer {
		sl, sv := scopeOf(t.labels)
		return &dbServer{kind: "postgres", name: t.labels["cluster_name"], fallbackTitle: t.labels["cluster_name"], namespace: t.labels["namespace"],
			scopeLabel: sl, scope: sv, target: *t, ambiguous: t.ambiguous}
	})
	for _, r := range t.raw {
		pod := r["pod"]
		if pod == "" {
			continue
		}
		m := s.member(pod)
		if inst := r["instance"]; inst != "" && !containsString(m.instances, inst) {
			m.instances = append(m.instances, inst)
		}
		k := fleetSeriesKey("postgres", r)
		f.byKey[k], f.memberOf[k] = s, pod
	}
}

// scopeOf is the first topology label of a target's labels.
func scopeOf(labels map[string]string) (string, string) {
	for _, l := range dbTopologyLabels {
		if v := labels[l]; v != "" {
			return l, v
		}
	}
	return "", ""
}

// finishServerTarget sets the server target's selector: its labels and every member's address.
func finishServerTarget(s *dbServer) {
	sort.Slice(s.members, func(i, j int) bool { return s.members[i].name < s.members[j].name })
	if s.kind == "postgres" {
		return
	}
	var insts []string
	for _, m := range s.members {
		for _, i := range m.instances {
			insts = append(insts, regexp.QuoteMeta(i))
		}
	}
	sort.Strings(insts)
	s.target.selector = selectorOf(s.target.labels)
	if _, ok := s.target.labels["instance"]; !ok && len(insts) > 0 {
		s.target.selector += ", instance=~" + promStr(strings.Join(insts, "|"))
	}
}

var reIDUnsafe = regexp.MustCompile(`[^A-Za-z0-9._:-]+`)

func idSegment(s string) string {
	if s == "" {
		return "_"
	}
	return reIDUnsafe.ReplaceAllString(s, "-")
}

// serverIDs names each server kind~scope~namespace~name, with its pod workload or address
// appended when two servers would share a name. Of servers sharing a name, the one that still
// reports at the window's end keeps the name alone, so its id is the one a window without the
// others gives it (an exporter whose Deployment was renamed keeps its id over a longer window).
// Pure.
func serverIDs(servers []*dbServer) {
	count, current := map[string]int{}, map[string]int{}
	base := func(s *dbServer) string {
		return dbEngine(s.kind) + "~" + idSegment(s.scope) + "~" + idSegment(s.namespace) + "~" + idSegment(s.name)
	}
	for _, s := range servers {
		count[base(s)]++
		if s.current {
			current[base(s)]++
		}
	}
	used := map[string]bool{}
	keepsName := func(s *dbServer) bool {
		b := base(s)
		return count[b] == 1 || (s.current && current[b] == 1)
	}
	for _, s := range servers {
		if keepsName(s) {
			s.id = base(s)
			used[s.id] = true
		}
	}
	for _, s := range servers {
		if keepsName(s) {
			continue
		}
		id := base(s)
		if s.discriminator != "" {
			id += "~" + idSegment(s.discriminator)
		}
		for n := 2; used[id]; n++ {
			id = fmt.Sprintf("%s~%d", base(s), n)
		}
		used[id] = true
		s.id = id
	}
}

// serverTitles names each server for the pages: the database's address when its exporter's
// series name one place (targetAddresses), else its fallback title (the exporter's job, a
// multi-target exporter's target, or the CloudNativePG cluster). Servers of a kind in one
// place (topology and namespace) that would share a title keep their id's name instead, with
// the discriminator when that is shared too. Ids do not change with titles. Pure.
func serverTitles(servers []*dbServer) {
	place := func(s *dbServer, title string) string {
		return dbEngine(s.kind) + "\x00" + s.scope + "\x00" + s.namespace + "\x00" + strings.ToLower(title)
	}
	titles, names := map[string]int{}, map[string]int{}
	for _, s := range servers {
		s.title = firstNonEmpty(oneAddress(s.addrs), s.fallbackTitle, s.name)
		titles[place(s, s.title)]++
		names[place(s, s.name)]++
	}
	for _, s := range servers {
		if titles[place(s, s.title)] < 2 {
			continue
		}
		s.title = s.name
		if names[place(s, s.name)] > 1 && s.discriminator != "" {
			s.title += " " + s.discriminator
		}
	}
}

// splitTitle is the title of a server that is one exporter target. A multi-target exporter's
// target (one of several on a pod, or a database URL) is the database's address. A target at
// the exporter's own address (on its port, or on a host named like its job) names nothing but
// the exporter, so the job alone. Otherwise the labels cannot tell which it is: the job and
// the address. Pure.
func splitTitle(kind, job, instance string, multiTarget bool) string {
	if a := dbAddress(instance); a != "" && (multiTarget || strings.Contains(instance, "://")) {
		return a
	}
	host, port := splitAddress(instance)
	if (port != "" && port == dbExporterPorts[kind]) || strings.EqualFold(host, job) {
		return job
	}
	return job + " " + instance
}

// isDBAddressLabel: a scrape label that holds the database's address by its name: address (a
// relabel copying the target's address into it, docs/configuration.md), addr, or one ending in
// _address or _addr (db_address). Pure.
func isDBAddressLabel(l string) bool {
	return l == "address" || l == "addr" || strings.HasSuffix(l, "_address") || strings.HasSuffix(l, "_addr")
}

// targetAddresses are the database addresses a target's series name: its address labels and
// postgres_exporter's server (pg_static). An address on the exporter's own port is the
// exporter's (a relabel that copied the scrape address), not the database's. Pure.
func targetAddresses(t *dbTarget) []string {
	var out []string
	add := func(v string) {
		a := dbAddress(v)
		if a == "" || containsString(out, a) {
			return
		}
		if _, port := splitAddress(a); port != "" && port == dbExporterPorts[t.kind] {
			return
		}
		out = append(out, a)
	}
	for _, r := range t.raw {
		for l, v := range r {
			if isDBAddressLabel(l) {
				add(v)
			}
		}
	}
	for _, v := range t.serverAddrs {
		add(v)
	}
	sort.Strings(out)
	return out
}

// dbAddress is a label value as a database's address: host and port, without a scheme,
// credentials, path or query. "" when it names no place but the exporter's own (loopback, a
// Unix socket) or nothing. Pure.
func dbAddress(v string) string {
	v = strings.TrimSpace(v)
	if i := strings.Index(v, "://"); i >= 0 {
		v = v[i+3:]
	}
	if i := strings.LastIndex(v, "@"); i >= 0 {
		v = v[i+1:]
	}
	if i := strings.IndexAny(v, "/?"); i >= 0 {
		v = v[:i]
	}
	host, _ := splitAddress(v)
	if host == "" || strings.EqualFold(host, "localhost") {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return ""
	}
	return v
}

// splitAddress is an address's host and port ("" without one). Pure.
func splitAddress(a string) (host, port string) {
	if h, p, err := net.SplitHostPort(a); err == nil {
		return h, p
	}
	return strings.Trim(a, "[]"), ""
}

// oneAddress is the address when addrs name one place, spelled with its port when one of them
// has it; "" when none, or several (members at different addresses, a database that moved in
// the window). Pure.
func oneAddress(addrs []string) string {
	best, host, port := "", "", ""
	for _, a := range addrs {
		h, p := splitAddress(a)
		if (host != "" && !strings.EqualFold(h, host)) || (port != "" && p != "" && p != port) {
			return ""
		}
		host = h
		if p != "" && port == "" {
			port, best = p, a
		} else if best == "" {
			best = a
		}
	}
	return best
}

// serverIDOfTarget is the id of the server a service tab's tied target (one exporter target)
// belongs to, "" when none.
func (f dbFleet) serverIDOfTarget(t *dbTarget) string {
	if t == nil {
		return ""
	}
	if t.kind == "postgres" {
		for _, s := range f.servers {
			if s.kind == "postgres" && s.target.labels["namespace"] == t.labels["namespace"] && s.target.labels["cluster_name"] == t.labels["cluster_name"] &&
				topoKey(s.target.labels) == topoKey(t.labels) {
				return s.id
			}
		}
		return ""
	}
	if s := f.byKey[fleetSeriesKey(t.kind, t.labels)]; s != nil {
		return s.id
	}
	return ""
}

// ---------------------------------------------------------------------------
// Environments
// ---------------------------------------------------------------------------

// runtimeMetricNames matches the series the services' own processes export: they carry the
// services' environment and the topology they run in.
const runtimeMetricNames = `target_info|jvm_.*|nodejs_.*|process_.*|go_.*|python_.*|dotnet_.*`

// envTopologyQuery lists which environments run in which topology (Kubernetes cluster).
func (a *App) envTopologyQuery() string {
	env := a.otelCfg.Labels.DeploymentEnv
	return fmt.Sprintf(`count by (%s, %s) ({__name__=~"%s", %s!=""})`, strings.Join(dbTopologyLabels, ", "), env, runtimeMetricNames, env)
}

// envTopology maps topology label and value to the environments seen there, and each
// environment to its topology values.
type envTopology struct {
	envsAt  map[string]map[string]bool // label\x00value → environments
	topoFor map[string]map[string]map[string]bool
}

func (a *App) parseEnvTopology(res []queries.PromResult) envTopology {
	et := envTopology{envsAt: map[string]map[string]bool{}, topoFor: map[string]map[string]map[string]bool{}}
	envLabel := a.otelCfg.Labels.DeploymentEnv
	for _, r := range res {
		env := r.Metric[envLabel]
		if env == "" {
			continue
		}
		for _, l := range dbTopologyLabels {
			v := r.Metric[l]
			if v == "" {
				continue
			}
			k := l + "\x00" + v
			if et.envsAt[k] == nil {
				et.envsAt[k] = map[string]bool{}
			}
			et.envsAt[k][env] = true
			if et.topoFor[env] == nil {
				et.topoFor[env] = map[string]map[string]bool{}
			}
			if et.topoFor[env][l] == nil {
				et.topoFor[env][l] = map[string]bool{}
			}
			et.topoFor[env][l][v] = true
		}
	}
	return et
}

// envOf is the one environment that runs where a server's exporter is, "" when none or several.
func (et envTopology) envOf(label, value string) string {
	if label == "" {
		return ""
	}
	envs := et.envsAt[label+"\x00"+value]
	if len(envs) != 1 {
		return ""
	}
	for e := range envs {
		return e
	}
	return ""
}

// topologyOfEnv is where an environment runs: each topology label with one value.
func (et envTopology) topologyOfEnv(env string) map[string]string {
	out := map[string]string{}
	for l, vals := range et.topoFor[env] {
		if len(vals) == 1 {
			for v := range vals {
				out[l] = v
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Queries
// ---------------------------------------------------------------------------

// dbMemberBy are the labels the fleet queries keep: enough to find each series' target.
var dbMemberBy = strings.Join(append([]string{"job", "instance", "namespace", "pod", "cluster_name"}, dbTopologyLabels...), ", ")

// dbStatLabel tags each leg of a batched query with the number it reads.
const dbStatLabel = "apm_s"

func dbLegs(exprs []statExpr) string {
	parts := make([]string, 0, len(exprs))
	for _, e := range exprs {
		parts = append(parts, tagSeries(e.expr, dbStatLabel, e.key))
	}
	return strings.Join(parts, " or ")
}

// upNowExprs read whether each target's exporter reached its database at the window's end (the
// query's time), one leg per family (up_now_<kind>): absent when a target no longer reports.
func upNowExprs() []statExpr {
	leg := func(metric string) string {
		return fmt.Sprintf(`max by (%s) (last_over_time(%s[5m]))`, dbMemberBy, metric)
	}
	return []statExpr{
		{"up_now_mysql", leg("mysql_up")},
		{"up_now_redis", leg("redis_up")},
		{"up_now_postgres", leg("cnpg_collector_up")},
		{"up_now_" + kindPGExporter, leg("pg_up")},
	}
}

// windowFn is a range function over w, anchored (exact counts) for increase when asked.
func windowFn(fn, metric, sel, w string, anchored bool) string {
	r := "[" + w + "]"
	if fn == "increase" && anchored {
		r += " anchored"
	}
	return fn + "(" + metric + sel + r + ")"
}

// mysqlWindowExprs read every MySQL target's numbers over w (the window, or one step of it),
// grouped by target. sel narrows them to one server ("" for all). The keys are
// mysqlServerStats' where it reads them.
func mysqlWindowExprs(sel, w string, anchored bool) []statExpr {
	by := dbMemberBy
	s := "{" + sel + "}"
	f := func(agg, fn, metric string) string {
		return fmt.Sprintf(`%s by (%s) (%s)`, agg, by, windowFn(fn, metric, s, w, anchored))
	}
	or := func(agg, fn, a, b string) string {
		return fmt.Sprintf(`%s by (%s) (%s(%s%s[%s]) or %s(%s%s[%s]))`, agg, by, fn, a, s, w, fn, b, s, w)
	}
	return []statExpr{
		{"up_min", f("min", "min_over_time", "mysql_up")},
		{"threads_running_avg", f("max", "avg_over_time", "mysql_global_status_threads_running")},
		{"threads_running_max", f("max", "max_over_time", "mysql_global_status_threads_running")},
		{"connections_max", f("max", "max_over_time", "mysql_global_status_threads_connected")},
		{"max_connections", f("max", "max_over_time", "mysql_global_variables_max_connections")},
		{"queries", f("sum", "increase", "mysql_global_status_queries")},
		{"slow_queries", f("sum", "increase", "mysql_global_status_slow_queries")},
		{"row_lock_waits", f("sum", "increase", "mysql_global_status_innodb_row_lock_waits")},
		{"row_lock_time_ms", f("sum", "increase", "mysql_global_status_innodb_row_lock_time")},
		{"row_lock_current_max", f("max", "max_over_time", "mysql_global_status_innodb_row_lock_current_waits")},
		{"bp_reads", f("sum", "increase", "mysql_global_status_innodb_buffer_pool_reads")},
		{"bp_requests", f("sum", "increase", "mysql_global_status_innodb_buffer_pool_read_requests")},
		{"aborted_connects", f("sum", "increase", "mysql_global_status_aborted_connects")},
		{"read_only", f("max", "max_over_time", "mysql_global_variables_read_only")},
		{"replica_io", or("min", "min_over_time", "mysql_slave_status_replica_io_running", "mysql_slave_status_slave_io_running")},
		{"replica_sql", or("min", "min_over_time", "mysql_slave_status_replica_sql_running", "mysql_slave_status_slave_sql_running")},
		{"replica_io_max", or("max", "max_over_time", "mysql_slave_status_replica_io_running", "mysql_slave_status_slave_io_running")},
		{"replica_lag_max", or("max", "max_over_time", "mysql_slave_status_seconds_behind_source", "mysql_slave_status_seconds_behind_master")},
		{"stmt_secs", f("sum", "increase", "mysql_perf_schema_events_statements_seconds_total")},
		{"stmt_calls", f("sum", "increase", "mysql_perf_schema_events_statements_total")},
		{"uptime", f("max", "last_over_time", "mysql_global_status_uptime")},
		{"version", fmt.Sprintf(`max by (%s, version) (last_over_time(mysql_version_info%s[%s]))`, by, s, w)},
	}
}

func redisWindowExprs(sel, w string, anchored bool) []statExpr {
	by := dbMemberBy
	s := "{" + sel + "}"
	f := func(agg, fn, metric string) string {
		return fmt.Sprintf(`%s by (%s) (%s)`, agg, by, windowFn(fn, metric, s, w, anchored))
	}
	cpu := func(a, b string) string {
		return fmt.Sprintf(`(sum by (%[1]s) (rate(%[2]s%[4]s[%[5]s])) + sum by (%[1]s) (rate(%[3]s%[4]s[%[5]s])))`, by, a, b, s, w)
	}
	return []statExpr{
		{"up_min", f("min", "min_over_time", "redis_up")},
		{"ops_all", f("sum", "increase", "redis_commands_processed_total")},
		{"cmd_secs_all", f("sum", "increase", "redis_commands_duration_seconds_total")},
		{"cmd_calls_all", f("sum", "increase", "redis_commands_total")},
		{"hits", f("sum", "increase", "redis_keyspace_hits_total")},
		{"misses", f("sum", "increase", "redis_keyspace_misses_total")},
		{"mem_used_max", f("max", "max_over_time", "redis_memory_used_bytes")},
		{"mem_max", f("max", "max_over_time", "redis_memory_max_bytes")},
		{"frag", f("max", "last_over_time", "redis_mem_fragmentation_ratio")},
		{"evicted", f("sum", "increase", "redis_evicted_keys_total")},
		{"expired", f("sum", "increase", "redis_expired_keys_total")},
		{"clients_max", f("max", "max_over_time", "redis_connected_clients")},
		{"maxclients", f("max", "max_over_time", "redis_config_maxclients")},
		{"blocked_max", f("max", "max_over_time", "redis_blocked_clients")},
		{"rejected", f("sum", "increase", "redis_rejected_connections_total")},
		{"slowlog_new", f("sum", "increase", "redis_slowlog_last_id")},
		{"slow_last_s", f("max", "max_over_time", "redis_last_slow_execution_duration_seconds")},
		{"cpu", cpu("redis_cpu_sys_main_thread_seconds_total", "redis_cpu_user_main_thread_seconds_total") + " or " +
			cpu("redis_cpu_sys_seconds_total", "redis_cpu_user_seconds_total")},
		{"link_min", f("min", "min_over_time", "redis_master_link_up")},
		{"replica_lag_max", f("max", "max_over_time", "redis_connected_slave_lag_seconds")},
		{"keys", f("sum", "last_over_time", "redis_db_keys")},
		{"uptime", f("max", "last_over_time", "redis_uptime_in_seconds")},
		{"version", fmt.Sprintf(`max by (%s, redis_version) (last_over_time(redis_instance_info%s[%s]))`, by, s, w)},
	}
}

// postgresWindowExprs read every Postgres target of one family (src) over w: step is the
// subquery step for the peaks of sums (backends). The keys are postgresServerStats'.
func postgresWindowExprs(src pgSource, w, step string, anchored bool) []statExpr {
	by := dbMemberBy
	sel := ""
	f := func(agg, fn string, m pgMetric) string {
		return fmt.Sprintf(`%s by (%s) (%s)`, agg, by, windowFn(fn, m.name, m.braces(sel), w, anchored))
	}
	peak := func(m pgMetric) string {
		return fmt.Sprintf(`max_over_time(sum by (%s) (%s)[%s:%s])`, by, m.in(sel), w, step)
	}
	exprs := []statExpr{
		// cnpg_collector_up may carry another `cluster` label than the rest: it is found by pod and
		// address (fleetSeriesKey), and read without the server's topology matcher.
		{"up_min", f("min", "min_over_time", src.up)},
		{"backends_max", peak(src.backends)},
	}
	if src.waiting.name != "" {
		exprs = append(exprs, statExpr{"waiting_max", peak(src.waiting)})
	}
	return append(exprs,
		statExpr{"max_tx_s", f("max", "max_over_time", src.maxTx)},
		statExpr{"max_connections", f("max", "max_over_time", src.maxConn)},
		statExpr{"blks_hit", f("sum", "increase", src.blksHit)},
		statExpr{"blks_read", f("sum", "increase", src.blksRead)},
		statExpr{"commits", f("sum", "increase", src.commits)},
		statExpr{"rollbacks", f("sum", "increase", src.rollbacks)},
		statExpr{"deadlocks", f("sum", "increase", src.deadlocks)},
		statExpr{"temp_bytes", f("sum", "increase", src.tempBytes)},
		statExpr{"repl_lag_max", f("max", "max_over_time", src.replLag)},
		statExpr{"in_recovery", f("max", "last_over_time", src.inRecovery)},
		statExpr{"db_size", f("sum", "last_over_time", src.dbSize)},
		statExpr{"version", fmt.Sprintf(`max by (%s, %s) (last_over_time(%s[%s]))`, by, src.versionLabel, src.version.in(sel), w)},
	)
}

// fleetRangeExprs read each target's throughput and up per step (one range query for every
// server): step is the range of each point, anchored when the store counts exactly.
func fleetRangeExprs(step time.Duration, anchored bool) []statExpr {
	by := dbMemberBy
	inc := rangeSel(step, anchored)
	plain := rangeSel(step, false)
	return []statExpr{
		{"mysql_tp", fmt.Sprintf(`sum by (%s) (increase(mysql_global_status_queries%s))`, by, inc)},
		{"mysql_up", fmt.Sprintf(`min by (%s) (min_over_time(mysql_up%s))`, by, plain)},
		{"redis_tp", fmt.Sprintf(`sum by (%s) (increase(redis_commands_processed_total%s))`, by, inc)},
		{"redis_up", fmt.Sprintf(`min by (%s) (min_over_time(redis_up%s))`, by, plain)},
		{"redis_role", fmt.Sprintf(`max by (%s, role) (max_over_time(redis_instance_info%s))`, by, plain)},
		{"pg_tp", fmt.Sprintf(`sum by (%[1]s) (increase(cnpg_pg_stat_database_xact_commit%[2]s)) + sum by (%[1]s) (increase(cnpg_pg_stat_database_xact_rollback%[2]s))`, by, inc)},
		{"pg_up", fmt.Sprintf(`min by (%s, role) (min_over_time(cnpg_collector_up%s))`, by, plain)},
		{"pgx_tp", fmt.Sprintf(`sum by (%[1]s) (increase(pg_stat_database_xact_commit%[2]s)) + sum by (%[1]s) (increase(pg_stat_database_xact_rollback%[2]s))`, by, inc)},
		{"pgx_up", fmt.Sprintf(`min by (%s) (min_over_time(pg_up%s))`, by, plain)},
	}
}

// kindOfLeg is the exporter family a range leg reads.
func kindOfLeg(key string) string {
	switch {
	case strings.HasPrefix(key, "mysql_"):
		return "mysql"
	case strings.HasPrefix(key, "redis_"):
		return "redis"
	case strings.HasPrefix(key, "pg_"):
		return "postgres"
	case strings.HasPrefix(key, "pgx_"):
		return kindPGExporter
	}
	return ""
}

// ---------------------------------------------------------------------------
// The list
// ---------------------------------------------------------------------------

// dbFleetPlan is the steps a window's series are read in: whole steps on step boundaries (the
// span-metric plan's, so the metrics store's cache splits them the same way).
func dbFleetPlan(caps queries.Capabilities, from, to time.Time) smPlan {
	return planSpanMetrics(from.Truncate(time.Second), spanMetricsEnd(from, to, time.Now()).Truncate(time.Second), caps.SpanMetrics.Anchored)
}

// planSeries reads legs over a plan's buckets: one range query over the whole steps (aligned,
// so the metrics store caches it) and one instant query per partial end (the same legs over the
// part's length, at its end). legs builds the legs for a range length. Every result has its
// points in Values, each at the end of its bucket. Shared through the page-load memo: the
// results are new values, but their label maps are the memo's and must not be modified.
func planSeries(ctx context.Context, prom promQuerier, legs func(rng time.Duration) string, p smPlan) ([]queries.PromResult, error) {
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		out   []queries.PromResult
		first error
	)
	keep := func(res []queries.PromResult, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			if first == nil {
				first = err
			}
			return
		}
		out = append(out, res...)
	}
	if !p.first.IsZero() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			keep(sharedRange(ctx, prom, legs(p.step), p))
		}()
	}
	for _, part := range p.parts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := sharedInstant(ctx, prom, legs(part.dur), part.end)
			points := make([]queries.PromResult, 0, len(res))
			for _, r := range res {
				v := strconv.FormatFloat(r.Value.Float(), 'g', -1, 64)
				points = append(points, queries.PromResult{Metric: r.Metric, Values: []queries.PromValue{queries.NewPromValue(float64(part.end.Unix()), v)}})
			}
			keep(points, err)
		}()
	}
	wg.Wait()
	return out, first
}

// dbInstantWindow: a window this short is read in one instant query (its samples are few);
// a longer one in steps the metrics store splits by day and caches (dbWindowQuery).
const dbInstantWindow = 6 * time.Hour

// dbWindowPlan is the steps a long window's totals are read in: whole hours up to two days,
// whole days beyond (few points, as each statement digest or table is a series of its own),
// with the partial ends. ok is false for a window read in one instant query.
func dbWindowPlan(caps queries.Capabilities, from, to time.Time) (smPlan, bool) {
	to = spanMetricsEnd(from, to, time.Now())
	if to.Sub(from) <= dbInstantWindow {
		return smPlan{}, false
	}
	step := time.Hour
	if to.Sub(from) > 48*time.Hour {
		step = 24 * time.Hour
	}
	p := planSteps(from.Truncate(time.Second), to.Truncate(time.Second), step)
	p.anchored = caps.SpanMetrics.Anchored
	return p, true
}

// dbPeakResolution is the resolution of the subqueries that find a sum's peak (Postgres
// backends): a minute for a window read in one instant query, five minutes per step beyond.
func dbPeakResolution(from, to time.Time) string {
	if to.Sub(from) <= dbInstantWindow {
		return "60s"
	}
	return "300s"
}

// dbWindowQuery reads a window's totals per series: legs(w) over the whole window at its end,
// or for a long window over each step and partial end (planSeries) reduced per series: reduce
// names each series' reduction (reduceWindow). Never modify the label maps it returns.
func dbWindowQuery(ctx context.Context, prom promQuerier, legs func(w string) string, reduce func(m map[string]string) string,
	caps queries.Capabilities, from, to time.Time) ([]queries.PromResult, error) {
	plan, stepped := dbWindowPlan(caps, from, to)
	if !stepped {
		return sharedInstant(ctx, prom, legs(promWindow(from, to)), to)
	}
	res, err := planSeries(ctx, prom, func(rng time.Duration) string { return legs(fmt.Sprintf("%ds", int64(rng/time.Second))) }, plan)
	if err != nil {
		return nil, err
	}
	return reduceWindow(res, plan.buckets(), reduce, plan.to), nil
}

// dbWindowSeconds is how many seconds of [from, to] dbWindowQuery's counts cover: the range
// selector's length, or for a long window its steps and the partial ends it keeps.
func dbWindowSeconds(caps queries.Capabilities, from, to time.Time) float64 {
	if plan, stepped := dbWindowPlan(caps, from, to); stepped {
		return plan.coveredSeconds()
	}
	return float64(promWindowSeconds(from, to))
}

// reduceWindow turns each series' points over the buckets into one value at `at`: the sum
// (counts), min, max, avg (weighted by the buckets' lengths) or last, as reduce says. A series
// answered by the range query and by a partial end's instant query is one series. Pure.
func reduceWindow(res []queries.PromResult, buckets []smBucket, reduce func(m map[string]string) string, at time.Time) []queries.PromResult {
	secs := make(map[int64]float64, len(buckets))
	for _, b := range buckets {
		secs[b.endMs] = float64(b.endMs-b.startMs) / 1000
	}
	type acc struct {
		m                          map[string]string
		sum, wsum, w, lo, hi, last float64
		lastAt                     int64
		n                          int
	}
	byKey := map[string]*acc{}
	var order []string
	for _, r := range res {
		k := labelsKey(r.Metric)
		a, ok := byKey[k]
		if !ok {
			a = &acc{m: r.Metric, lo: math.Inf(1), hi: math.Inf(-1), lastAt: math.MinInt64}
			byKey[k] = a
			order = append(order, k)
		}
		for _, p := range r.Values {
			v := p.Float()
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			t := p.Timestamp() * 1000
			a.n++
			a.sum += v
			a.lo, a.hi = math.Min(a.lo, v), math.Max(a.hi, v)
			if t >= a.lastAt {
				a.last, a.lastAt = v, t
			}
			if s := secs[t]; s > 0 {
				a.wsum += v * s
				a.w += s
			}
		}
	}
	out := make([]queries.PromResult, 0, len(order))
	for _, k := range order {
		a := byKey[k]
		if a.n == 0 {
			continue
		}
		var v float64
		switch reduce(a.m) {
		case "sum":
			v = a.sum
		case "min":
			v = a.lo
		case "avg":
			v = a.sum / float64(a.n)
			if a.w > 0 {
				v = a.wsum / a.w
			}
		case "last":
			v = a.last
		default:
			v = a.hi
		}
		out = append(out, queries.PromResult{Metric: a.m, Value: queries.NewPromValue(float64(at.Unix()), strconv.FormatFloat(v, 'g', -1, 64))})
	}
	return out
}

// statReducer reads a series' reduction from the leg it answers (the label that tags it).
func statReducer(label string, by func(key string) string) func(m map[string]string) string {
	return func(m map[string]string) string { return by(m[label]) }
}

// dbReducer is how a window number of the fleet's legs reduces over the steps.
func dbReducer(key string) string {
	switch key {
	case "threads_running_avg", "cpu":
		return "avg"
	case "frag", "keys", "uptime", "db_size", "in_recovery", "version", "db_keys", "db_expiring", "db_ttl":
		return "last"
	}
	if strings.HasPrefix(key, "cmd_") {
		return "sum"
	}
	return dbAggregate(key)
}

// sharedInstant runs an instant query through the page-load memo (spanMetricsAnswers), so the
// list, a server's page and the ties read one answer. Never modify what it returns.
func sharedInstant(ctx context.Context, prom promQuerier, expr string, at time.Time) ([]queries.PromResult, error) {
	key := ""
	if memo := spanMetricsMemoKey(ctx, prom); memo != "" {
		key = memo + "|db|instant|" + expr + "|" + strconv.FormatInt(at.Unix(), 10)
	}
	return spanMetricsAnswers.do(ctx, key, func(ctx context.Context) ([]queries.PromResult, error) {
		return querySpanMetrics(ctx, func() ([]queries.PromResult, error) { return prom.InstantQuery(ctx, expr, at) })
	})
}

// sharedRange is sharedInstant for a range query over the plan's whole steps.
func sharedRange(ctx context.Context, prom promQuerier, expr string, p smPlan) ([]queries.PromResult, error) {
	if p.first.IsZero() {
		return nil, nil
	}
	key := ""
	if memo := spanMetricsMemoKey(ctx, prom); memo != "" {
		key = memo + "|db|range|" + expr + "|" + strconv.FormatInt(p.first.Unix(), 10) + "|" + strconv.FormatInt(p.last.Unix(), 10) + "|" + p.step.String()
	}
	return spanMetricsAnswers.do(ctx, key, func(ctx context.Context) ([]queries.PromResult, error) {
		return querySpanMetrics(ctx, func() ([]queries.PromResult, error) { return prom.RangeQuery(ctx, expr, p.first, p.last, p.step) })
	})
}

// dbFleetSnapshot is what the list's queries returned.
type dbFleetSnapshot struct {
	fleet   dbFleet
	plan    smPlan
	buckets []smBucket
	envs    envTopology
	window  map[string][]queries.PromResult // kind → the window query's series
	// windowSec is how many seconds the window query's counts cover (dbWindowSeconds), which
	// can differ from the steps' (the plan drops a short head or tail): a count over it is per
	// second by it. 0 reads it from the plan's from and to.
	windowSec  float64
	upNow      []queries.PromResult // up_now_<kind> at the window's end
	series     []queries.PromResult
	incomplete []string
}

// dbDiscover reads the window's exporter targets and groups them into servers.
func dbDiscover(ctx context.Context, prom promQuerier, from, to time.Time) (dbFleet, error) {
	res, err := sharedInstant(ctx, prom, exporterTargetsQuery(promWindow(from, to)), to)
	if err != nil {
		return dbFleet{}, err
	}
	return discoverServers(parseExporterTargets(res)), nil
}

// fleetSnapshot runs the list's queries in parallel: the targets, where environments run, each
// family's window numbers and the per-step series.
func (a *App) fleetSnapshot(ctx context.Context, prom promQuerier, caps queries.Capabilities, from, to time.Time, logger log.Logger) dbFleetSnapshot {
	if now := time.Now(); to.After(now) {
		to = now
	}
	snap := dbFleetSnapshot{plan: dbFleetPlan(caps, from, to), window: map[string][]queries.PromResult{}, windowSec: dbWindowSeconds(caps, from, to)}
	snap.buckets = snap.plan.buckets()
	anchored := caps.SpanMetrics.Anchored
	sub := dbPeakResolution(from, to)
	var mu sync.Mutex
	var wg sync.WaitGroup
	fail := func(what string, err error) {
		logger.Warn("database fleet query failed", "part", what, "error", err)
		mu.Lock()
		snap.incomplete = append(snap.incomplete, what)
		mu.Unlock()
	}
	wg.Add(8)
	go func() {
		defer wg.Done()
		f, err := dbDiscover(ctx, prom, from, to)
		if err != nil {
			fail("servers", err)
			return
		}
		snap.fleet = f
	}()
	go func() {
		defer wg.Done()
		res, err := sharedInstant(ctx, prom, a.envTopologyQuery(), to)
		if err != nil {
			// Without it every server reads as "no environment" and an environment filter lets
			// all of them through: say so, and keep the answer out of the cache.
			fail("environments", err)
			return
		}
		snap.envs = a.parseEnvTopology(res)
	}()
	go func() {
		defer wg.Done()
		res, err := sharedInstant(ctx, prom, dbLegs(upNowExprs()), to)
		if err != nil {
			fail("servers", err)
			return
		}
		snap.upNow = res
	}()
	for _, k := range []struct {
		kind, part string
		legs       func(w string) []statExpr
	}{
		{"mysql", "mysql", func(w string) []statExpr { return mysqlWindowExprs("", w, anchored) }},
		{"redis", "redis", func(w string) []statExpr { return redisWindowExprs("", w, anchored) }},
		{"postgres", "postgres", func(w string) []statExpr { return postgresWindowExprs(cnpgSource, w, sub, anchored) }},
		{kindPGExporter, "postgres_exporter", func(w string) []statExpr { return postgresWindowExprs(pgExporterSource, w, sub, anchored) }},
	} {
		go func() {
			defer wg.Done()
			res, err := dbWindowQuery(ctx, prom, func(w string) string { return dbLegs(k.legs(w)) }, statReducer(dbStatLabel, dbReducer), caps, from, to)
			if err != nil {
				fail(k.part, err)
				return
			}
			mu.Lock()
			snap.window[k.kind] = res
			mu.Unlock()
		}()
	}
	go func() {
		defer wg.Done()
		res, err := planSeries(ctx, prom, func(rng time.Duration) string { return dbLegs(fleetRangeExprs(rng, snap.plan.anchored)) }, snap.plan)
		if err != nil {
			fail("series", err)
			return
		}
		snap.series = res
	}()
	wg.Wait()
	sort.Strings(snap.incomplete)
	return snap
}

// serverAcc collects a server's numbers while the series are read.
type serverAcc struct {
	s *dbServer
	// vals are the window numbers per member.
	vals map[string]map[string]float64
	// version per member; role per member and step.
	version map[string]string
	// per member: throughput, up (min) and role per step; primary marks the steps it was the
	// primary in at any time (a failover inside a step leaves both members a role each).
	tp, up  map[string][]*float64
	role    map[string][]string
	primary map[string][]bool
}

func newServerAcc(s *dbServer) *serverAcc {
	return &serverAcc{s: s, vals: map[string]map[string]float64{}, version: map[string]string{},
		tp: map[string][]*float64{}, up: map[string][]*float64{}, role: map[string][]string{}, primary: map[string][]bool{}}
}

// dbAggregate is how a window number of two instances of one member (or two members) combine.
func dbAggregate(key string) string {
	switch {
	case strings.HasSuffix(key, "_min") || key == "replica_io" || key == "replica_sql" || key == "link_min":
		return "min"
	case key == "queries" || key == "slow_queries" || key == "row_lock_waits" || key == "row_lock_time_ms" ||
		key == "bp_reads" || key == "bp_requests" || key == "aborted_connects" || key == "stmt_secs" || key == "stmt_calls" ||
		key == "ops_all" || key == "cmd_secs_all" || key == "cmd_calls_all" || key == "hits" || key == "misses" ||
		key == "evicted" || key == "expired" || key == "rejected" || key == "slowlog_new" ||
		key == "blks_hit" || key == "blks_read" || key == "commits" || key == "rollbacks" || key == "deadlocks" || key == "temp_bytes":
		return "sum"
	}
	return "max"
}

func combine(vals map[string]float64, key string, v float64) {
	cur, ok := vals[key]
	if !ok {
		vals[key] = v
		return
	}
	switch dbAggregate(key) {
	case "min":
		vals[key] = math.Min(cur, v)
	case "sum":
		vals[key] = cur + v
	default:
		vals[key] = math.Max(cur, v)
	}
}

// accumulate files the snapshot's series under their servers. Pure.
func (snap dbFleetSnapshot) accumulate() map[*dbServer]*serverAcc {
	accs := map[*dbServer]*serverAcc{}
	acc := func(s *dbServer) *serverAcc {
		a, ok := accs[s]
		if !ok {
			a = newServerAcc(s)
			accs[s] = a
		}
		return a
	}
	for kind, res := range snap.window {
		for _, r := range res {
			s, member := snap.fleet.locate(kind, r.Metric)
			if s == nil {
				continue
			}
			a := acc(s)
			key := r.Metric[dbStatLabel]
			if key == "version" {
				a.version[member] = firstNonEmpty(r.Metric["version"], r.Metric["redis_version"], r.Metric["full"], pgVersion(r.Metric))
				continue
			}
			v := r.Value.Float()
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if a.vals[member] == nil {
				a.vals[member] = map[string]float64{}
			}
			combine(a.vals[member], key, v)
		}
	}
	for _, r := range snap.upNow {
		kind := strings.TrimPrefix(r.Metric[dbStatLabel], "up_now_")
		s, member := snap.fleet.locate(kind, r.Metric)
		v := r.Value.Float()
		if s == nil || math.IsNaN(v) {
			continue
		}
		a := acc(s)
		if a.vals[member] == nil {
			a.vals[member] = map[string]float64{}
		}
		combine(a.vals[member], "up_now", v)
	}
	index := map[int64]int{}
	for i, b := range snap.buckets {
		index[b.endMs] = i
	}
	for _, r := range snap.series {
		key := r.Metric[dbStatLabel]
		s, member := snap.fleet.locate(kindOfLeg(key), r.Metric)
		if s == nil {
			continue
		}
		a := acc(s)
		for _, p := range r.Values {
			i, ok := index[p.Timestamp()*1000]
			v := p.Float()
			if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			switch {
			case strings.HasSuffix(key, "_tp"):
				addStep(a.tp, member, i, len(snap.buckets), v, false)
			case strings.HasSuffix(key, "_up"):
				addStep(a.up, member, i, len(snap.buckets), v, true)
				if role := r.Metric["role"]; role != "" {
					a.setRole(member, i, len(snap.buckets), role)
				}
			case key == "redis_role" && v >= 1:
				a.setRole(member, i, len(snap.buckets), r.Metric["role"])
			}
		}
	}
	return accs
}

func addStep(m map[string][]*float64, member string, i, n int, v float64, isMin bool) {
	if m[member] == nil {
		m[member] = make([]*float64, n)
	}
	cur := m[member][i]
	switch {
	case cur == nil:
		x := v
		m[member][i] = &x
	case isMin:
		x := math.Min(*cur, v)
		m[member][i] = &x
	default:
		x := *cur + v
		m[member][i] = &x
	}
}

// setRole records a member's role in step i, and marks the step when it was the primary.
func (a *serverAcc) setRole(member string, i, n int, role string) {
	if a.role[member] == nil {
		a.role[member] = make([]string, n)
	}
	role = normalizeRole(role)
	a.role[member][i] = role
	if role == "primary" {
		if a.primary[member] == nil {
			a.primary[member] = make([]bool, n)
		}
		a.primary[member][i] = true
	}
}

func normalizeRole(role string) string {
	switch strings.ToLower(role) {
	case "master", "primary":
		return "primary"
	case "slave", "replica":
		return "replica"
	}
	return role
}

var dbThroughputUnits = map[string]string{"mysql": "queries/s", "redis": "commands/s", "postgres": "transactions/s"}
var dbLatencyLabels = map[string]string{"mysql": "Avg statement", "redis": "Avg command", "postgres": "Longest transaction"}
var dbConnectionLabels = map[string]string{"mysql": "Connections", "redis": "Clients", "postgres": "Backends"}

// buildFleetRows turns a snapshot into rows, worst first. env is the environment asked for.
// Pure, for tests.
func buildFleetRows(snap dbFleetSnapshot, env string) ([]DBServerRow, int) {
	accs := snap.accumulate()
	windowSec := 0.0
	for _, b := range snap.buckets {
		windowSec += float64(b.endMs-b.startMs) / 1000
	}
	if windowSec <= 0 {
		windowSec = math.Max(1, snap.plan.to.Sub(snap.plan.from).Seconds())
	}
	countSec := snap.windowSec
	if countSec <= 0 {
		countSec = float64(promWindowSeconds(snap.plan.from, snap.plan.to))
	}
	rows := make([]DBServerRow, 0, len(snap.fleet.servers))
	unknownEnv := 0
	for _, s := range snap.fleet.servers {
		row := fleetRow(s, accs[s], snap, windowSec, countSec)
		if env != "" {
			switch {
			case row.Environment == "":
				unknownEnv++
			case !envListed(env, row.Environment):
				continue
			}
		}
		rows = append(rows, row)
	}
	sortFleetRows(rows)
	return rows, unknownEnv
}

// fleetRow is one server's row. windowSec is the steps' seconds (the series' counts are over
// them), countSec the window query's (its counts are over them).
func fleetRow(s *dbServer, a *serverAcc, snap dbFleetSnapshot, windowSec, countSec float64) DBServerRow {
	engine := dbEngine(s.kind)
	row := DBServerRow{ID: s.id, Kind: engine, Source: dbSources[s.kind], Name: firstNonEmpty(s.title, s.name), Namespace: s.namespace, Scope: s.scope,
		Environment: snap.envs.envOf(s.scopeLabel, s.scope), Members: []DBMember{}, States: []DBState{}, Stats: []ServerStat{},
		ThroughputUnit: dbThroughputUnits[engine], LatencyLabel: dbLatencyLabels[engine], ConnectionsLabel: dbConnectionLabels[engine],
		ThroughputSeries: make([]*float64, len(snap.buckets))}
	if a == nil {
		a = newServerAcc(s)
	}
	anyUp := false
	for _, m := range s.members {
		dm := DBMember{Name: m.name, Instances: append([]string(nil), m.instances...)}
		sort.Strings(dm.Instances)
		ups := a.up[m.name]
		for i := len(ups) - 1; i >= 0; i-- {
			if ups[i] != nil {
				dm.LastSeenMs = snap.buckets[i].endMs
				break
			}
		}
		up, reporting := a.vals[m.name]["up_now"]
		dm.Up, dm.Reporting = reporting && up >= 1, reporting
		if roles := a.role[m.name]; roles != nil {
			for i := len(roles) - 1; i >= 0; i-- {
				if roles[i] != "" {
					dm.Role = roles[i]
					break
				}
			}
		}
		anyUp = anyUp || dm.Up
		row.Members = append(row.Members, dm)
		if v := a.version[m.name]; v != "" && row.Version == "" {
			row.Version = v
		}
	}
	row.Up = anyUp
	if s.ambiguous {
		row.Ambiguous = true
		row.Note = fmt.Sprintf("A CloudNativePG cluster named %s in namespace %s runs in more than one Kubernetes cluster, and its metrics carry "+
			"no label that tells them apart, so no numbers are shown.", s.name, s.namespace)
		row.States = []DBState{{Kind: "ambiguous", Severity: "info", Detail: row.Note}}
		return row
	}
	vals := mergeMembers(a.vals)
	tp := throughputSteps(s.kind, a, s.members, len(snap.buckets))
	var tpTotal float64
	var tpSeen bool
	for i, v := range tp {
		if v == nil {
			continue
		}
		tpSeen = true
		tpTotal += *v
		secs := float64(snap.buckets[i].endMs-snap.buckets[i].startMs) / 1000
		x := roundTo(*v/secs, 4)
		row.ThroughputSeries[i] = &x
	}
	switch engine {
	case "mysql":
		if q, ok := vals["queries"]; ok {
			vals["qps"] = q / countSec
			row.Throughput = ptr(roundTo(vals["qps"], 3))
		}
		if c := vals["stmt_calls"]; c > 0 {
			row.LatencyMs = ptr(roundTo(vals["stmt_secs"]/c*1000, 3))
		}
		row.Connections, row.MaxConnections = optional(vals, "connections_max"), positive(vals, "max_connections")
		row.Stats = mysqlServerStats(vals)
	case "redis":
		if tpSeen {
			vals["ops"] = tpTotal / windowSec
			row.Throughput = ptr(roundTo(vals["ops"], 3))
		}
		if c := vals["cmd_calls_all"]; c > 0 {
			row.LatencyMs = ptr(roundTo(vals["cmd_secs_all"]/c*1000, 4))
		}
		row.Connections, row.MaxConnections = optional(vals, "clients_max"), positive(vals, "maxclients")
		row.Stats = redisServerStats(vals)
	case "postgres":
		if tpSeen {
			row.Throughput = ptr(roundTo(tpTotal/windowSec, 3))
		} else if c, ok := vals["commits"]; ok {
			row.Throughput = ptr(roundTo((c+vals["rollbacks"])/countSec, 3))
		}
		if v, ok := vals["max_tx_s"]; ok {
			row.LatencyMs = ptr(roundTo(v*1000, 1))
		}
		row.Connections, row.MaxConnections = optional(vals, "backends_max"), positive(vals, "max_connections")
		row.Stats = postgresServerStats(vals)
	}
	if row.Stats == nil {
		row.Stats = []ServerStat{}
	}
	row.States = fleetStates(engine, vals, a.vals, row)
	return row
}

func ptr(v float64) *float64 { return &v }

func optional(vals map[string]float64, key string) *float64 {
	if v, ok := vals[key]; ok {
		return ptr(v)
	}
	return nil
}

func positive(vals map[string]float64, key string) *float64 {
	if v := vals[key]; v > 0 {
		return ptr(v)
	}
	return nil
}

// mergeMembers combines the members' window numbers into the server's. Pure.
func mergeMembers(byMember map[string]map[string]float64) map[string]float64 {
	out := map[string]float64{}
	names := make([]string, 0, len(byMember))
	for n := range byMember {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for k, v := range byMember[n] {
			combine(out, k, v)
		}
	}
	return out
}

// throughputSteps is the server's count per step. A replicated Redis counts its primary only:
// a replica runs the primary's writes again.
func throughputSteps(kind string, a *serverAcc, members []*dbServerMember, n int) []*float64 {
	out := make([]*float64, n)
	primaryKnown := false
	if kind == "redis" {
		for _, m := range members {
			for _, p := range a.primary[m.name] {
				primaryKnown = primaryKnown || p
			}
		}
	}
	for _, m := range members {
		series := a.tp[m.name]
		for i := 0; i < n && i < len(series); i++ {
			if series[i] == nil {
				continue
			}
			// A step with a failover counts both members: each was the primary for part of it.
			if primaryKnown {
				primary := a.primary[m.name]
				if i >= len(primary) || !primary[i] {
					continue
				}
			}
			v := *series[i]
			if out[i] != nil {
				v += *out[i]
			}
			out[i] = &v
		}
	}
	return out
}

// fleetStates are a server's conditions, worst first. vals are the server's numbers, byMember
// each member's. Pure.
func fleetStates(kind string, vals map[string]float64, byMember map[string]map[string]float64, row DBServerRow) []DBState {
	var out []DBState
	add := func(kind, sev, detail string) { out = append(out, DBState{Kind: kind, Severity: sev, Detail: detail}) }
	availabilityStates(row, vals, add)

	// Near max connections: the member closest to its limit.
	var ratio float64
	for _, mv := range byMember {
		used, limit := connectionsOf(kind, mv)
		if limit > 0 {
			ratio = math.Max(ratio, used/limit)
		}
	}
	if ratio >= dbConnWarn {
		sev := "warning"
		if ratio >= dbConnBad {
			sev = "critical"
		}
		add("near-max-connections", sev, fmt.Sprintf("Peak at %.0f%% of the server's connection limit.", ratio*100))
	}
	kindStates(kind, vals, add)
	if out == nil {
		return []DBState{}
	}
	out = mergeStates(out)
	sort.SliceStable(out, func(i, j int) bool { return severityRank(out[i].Severity) < severityRank(out[j].Severity) })
	return out
}

// availabilityStates: down when every member's exporter says it cannot reach the database at
// the window's end, not reporting when no member reported then.
func availabilityStates(row DBServerRow, vals map[string]float64, add func(kind, sev, detail string)) {
	var down, silent, upCount int
	var lastSeen int64
	for _, m := range row.Members {
		switch {
		case m.Up:
			upCount++
		case m.Reporting:
			down++
		default:
			silent++
		}
		lastSeen = max(lastSeen, m.LastSeenMs)
	}
	switch {
	case len(row.Members) == 0:
	case upCount == 0 && down > 0:
		add("down", "critical", "The exporter cannot reach the database at the end of the window.")
	case upCount == 0 && lastSeen > 0:
		add("not-reporting", "warning", "No numbers since "+time.UnixMilli(lastSeen).UTC().Format("Jan 2 15:04")+" UTC: the exporter stopped reporting.")
	case upCount == 0:
		add("not-reporting", "warning", "No numbers in the window's steps.")
	case down+silent > 0:
		add("down", "warning", fmt.Sprintf("%d of %d instances down or not reporting at the end of the window.", down+silent, len(row.Members)))
	case vals["up_min"] == 0 && has(vals, "up_min"):
		add("down", "info", "Down at some point in the window; up at its end.")
	}
}

// kindStates are the conditions particular to a kind of server.
func kindStates(kind string, vals map[string]float64, add func(kind, sev, detail string)) {
	switch kind {
	case "mysql":
		if v := vals["threads_running_avg"]; v >= dbBusyThreadsRunning {
			add("busy", "warning", fmt.Sprintf("%.1f statements executing at once on average (peak %.0f).", v, vals["threads_running_max"]))
		}
		waits, ms := vals["row_lock_waits"], vals["row_lock_time_ms"]
		if ms/1000 >= dbLockWaitTotalSec || (waits >= dbLockWaitMinCount && ms/waits >= dbLockWaitAvgMs) || vals["row_lock_current_max"] >= 5 {
			add("locks", "warning", fmt.Sprintf("%s row-lock waits, %s waited in total.", countText(waits), fmtMs(ms)))
		}
		mysqlReplicationStates(vals, add)
	case "redis":
		if v := vals["cpu"]; v >= dbBusyRedisCPU {
			add("busy", "warning", fmt.Sprintf("The command thread used %.0f%% of a CPU core on average.", v*100))
		}
		if v := vals["evicted"]; v > 0 {
			add("evicting", "warning", fmt.Sprintf("%s keys evicted to stay under maxmemory.", countText(v)))
		}
		if limit := vals["mem_max"]; limit > 0 {
			if r := vals["mem_used_max"] / limit; r >= dbMemWarn {
				sev := "warning"
				if r >= dbMemBad {
					sev = "critical"
				}
				add("near-max-memory", sev, fmt.Sprintf("Memory peaked at %.0f%% of maxmemory.", r*100))
			}
		}
		if has(vals, "link_min") && vals["link_min"] == 0 {
			add("replica-lagging", "critical", "A replica lost its link to the primary in the window.")
		} else if v := vals["replica_lag_max"]; v > dbRedisReplicaLagSec {
			add("replica-lagging", "warning", fmt.Sprintf("A replica fell %.0f s behind the primary.", v))
		}
	case "postgres":
		if v := vals["waiting_max"]; v > 0 {
			add("locks", "warning", fmt.Sprintf("Up to %.0f backends waiting on locks at once.", v))
		}
		if v := vals["deadlocks"]; v >= 1 {
			add("locks", "warning", fmt.Sprintf("%s deadlocks.", countText(v)))
		}
		if v := vals["repl_lag_max"]; v > dbReplicaLagSec {
			add("replica-lagging", "warning", fmt.Sprintf("A replica fell %.0f s behind the primary.", v))
		}
	}
}

// mergeStates joins two states of one kind (a Postgres cluster's waits and deadlocks).
func mergeStates(in []DBState) []DBState {
	var out []DBState
	idx := map[string]int{}
	for _, s := range in {
		if i, ok := idx[s.Kind]; ok {
			out[i].Detail += " " + s.Detail
			if severityRank(s.Severity) < severityRank(out[i].Severity) {
				out[i].Severity = s.Severity
			}
			continue
		}
		idx[s.Kind] = len(out)
		out = append(out, s)
	}
	return out
}

// connectionsOf is a member's peak connections and its limit.
func connectionsOf(kind string, v map[string]float64) (float64, float64) {
	switch kind {
	case "mysql":
		return v["connections_max"], v["max_connections"]
	case "redis":
		return v["clients_max"], v["maxclients"]
	case "postgres":
		return v["backends_max"], v["max_connections"]
	}
	return 0, 0
}

// mysqlReplicationStates: a replication channel that ran and stopped is critical, one that
// never ran in the window is only a problem on a read-only server (a replica): a writable
// server's idle channel (some managed services keep one) is not replication.
func mysqlReplicationStates(v map[string]float64, add func(kind, sev, detail string)) {
	if !has(v, "replica_io") && !has(v, "replica_sql") {
		return
	}
	ran := v["replica_io_max"] >= 1
	running := v["replica_io"] >= 1 && v["replica_sql"] >= 1
	switch {
	case ran && !running:
		add("replication-stopped", "critical", "Replication stopped in the window.")
	case !ran && v["read_only"] >= 1:
		add("replication-stopped", "critical", "The server is read-only and its replication did not run in the window.")
	case ran:
		if lag := v["replica_lag_max"]; lag > dbReplicaLagSec {
			add("replica-lagging", "warning", fmt.Sprintf("Replication fell %.0f s behind its source.", lag))
		}
	}
}

// sortFleetRows puts the servers that need attention first, then by kind and name. Pure.
func sortFleetRows(rows []DBServerRow) {
	rank := func(r DBServerRow) int {
		best := 3
		for _, s := range r.States {
			if s.Severity != "info" {
				best = min(best, severityRank(s.Severity))
			}
		}
		return best
	}
	sort.SliceStable(rows, func(i, j int) bool {
		ri, rj := rank(rows[i]), rank(rows[j])
		if ri != rj {
			return ri < rj
		}
		if rows[i].Kind != rows[j].Kind {
			return rows[i].Kind < rows[j].Kind
		}
		if rows[i].Name != rows[j].Name {
			return rows[i].Name < rows[j].Name
		}
		return rows[i].ID < rows[j].ID
	})
}

// databasesResponse is the list payload of a snapshot.
func databasesResponse(snap dbFleetSnapshot, env string) DatabasesResponse {
	rows, unknown := buildFleetRows(snap, env)
	resp := DatabasesResponse{Servers: rows, StepMs: snap.plan.step.Milliseconds(), Incomplete: snap.incomplete,
		Times: make([]int64, len(snap.buckets)), Seconds: make([]float64, len(snap.buckets))}
	for i, b := range snap.buckets {
		resp.Times[i] = b.startMs
		resp.Seconds[i] = float64(b.endMs-b.startMs) / 1000
	}
	if env != "" && unknown > 0 {
		resp.UnknownEnvironment = unknown
		resp.Note = fmt.Sprintf("%d of these servers carry no label that ties them to an environment, so they are listed under every environment.", unknown)
	}
	return resp
}

// databasesCached is the list for a window, from the response cache or computed (and cached).
// Each call returns its own copy.
func (a *App) databasesCached(ctx context.Context, orgID, env string, from, to time.Time) DatabasesResponse {
	var out DatabasesResponse
	data, err := a.respCache.getOrCompute(ctx, databasesCacheKey(orgID, env, from, to), func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "databases")
		snap := a.fleetSnapshot(ctx, a.dbProm(ctx), a.cachedOrDetectCapabilities(ctx), from, to, logger)
		return databasesResponse(snap, env), nil
	})
	if err != nil || json.Unmarshal(data, &out) != nil {
		return DatabasesResponse{Servers: []DBServerRow{}, Incomplete: []string{"servers"}}
	}
	return out
}

func databasesCacheKey(orgID, env string, from, to time.Time) string {
	return cacheKey("databases", orgID, roundedUnix(from), roundedUnix(to), env)
}

// dbProm is the request's metrics client; nil when there is none.
func (a *App) dbProm(ctx context.Context) promQuerier {
	if c := a.prom(ctx); c != nil {
		return c.WithMaxResponseBytes(spanMetricsMaxResponse)
	}
	return nil
}

// handleDatabases serves GET /databases?from=&to=&environment=
func (a *App) handleDatabases(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	if a.dbProm(ctx) == nil {
		writeJSON(w, DatabasesResponse{Servers: []DBServerRow{}, Times: []int64{}, Seconds: []float64{}, Note: "metrics datasource not configured"})
		return
	}
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	a.writeCached(ctx, w, databasesCacheKey(orgID, env, from, to), "querying database servers failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "databases")
		snap := a.fleetSnapshot(ctx, a.dbProm(ctx), a.cachedOrDetectCapabilities(ctx), from, to, logger)
		return databasesResponse(snap, env), nil
	})
}
