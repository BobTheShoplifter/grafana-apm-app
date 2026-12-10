package plugin

import "strings"

// Postgres servers come from two exporter families that report the same numbers under
// different names:
//
//   - CloudNativePG (kind "postgres"): the operator's own exporter in every instance pod
//     (cnpg_*), a cluster's pods are its members.
//   - postgres_exporter (kind kindPGExporter): one exporter Deployment per server, the way a
//     managed Postgres outside the cluster is read (pg_*). It is grouped like a MySQL or Redis
//     exporter target (dbfleet.go) and tied to services by the address labels on its target.
//
// Both are engine "postgres" on the page (dbEngine); pgSource names each family's metrics, so
// the list, the server page and the statements read either with the same expressions.

// kindPGExporter is a Postgres server read through postgres_exporter.
const kindPGExporter = "pgexporter"

// dbEngine is the database a kind of exporter target reads: the kind the page shows and server
// ids start with.
func dbEngine(kind string) string {
	if kind == kindPGExporter {
		return "postgres"
	}
	return kind
}

// dbSources name the exporter each kind is read from.
var dbSources = map[string]string{"mysql": "mysqld_exporter", "redis": "redis_exporter", "postgres": "CloudNativePG", kindPGExporter: "postgres_exporter"}

// pgMetric is a metric with the matchers it is always read with.
type pgMetric struct{ name, match string }

