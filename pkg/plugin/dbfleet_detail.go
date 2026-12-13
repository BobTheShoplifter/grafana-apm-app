package plugin

import (
	"context"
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

// A database server's page: its numbers over time (one range query in aligned steps, all
// charts at once), its instances, and per kind what the window holds: a Redis server's
// commands with their latency percentiles and its keyspaces, a Postgres cluster's databases.
// MySQL's statements and tables load on their own (dbfleet_mysql.go), and the services that
// use the server come from the ties (dbfleet_ties.go).

// DBSeries is one line of a chart: a value per step of the response's Times (null where
// unknown).
type DBSeries struct {
	Name   string     `json:"name"`
	Values []*float64 `json:"values"`
}

// DBPanel is one chart of a server's page.
type DBPanel struct {
	Key         string     `json:"key"`
	Title       string     `json:"title"`
	Unit        string     `json:"unit"`
	Description string     `json:"description"`
	NoValue     string     `json:"noValue,omitempty"`
	Series      []DBSeries `json:"series"`
}

// DBTimeline is the charts of a server's page over the steps.
type DBTimeline struct {
	Times   []int64   `json:"times"`
	Seconds []float64 `json:"seconds"`
	StepMs  int64     `json:"stepMs"`
	Panels  []DBPanel `json:"panels"`
}

// DBRedisCommand is a Redis server's numbers for one command over the window, from the
// instances that served as primary.
type DBRedisCommand struct {
	Command string  `json:"command"`
	Calls   float64 `json:"calls"`
	Rate    float64 `json:"rate"`
	AvgUs   float64 `json:"avgUs"`
	P50Us   float64 `json:"p50Us,omitempty"`
	P99Us   float64 `json:"p99Us,omitempty"`
	Failed  float64 `json:"failed,omitempty"`
	// Share is the command's part (0..1) of the server's command time.
	Share float64 `json:"share"`
}

// DBRedisKeyspace is one Redis database's keys at the window's end.
type DBRedisKeyspace struct {
	DB        string  `json:"db"`
	Keys      float64 `json:"keys"`
	Expiring  float64 `json:"expiring"`
	AvgTTLSec float64 `json:"avgTtlSec,omitempty"`
}

// DBPostgresDatabase is one database of a Postgres cluster over the window.
type DBPostgresDatabase struct {
	Name         string  `json:"name"`
	SizeBytes    float64 `json:"sizeBytes"`
	Commits      float64 `json:"commits"`
	Rollbacks    float64 `json:"rollbacks"`
	Deadlocks    float64 `json:"deadlocks"`
	CacheHitPct  float64 `json:"cacheHitPct,omitempty"`
	TempBytes    float64 `json:"tempBytes,omitempty"`
	Transactions float64 `json:"transactionsPerSec"`
}

// DBServerDetailResponse is the /databases/{id} payload.
type DBServerDetailResponse struct {
	Found     bool                 `json:"found"`
	Server    *DBServerRow         `json:"server,omitempty"`
	Timeline  DBTimeline           `json:"timeline"`
	Commands  []DBRedisCommand     `json:"commands,omitempty"`
	Keyspaces []DBRedisKeyspace    `json:"keyspaces,omitempty"`
	Databases []DBPostgresDatabase `json:"databases,omitempty"`
	Note      string               `json:"note,omitempty"`
	// Incomplete names what did not answer: "servers", "series", "tables".
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r DBServerDetailResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// detailSelectors are a server's selectors: its target's, and the one for cnpg_collector_*.
func detailSelectors(s *dbServer) (sel, upSel string) {
	sel = s.target.selector
	upSel = sel
	if s.kind == "postgres" && s.target.upSelector != "" {
		upSel = s.target.upSelector
	}
	return sel, upSel
}

// redisPrimaries selects the instances of a Redis server that are primaries at a step (w = "")
// or served as one in the window w.
func redisPrimaries(sel, w string) string {
	if w == "" {
		return fmt.Sprintf(`group by (job, instance) (redis_instance_info{%s, role="master"})`, sel)
	}
	return fmt.Sprintf(`group by (job, instance) (last_over_time(redis_instance_info{%s, role="master"}[%s]))`, sel, w)
}

// detailRangeExprs are a server's chart legs (step: each point's range).
func detailRangeExprs(s *dbServer, step time.Duration, anchored bool) []statExpr {
	sel, upSel := detailSelectors(s)
	inc := rangeSel(step, anchored)
	g := rangeSel(step, false)
	f := func(agg, fn, metric, r string) string {
		return fmt.Sprintf(`%s(%s(%s{%s}%s))`, agg, fn, metric, sel, r)
	}
	switch s.kind {
	case "mysql":
		or := func(agg, fn, a, b string) string {
			return fmt.Sprintf(`%s(%s(%s{%s}%s) or %s(%s{%s}%s))`, agg, fn, a, sel, g, fn, b, sel, g)
		}
		return []statExpr{
			{"queries", f("sum", "increase", "mysql_global_status_queries", inc)},
			{"threads_running", f("sum", "avg_over_time", "mysql_global_status_threads_running", g)},
			{"threads_connected", f("sum", "max_over_time", "mysql_global_status_threads_connected", g)},
			{"max_connections", f("max", "max_over_time", "mysql_global_variables_max_connections", g)},
			{"slow_queries", f("sum", "increase", "mysql_global_status_slow_queries", inc)},
			{"lock_waits", f("sum", "increase", "mysql_global_status_innodb_row_lock_waits", inc)},
			{"lock_ms", f("sum", "increase", "mysql_global_status_innodb_row_lock_time", inc)},
			{"aborted_connects", f("sum", "increase", "mysql_global_status_aborted_connects", inc)},
			{"aborted_clients", f("sum", "increase", "mysql_global_status_aborted_clients", inc)},
			{"bp_reads", f("sum", "increase", "mysql_global_status_innodb_buffer_pool_reads", inc)},
			{"bp_requests", f("sum", "increase", "mysql_global_status_innodb_buffer_pool_read_requests", inc)},
			{"tmp_disk", f("sum", "increase", "mysql_global_status_created_tmp_disk_tables", inc)},
			{"replica_io_max", or("max", "max_over_time", "mysql_slave_status_replica_io_running", "mysql_slave_status_slave_io_running")},
			{"replica_lag", or("max", "max_over_time", "mysql_slave_status_seconds_behind_source", "mysql_slave_status_seconds_behind_master")},
		}
	case "redis":
		prim := redisPrimaries(sel, "")
		return []statExpr{
			{"cmd_calls", fmt.Sprintf(`sum by (cmd) (increase(redis_commands_total{%s}%s) and on (job, instance) %s)`, sel, inc, prim)},
			{"cmd_p99", fmt.Sprintf(`histogram_quantile(0.99, sum by (le, cmd) (increase(redis_commands_latencies_usec_bucket{%s}%s) and on (job, instance) %s))`, sel, g, prim)},
			{"hits", f("sum", "increase", "redis_keyspace_hits_total", inc)},
			{"misses", f("sum", "increase", "redis_keyspace_misses_total", inc)},
			{"mem_used", f("max", "max_over_time", "redis_memory_used_bytes", g)},
			{"mem_max", f("max", "max_over_time", "redis_memory_max_bytes", g)},
			{"frag", f("max", "avg_over_time", "redis_mem_fragmentation_ratio", g)},
			{"evicted", f("sum", "increase", "redis_evicted_keys_total", inc)},
			{"expired", f("sum", "increase", "redis_expired_keys_total", inc)},
			{"clients", f("sum", "max_over_time", "redis_connected_clients", g)},
			{"blocked", f("sum", "max_over_time", "redis_blocked_clients", g)},
			{"keys", fmt.Sprintf(`max by (db) (max_over_time(redis_db_keys{%s}%s))`, sel, g)},
			{"slowlog", f("sum", "increase", "redis_slowlog_last_id", inc)},
		}
	case "postgres", kindPGExporter:
		src := pgSourceOf(s.kind)
		p := func(agg, fn string, m pgMetric, r string) string {
			return fmt.Sprintf(`%s(%s(%s%s))`, agg, fn, m.in(sel), r)
		}
		exprs := []statExpr{
			{"commits", p("sum", "increase", src.commits, inc)},
			{"rollbacks", p("sum", "increase", src.rollbacks, inc)},
			{"backends", p("sum", "avg_over_time", src.backends, g)},
			{"max_connections", p("max", "max_over_time", src.maxConn, g)},
			{"max_tx", p("max", "max_over_time", src.maxTx, g)},
			{"blks_hit", p("sum", "increase", src.blksHit, inc)},
			{"blks_read", p("sum", "increase", src.blksRead, inc)},
			{"deadlocks", p("sum", "increase", src.deadlocks, inc)},
			{"temp_bytes", p("sum", "increase", src.tempBytes, inc)},
			{"repl_lag", p("max", "max_over_time", src.replLag, g)},
			{"db_size", fmt.Sprintf(`max by (datname) (max_over_time(%s%s))`, src.dbSize.in(sel), g)},
			{"up", fmt.Sprintf(`min(min_over_time(%s%s))`, src.up.in(upSel), g)},
		}
		if src.waiting.name != "" {
			exprs = append(exprs, statExpr{"waiting", p("sum", "max_over_time", src.waiting, g)})
		}
		return exprs
	}
	return nil
}

// detailWindowExprs are a server's window legs for its tables, over w (the window or one step
// of it). A Redis server's latency percentiles are computed from its buckets' counts
// (redisCommands), so they add up over steps.
func detailWindowExprs(s *dbServer, w string, anchored bool) []statExpr {
	sel, _ := detailSelectors(s)
	switch s.kind {
	case "redis":
		prim := redisPrimaries(sel, w)
		byCmd := func(by, metric string) string {
			return fmt.Sprintf(`sum by (%s) (%s and on (job, instance) %s)`, by, windowFn("increase", metric, "{"+sel+"}", w, anchored), prim)
		}
		return []statExpr{
			{"cmd_calls", byCmd("cmd", "redis_commands_total")},
			{"cmd_secs", byCmd("cmd", "redis_commands_duration_seconds_total")},
			{"cmd_failed", byCmd("cmd", "redis_commands_failed_calls_total")},
			{"cmd_bucket", byCmd("le, cmd", "redis_commands_latencies_usec_bucket")},
			{"db_keys", fmt.Sprintf(`max by (db) (last_over_time(redis_db_keys{%s}[%s]))`, sel, w)},
			{"db_expiring", fmt.Sprintf(`max by (db) (last_over_time(redis_db_keys_expiring{%s}[%s]))`, sel, w)},
			{"db_ttl", fmt.Sprintf(`max by (db) (last_over_time(redis_db_avg_ttl_seconds{%s}[%s]))`, sel, w)},
		}
	case "postgres", kindPGExporter:
		src := pgSourceOf(s.kind)
		byDB := func(agg, fn string, m pgMetric) string {
			return fmt.Sprintf(`%s by (datname) (%s)`, agg, windowFn(fn, m.name, m.braces(sel), w, anchored))
		}
		return []statExpr{
			{"db_size", byDB("max", "last_over_time", src.dbSize)},
			{"commits", byDB("sum", "increase", src.commits)},
			{"rollbacks", byDB("sum", "increase", src.rollbacks)},
			{"deadlocks", byDB("sum", "increase", src.deadlocks)},
			{"blks_hit", byDB("sum", "increase", src.blksHit)},
			{"blks_read", byDB("sum", "increase", src.blksRead)},
			{"temp_bytes", byDB("sum", "increase", src.tempBytes)},
		}
	}
	return nil
}

// splitLabels name the series of a leg that keeps a label (per command, database).
var splitLabels = []string{"cmd", "db", "datname"}

// detailLegs reads a range answer by leg and split label, a value per bucket. Pure.
func detailLegs(res []queries.PromResult, buckets []smBucket) map[string]map[string][]*float64 {
	index := map[int64]int{}
	for i, b := range buckets {
		index[b.endMs] = i
	}
	out := map[string]map[string][]*float64{}
	for _, r := range res {
		key := r.Metric[dbStatLabel]
		split := ""
		for _, l := range splitLabels {
			if v := r.Metric[l]; v != "" {
				split = v
				break
			}
		}
		if out[key] == nil {
			out[key] = map[string][]*float64{}
		}
		vals := out[key][split]
		if vals == nil {
			vals = make([]*float64, len(buckets))
			out[key][split] = vals
		}
		for _, p := range r.Values {
			i, ok := index[p.Timestamp()*1000]
			v := p.Float()
			if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			x := v
			vals[i] = &x
		}
	}
	return out
}

// timelineOps are the per-step arithmetic of the charts.
type timelineOps struct {
	buckets []smBucket
	legs    map[string]map[string][]*float64
}

func (t timelineOps) leg(key string) []*float64 {
	if s := t.legs[key][""]; s != nil {
		return s
	}
	return make([]*float64, len(t.buckets))
}

// perSecond divides each step's count by its length.
func (t timelineOps) perSecond(vals []*float64) []*float64 {
	return mapSteps(vals, func(i int, v float64) *float64 {
		secs := float64(t.buckets[i].endMs-t.buckets[i].startMs) / 1000
		return ptr(roundTo(v/secs, 4))
	})
}

func mapSteps(vals []*float64, f func(i int, v float64) *float64) []*float64 {
	out := make([]*float64, len(vals))
	for i, v := range vals {
		if v != nil {
			out[i] = f(i, *v)
		}
	}
	return out
}

// hitRatio is hit / (hit + miss) per step, as a percentage (null where neither happened).
func hitRatio(hit, miss []*float64) []*float64 {
	out := make([]*float64, len(hit))
	for i := range hit {
		var h, m float64
		if hit[i] != nil {
			h = *hit[i]
		}
		if i < len(miss) && miss[i] != nil {
			m = *miss[i]
		}
		if h+m > 0 {
			out[i] = ptr(roundTo(h/(h+m)*100, 3))
		}
	}
	return out
}

func dbLine(name string, vals []*float64) DBSeries { return DBSeries{Name: name, Values: vals} }

// splitSeries are a split leg's series, the top n by total and the rest as "other". Pure.
func splitSeries(legs map[string][]*float64, n int, order []string, transform func([]*float64) []*float64) []DBSeries {
	if order == nil {
		order = rankSplit(legs)
	}
	var out []DBSeries
	var other []*float64
	for i, k := range order {
		vals := legs[k]
		if vals == nil {
			continue
		}
		if i < n {
			out = append(out, dbLine(strings.ToUpper(k), transform(vals)))
			continue
		}
		if other == nil {
			other = make([]*float64, len(vals))
		}
		for j, v := range vals {
			if v == nil {
				continue
			}
			x := *v
			if other[j] != nil {
				x += *other[j]
			}
			other[j] = &x
		}
	}
	if other != nil {
		out = append(out, dbLine("other", transform(other)))
	}
	return out
}

// rankSplit orders a split leg's keys by their total, largest first. Pure.
func rankSplit(legs map[string][]*float64) []string {
	totals := map[string]float64{}
	keys := make([]string, 0, len(legs))
	for k, vals := range legs {
		keys = append(keys, k)
		for _, v := range vals {
			if v != nil {
				totals[k] += *v
			}
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if totals[keys[i]] != totals[keys[j]] {
			return totals[keys[i]] > totals[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// buildDetailPanels turns a server's chart legs into panels. Pure.
func buildDetailPanels(kind string, t timelineOps) []DBPanel {
	switch kind {
	case "mysql":
		return mysqlPanels(t)
	case "redis":
		return redisPanels(t)
	case "postgres":
		return postgresPanels(t)
	}
	return []DBPanel{}
}

func mysqlPanels(t timelineOps) []DBPanel {
	panels := []DBPanel{
		{Key: "qps", Title: "Queries", Unit: "ops", Description: "Statements per second from every client (Queries status counter).",
			Series: []DBSeries{dbLine("queries/s", t.perSecond(t.leg("queries")))}},
		{Key: "threads", Title: "Threads", Unit: "short",
			Description: "Statements executing at once (average per step), connections (peak per step) and max_connections.",
			Series: []DBSeries{dbLine("running", t.leg("threads_running")), dbLine("connected", t.leg("threads_connected")),
				dbLine("max_connections", t.leg("max_connections"))}},
		{Key: "slow", Title: "Slow queries", Unit: "short", Description: "Statements over long_query_time, per step.",
			Series: []DBSeries{dbLine("slow queries", t.leg("slow_queries"))}},
		{Key: "lock_waits", Title: "Row lock waits", Unit: "short", Description: "InnoDB row-lock waits per step.",
			Series: []DBSeries{dbLine("waits", t.leg("lock_waits"))}},
		{Key: "lock_time", Title: "Row lock time", Unit: "ms", Description: "Time spent waiting for InnoDB row locks, per step.",
			Series: []DBSeries{dbLine("waited", t.leg("lock_ms"))}},
		{Key: "aborted", Title: "Aborted connections", Unit: "short",
			Description: "Failed connection attempts (bad credentials, timeouts) and connections dropped without closing properly, per step.",
			Series:      []DBSeries{dbLine("failed connects", t.leg("aborted_connects")), dbLine("aborted clients", t.leg("aborted_clients"))}},
		{Key: "buffer_pool", Title: "Buffer pool hit ratio", Unit: "percent", Description: "InnoDB page reads served from memory, per step.",
			Series: []DBSeries{dbLine("hit ratio", hitRatioOfReads(t.leg("bp_requests"), t.leg("bp_reads")))}},
		{Key: "tmp_disk", Title: "Temporary tables on disk", Unit: "short", Description: "Internal temporary tables that spilled to disk, per step.",
			Series: []DBSeries{dbLine("on disk", t.leg("tmp_disk"))}},
	}
	// Replication only when a channel ran in the window (an idle channel is not replication).
	ran := false
	for _, v := range t.leg("replica_io_max") {
		if v != nil && *v >= 1 {
			ran = true
		}
	}
	if ran {
		panels = append(panels, DBPanel{Key: "replication", Title: "Replication lag", Unit: "s",
			Description: "Seconds behind the source (peak per step).", Series: []DBSeries{dbLine("lag", t.leg("replica_lag"))}})
	}
	return panels
}

// hitRatioOfReads is the share of read requests not read from disk, per step.
func hitRatioOfReads(requests, reads []*float64) []*float64 {
	out := make([]*float64, len(requests))
	for i, r := range requests {
		if r == nil || *r <= 0 || reads[i] == nil {
			continue
		}
		out[i] = ptr(roundTo(math.Max(0, 1 - *reads[i] / *r)*100, 3))
	}
	return out
}

func redisPanels(t timelineOps) []DBPanel {
	order := rankSplit(t.legs["cmd_calls"])
	top := order
	if len(top) > 5 {
		top = top[:5]
	}
	p99 := map[string][]*float64{}
	for _, c := range top {
		if v := t.legs["cmd_p99"][c]; v != nil {
			p99[c] = v
		}
	}
	return []DBPanel{
		{Key: "commands", Title: "Commands", Unit: "ops", Description: "Commands per second on the primary, by command (a replica runs the primary's writes again, so replicas are left out).",
			Series: splitSeries(t.legs["cmd_calls"], 8, order, t.perSecond)},
		{Key: "latency", Title: "Command latency p99", Unit: "µs", Description: "99th percentile of each busy command's time on the server, per step, from the exporter's latency histograms.",
			Series: splitSeries(p99, 5, top, func(v []*float64) []*float64 { return v })},
		{Key: "hit_ratio", Title: "Hit ratio", Unit: "percent", Description: "Key lookups that found their key, per step.",
			Series: []DBSeries{dbLine("hit ratio", hitRatio(t.leg("hits"), t.leg("misses")))}},
		{Key: "memory", Title: "Memory", Unit: "bytes", Description: "Memory used (peak per step) against maxmemory.",
			Series: []DBSeries{dbLine("used", t.leg("mem_used")), dbLine("maxmemory", positiveSteps(t.leg("mem_max")))}},
		{Key: "fragmentation", Title: "Fragmentation ratio", Unit: "short", Description: "Resident memory over used memory: well above 1 means memory the allocator holds but Redis does not use.",
			Series: []DBSeries{dbLine("ratio", t.leg("frag"))}},
		{Key: "evictions", Title: "Evictions and expirations", Unit: "short", Description: "Keys evicted to stay under maxmemory and keys that expired, per step.",
			Series: []DBSeries{dbLine("evicted", t.leg("evicted")), dbLine("expired", t.leg("expired"))}},
		{Key: "clients", Title: "Clients", Unit: "short", Description: "Connected clients and clients blocked in a blocking command (peak per step).",
			Series: []DBSeries{dbLine("connected", t.leg("clients")), dbLine("blocked", t.leg("blocked"))}},
		{Key: "keys", Title: "Keys", Unit: "short", Description: "Keys per database (peak per step).",
			Series: dbKeySeries(t.legs["keys"])},
		{Key: "slowlog", Title: "Slow log entries", Unit: "short", Description: "Commands added to the slow log, per step.",
			Series: []DBSeries{dbLine("new entries", t.leg("slowlog"))}},
	}
}

// dbKeySeries are a split leg's lines (keys per database, size per database), largest first:
// the eight largest that are not empty.
func dbKeySeries(legs map[string][]*float64) []DBSeries {
	order := rankSplit(legs)
	out := make([]DBSeries, 0, len(order))
	for _, db := range order {
		if len(out) == 8 {
			break
		}
		nonZero := false
		for _, v := range legs[db] {
			if v != nil && *v != 0 {
				nonZero = true
			}
		}
		if nonZero {
			out = append(out, dbLine(db, legs[db]))
		}
	}
	return out
}

func positiveSteps(vals []*float64) []*float64 {
	return mapSteps(vals, func(_ int, v float64) *float64 {
		if v <= 0 {
			return nil
		}
		return ptr(v)
	})
}

// withData keeps the series that have a value: an exporter family that does not report a number
// gets no line for it rather than an empty one. Pure.
func withData(series ...DBSeries) []DBSeries {
	out := make([]DBSeries, 0, len(series))
	for _, s := range series {
		for _, v := range s.Values {
			if v != nil {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

func postgresPanels(t timelineOps) []DBPanel {
	return []DBPanel{
		{Key: "transactions", Title: "Transactions", Unit: "ops", Description: "Commits and rollbacks per second, every instance of the server.",
			Series: []DBSeries{dbLine("commits", t.perSecond(t.leg("commits"))), dbLine("rollbacks", t.perSecond(t.leg("rollbacks")))}},
		{Key: "backends", Title: "Backends", Unit: "short", Description: "Client connections (average per step), backends waiting on a lock (peak per step, when the exporter reports it) and max_connections.",
			Series: withData(dbLine("backends", t.leg("backends")), dbLine("waiting", t.leg("waiting")), dbLine("max_connections", t.leg("max_connections")))},
		{Key: "max_tx", Title: "Longest transaction", Unit: "s", Description: "The longest open transaction (peak per step).",
			Series: []DBSeries{dbLine("longest", t.leg("max_tx"))}},
		{Key: "cache_hit", Title: "Cache hit ratio", Unit: "percent", Description: "Blocks read from shared buffers, per step.",
			Series: []DBSeries{dbLine("hit ratio", hitRatio(t.leg("blks_hit"), t.leg("blks_read")))}},
		{Key: "deadlocks", Title: "Deadlocks", Unit: "short", Description: "Deadlocks detected, per step.",
			Series: []DBSeries{dbLine("deadlocks", t.leg("deadlocks"))}},
		{Key: "size", Title: "Database size", Unit: "bytes", Description: "Each database's size.",
			Series: dbKeySeries(t.legs["db_size"])},
		{Key: "replication", Title: "Replication lag", Unit: "s", Description: "How far the replicas are behind the primary (peak per step).",
			Series: []DBSeries{dbLine("lag", t.leg("repl_lag"))}},
		{Key: "temp", Title: "Temporary files", Unit: "bytes", Description: "Bytes written to temporary files by queries (sorts and hashes that did not fit in work_mem), per step.",
			Series: []DBSeries{dbLine("temp bytes", t.leg("temp_bytes"))}},
	}
}

// windowLegs reads an instant answer by leg and split label (buckets aside: commandBuckets).
// Pure.
func windowLegs(res []queries.PromResult) map[string]map[string]float64 {
	out := map[string]map[string]float64{}
	for _, r := range res {
		key := r.Metric[dbStatLabel]
		if key == "cmd_bucket" {
			continue
		}
		split := ""
		for _, l := range splitLabels {
			if v := r.Metric[l]; v != "" {
				split = v
				break
			}
		}
		v := r.Value.Float()
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if out[key] == nil {
			out[key] = map[string]float64{}
		}
		out[key][split] = v
	}
	return out
}

// commandBuckets are each command's latency buckets over the window. Pure.
func commandBuckets(res []queries.PromResult) map[string][]promBucket {
	out := map[string][]promBucket{}
	for _, r := range res {
		if r.Metric[dbStatLabel] != "cmd_bucket" {
			continue
		}
		le, err := strconv.ParseFloat(r.Metric["le"], 64)
		v := r.Value.Float()
		if err != nil || math.IsNaN(v) {
			continue
		}
		out[r.Metric["cmd"]] = append(out[r.Metric["cmd"]], promBucket{le: le, count: v})
	}
	return out
}

// redisCommands are a server's commands over the window, by their share of command time, with
// p50 and p99 from their latency buckets (as histogram_quantile reads them). Pure.
func redisCommands(w map[string]map[string]float64, buckets map[string][]promBucket, secs float64) []DBRedisCommand {
	var total float64
	for _, v := range w["cmd_secs"] {
		total += v
	}
	out := make([]DBRedisCommand, 0, len(w["cmd_calls"]))
	for cmd, calls := range w["cmd_calls"] {
		c := DBRedisCommand{Command: strings.ToUpper(cmd), Calls: math.Round(calls), Rate: roundTo(calls/secs, 4),
			Failed: math.Round(w["cmd_failed"][cmd])}
		if b := buckets[cmd]; len(b) > 0 {
			c.P50Us, c.P99Us = roundTo(finite(bucketQuantile(0.5, b)), 1), roundTo(finite(bucketQuantile(0.99, b)), 1)
		}
		if c.Calls <= 0 {
			continue
		}
		c.AvgUs = roundTo(w["cmd_secs"][cmd]/calls*1e6, 1)
		if total > 0 {
			c.Share = roundTo(w["cmd_secs"][cmd]/total, 4)
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Share != out[j].Share {
			return out[i].Share > out[j].Share
		}
		return out[i].Calls > out[j].Calls
	})
	return out
}

func redisKeyspaces(w map[string]map[string]float64) []DBRedisKeyspace {
	out := make([]DBRedisKeyspace, 0, len(w["db_keys"]))
	for db, keys := range w["db_keys"] {
		out = append(out, DBRedisKeyspace{DB: db, Keys: keys, Expiring: w["db_expiring"][db], AvgTTLSec: roundTo(w["db_ttl"][db], 0)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Keys > out[j].Keys })
	return out
}

func postgresDatabases(w map[string]map[string]float64, secs float64) []DBPostgresDatabase {
	names := map[string]bool{}
	for _, k := range []string{"db_size", "commits", "rollbacks"} {
		for n := range w[k] {
			names[n] = true
		}
	}
	// pg_stat_database's row for the shared catalogs has no database name: not a database.
	delete(names, "")
	out := make([]DBPostgresDatabase, 0, len(names))
	for n := range names {
		d := DBPostgresDatabase{Name: n, SizeBytes: w["db_size"][n], Commits: math.Round(w["commits"][n]), Rollbacks: math.Round(w["rollbacks"][n]),
			Deadlocks: math.Round(w["deadlocks"][n]), TempBytes: w["temp_bytes"][n]}
		d.Transactions = roundTo((d.Commits+d.Rollbacks)/secs, 4)
		if h, r := w["blks_hit"][n], w["blks_read"][n]; h+r > 0 {
			d.CacheHitPct = roundTo(h/(h+r)*100, 2)
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SizeBytes != out[j].SizeBytes {
			return out[i].SizeBytes > out[j].SizeBytes
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// queryServerDetail reads one server's page.
func (a *App) queryServerDetail(ctx context.Context, prom promQuerier, caps queries.Capabilities, orgID, env, id string, from, to time.Time, logger log.Logger) DBServerDetailResponse {
	resp := DBServerDetailResponse{Timeline: DBTimeline{Times: []int64{}, Seconds: []float64{}, Panels: []DBPanel{}}}
	if now := time.Now(); to.After(now) {
		to = now
	}
	var (
		wg       sync.WaitGroup
		list     DatabasesResponse
		fleet    dbFleet
		fleetErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		list = a.databasesCached(ctx, orgID, env, from, to)
	}()
	go func() {
		defer wg.Done()
		fleet, fleetErr = dbDiscover(ctx, prom, from, to)
	}()
	wg.Wait()
	s := fleet.server(id)
	if fleetErr != nil {
		resp.Incomplete = append(resp.Incomplete, "servers")
	}
	for i := range list.Servers {
		if list.Servers[i].ID == id {
			resp.Server = &list.Servers[i]
		}
	}
	if s == nil || resp.Server == nil {
		resp.Note = "No database server with this id reported in the window (or it runs in another environment)."
		return resp
	}
	resp.Found = true
	if s.ambiguous {
		resp.Note = resp.Server.Note
		return resp
	}
	plan := dbFleetPlan(caps, from, to)
	buckets := plan.buckets()
	resp.Timeline.StepMs = plan.step.Milliseconds()
	for _, b := range buckets {
		resp.Timeline.Times = append(resp.Timeline.Times, b.startMs)
		resp.Timeline.Seconds = append(resp.Timeline.Seconds, float64(b.endMs-b.startMs)/1000)
	}
	var rangeRes, winRes []queries.PromResult
	var rangeErr, winErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		rangeRes, rangeErr = planSeries(ctx, prom, func(rng time.Duration) string { return dbLegs(detailRangeExprs(s, rng, plan.anchored)) }, plan)
	}()
	if s.kind != "mysql" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			legs := func(w string) string { return dbLegs(detailWindowExprs(s, w, plan.anchored)) }
			winRes, winErr = dbWindowQuery(ctx, prom, legs, statReducer(dbStatLabel, dbReducer), caps, from, to)
		}()
	}
	wg.Wait()
	if rangeErr != nil {
		logger.Warn("server series query failed", "server", id, "error", rangeErr)
		resp.Incomplete = append(resp.Incomplete, "series")
	} else {
		resp.Timeline.Panels = buildDetailPanels(dbEngine(s.kind), timelineOps{buckets: buckets, legs: detailLegs(rangeRes, buckets)})
	}
	if winErr != nil {
		logger.Warn("server window query failed", "server", id, "error", winErr)
		resp.Incomplete = append(resp.Incomplete, "tables")
	}
	secs := math.Max(1, to.Sub(from).Seconds())
	wl := windowLegs(winRes)
	switch s.kind {
	case "redis":
		resp.Commands = redisCommands(wl, commandBuckets(winRes), secs)
		resp.Keyspaces = redisKeyspaces(wl)
	case "postgres", kindPGExporter:
		resp.Databases = postgresDatabases(wl, secs)
	}
	return resp
}

// handleDatabaseServer serves GET /databases/{id}?from=&to=&environment=
func (a *App) handleDatabaseServer(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	id := strings.TrimSpace(req.PathValue("id"))
	prom := a.dbProm(ctx)
	if id == "" || len(id) > 512 || prom == nil {
		writeJSON(w, DBServerDetailResponse{Timeline: DBTimeline{Times: []int64{}, Seconds: []float64{}, Panels: []DBPanel{}},
			Note: "metrics datasource not configured, or no server id"})
		return
	}
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("dbserver", orgID, roundedUnix(from), roundedUnix(to), env, id)
	a.writeCached(ctx, w, ck, "querying the database server failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "database-server")
		return a.queryServerDetail(ctx, prom, a.cachedOrDetectCapabilities(ctx), orgID, env, id, from, to, logger), nil
	})
}