// braces is the metric's selector: the given matchers and its own.
func (m pgMetric) braces(sel string) string {
	parts := make([]string, 0, 2)
	if sel != "" {
		parts = append(parts, sel)
	}
	if m.match != "" {
		parts = append(parts, m.match)
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// in is the metric selected by the given matchers and its own.
func (m pgMetric) in(sel string) string { return m.name + m.braces(sel) }

// pgSource names one exporter family's Postgres metrics. An empty name is a number the family
// does not report.
type pgSource struct {
	up, backends, waiting, maxTx, maxConn                       pgMetric
	commits, rollbacks, blksHit, blksRead, deadlocks, tempBytes pgMetric
	replLag, inRecovery, dbSize, version                        pgMetric
	// versionLabel is the version metric's label holding the version.
	versionLabel string
	// pg_stat_statements: counters by datname and queryid, and where the statement text is.
	stmtCalls, stmtSeconds, stmtRows pgMetric
	// stmtHit and stmtRead are shared blocks hit and read (CloudNativePG); stmtIORead and
	// stmtIOWrite the time spent reading and writing blocks (postgres_exporter).
	stmtHit, stmtRead, stmtIORead, stmtIOWrite pgMetric
	// stmtText is the info metric carrying each queryid's text (postgres_exporter). Empty: the
	// counters carry the text in their query label (CloudNativePG).
	stmtText pgMetric
	// stmtTextLimit is where the exporter cuts statement texts.
	stmtTextLimit int
	// stmtRoleLabel is the counters' label naming the role that ran a statement; monitorRoles
	// are the roles the exporter itself runs as (its own statements are marked, not hidden).
	stmtRoleLabel string
	monitorRoles  []string
}

// cnpgSource: CloudNativePG's default metrics, and pg_stat_statements through the extra
// monitoring query (cnpg_pg_stat_statements_*{datname, username, queryid, query}).
var cnpgSource = pgSource{
	up:           pgMetric{name: "cnpg_collector_up"},
	backends:     pgMetric{name: "cnpg_backends_total"},
	waiting:      pgMetric{name: "cnpg_backends_waiting_total"},
	maxTx:        pgMetric{name: "cnpg_backends_max_tx_duration_seconds"},
	maxConn:      pgMetric{name: "cnpg_pg_settings_setting", match: `name="max_connections"`},
	commits:      pgMetric{name: "cnpg_pg_stat_database_xact_commit"},
	rollbacks:    pgMetric{name: "cnpg_pg_stat_database_xact_rollback"},
	blksHit:      pgMetric{name: "cnpg_pg_stat_database_blks_hit"},
	blksRead:     pgMetric{name: "cnpg_pg_stat_database_blks_read"},
	deadlocks:    pgMetric{name: "cnpg_pg_stat_database_deadlocks"},
	tempBytes:    pgMetric{name: "cnpg_pg_stat_database_temp_bytes"},
	replLag:      pgMetric{name: "cnpg_pg_replication_lag"},
	inRecovery:   pgMetric{name: "cnpg_pg_replication_in_recovery"},
	dbSize:       pgMetric{name: "cnpg_pg_database_size_bytes"},
	version:      pgMetric{name: "cnpg_collector_postgres_version"},
	versionLabel: "full",

	stmtCalls:     pgMetric{name: "cnpg_pg_stat_statements_calls"},
	stmtSeconds:   pgMetric{name: "cnpg_pg_stat_statements_exec_seconds"},
	stmtRows:      pgMetric{name: "cnpg_pg_stat_statements_rows"},
	stmtHit:       pgMetric{name: "cnpg_pg_stat_statements_shared_blks_hit"},
	stmtRead:      pgMetric{name: "cnpg_pg_stat_statements_shared_blks_read"},
	stmtTextLimit: 1024,
	stmtRoleLabel: "username",
	monitorRoles:  []string{"cnpg_metrics_exporter"},
}

// pgExporterSource: postgres_exporter's default collectors and its stat_statements collector
// (pg_stat_statements_*{datname, user, queryid}, the text in pg_stat_statements_query_id with
// --collector.stat_statements.include_query). It reports no lock waits.
var pgExporterSource = pgSource{
	up:           pgMetric{name: "pg_up"},
	backends:     pgMetric{name: "pg_stat_activity_count", match: `backend_type="client backend"`},
	maxTx:        pgMetric{name: "pg_stat_activity_max_tx_duration"},
	maxConn:      pgMetric{name: "pg_settings_max_connections"},
	commits:      pgMetric{name: "pg_stat_database_xact_commit"},
	rollbacks:    pgMetric{name: "pg_stat_database_xact_rollback"},
	blksHit:      pgMetric{name: "pg_stat_database_blks_hit"},
	blksRead:     pgMetric{name: "pg_stat_database_blks_read"},
	deadlocks:    pgMetric{name: "pg_stat_database_deadlocks"},
	tempBytes:    pgMetric{name: "pg_stat_database_temp_bytes"},
	replLag:      pgMetric{name: "pg_replication_lag_seconds"},
	inRecovery:   pgMetric{name: "pg_replication_is_replica"},
	dbSize:       pgMetric{name: "pg_database_size_bytes"},
	version:      pgMetric{name: "pg_static"},
	versionLabel: "short_version",

	stmtCalls:     pgMetric{name: "pg_stat_statements_calls_total"},
	stmtSeconds:   pgMetric{name: "pg_stat_statements_seconds_total"},
	stmtRows:      pgMetric{name: "pg_stat_statements_rows_total"},
	stmtIORead:    pgMetric{name: "pg_stat_statements_block_read_seconds_total"},
	stmtIOWrite:   pgMetric{name: "pg_stat_statements_block_write_seconds_total"},
	stmtText:      pgMetric{name: "pg_stat_statements_query_id"},
	stmtTextLimit: 1024,
	// The exporter's login may be an app's too (a managed server's admin), so its own statements
	// cannot be told by role.
	stmtRoleLabel: "user",
}

// pgSourceOf is the metrics a Postgres kind is read from.
func pgSourceOf(kind string) pgSource {
	if kind == kindPGExporter {
		return pgExporterSource
	}
	return cnpgSource
}

// isPostgres: the kind is a Postgres server, from either family.
func isPostgres(kind string) bool { return dbEngine(kind) == "postgres" }

// pgVersion is the version a version series names: postgres_exporter's short_version is
// semver ("18.6.0"), Postgres's own is major.minor.
func pgVersion(m map[string]string) string {
	if v := m["short_version"]; v != "" {
		return strings.TrimSuffix(v, ".0")
	}
	return ""
}
