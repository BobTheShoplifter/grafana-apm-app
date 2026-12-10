package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// The investigation's database_server tool: the Databases page and a server's page as text.
// Without a server it lists the database servers (MySQL, Redis, CloudNativePG) the exporters
// report, with their states and the services tied to them; with one, that server's health,
// its busiest statements (MySQL), commands (Redis) or databases (Postgres), and who uses it.
// Read-only: it only reads the metrics store and traces.

func dbInvestigationTools() []investigationTool {
	return []investigationTool{{
		name: "database_server",
		description: "Database servers as their exporters see them (mysqld_exporter, redis_exporter, CloudNativePG). Without a " +
			"server: every server in the environment with its states (down, busy, row locks, replica lagging, near max " +
			"connections, evicting), throughput, main latency, connections against the limit, and the services tied to it. " +
			"With a server (its id or name from the list): its numbers over the window, its busiest MySQL statements from " +
			"every client (time share, calls, rows examined per row returned, scans without an index, temporary tables on " +
			"disk, lock time, errors), a Redis server's busiest commands with p50/p99, or a Postgres cluster's databases, and " +
			"the services that call it. A service is only named as a server's user when the tie is certain.",
		properties: withTimeProps(map[string]any{
			"server": map[string]any{"type": "string", "description": "The server's id or name, as the list prints it. Omit to list the servers."},
		}),
		run: runDatabaseServerTool,
	}}
}

func runDatabaseServerTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		Server string `json:"server"`
		timeArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	client, err := inv.promClient()
	if err != nil {
		return "", err
	}
	ctx = withAuthContext(ctx, client)
	ctx = context.WithValue(ctx, httpHeadersCtxKey{}, inv.headers)
	prom := client.WithMaxResponseBytes(spanMetricsMaxResponse)
	caps := inv.app.cachedOrDetectCapabilities(ctx)
	logger := log.DefaultLogger.With("tool", "database_server")
	snap := inv.app.fleetSnapshot(ctx, prom, caps, start, end, logger)
	list := databasesResponse(snap, inv.env)
	api, _ := inv.tempo()
	ties := inv.app.queryDBTies(ctx, prom, api, caps, inv.env, start, end, logger)

	name := strings.TrimSpace(args.Server)
	if name == "" {
		return formatDBList(list, ties, start, end), nil
	}
	row, candidates := resolveDBServer(list.Servers, name)
	if row == nil {
		if len(candidates) > 1 {
			return fmt.Sprintf("%q names %d servers: %s. Pass one id.", name, len(candidates), strings.Join(candidates, ", ")), nil
		}
		return fmt.Sprintf("No database server %q in %s to %s. Call database_server without a server to list them.", name,
			start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339)), nil
	}
	orgID := inv.headers.Get("X-Grafana-Org-Id")
	detail := inv.app.queryServerDetail(ctx, prom, caps, orgID, inv.env, row.ID, start, end, logger)
	var stmts *DBStatementsResponse
	if row.Kind == "mysql" {
		s := inv.app.queryStatements(ctx, prom, row.ID, start, end)
		stmts = &s
	}
	return formatDBServer(*row, detail, stmts, ties, start, end), nil
}

// resolveDBServer finds a server by id, else by name (case-insensitive). candidates lists the
// ids a name matches when it matches more than one. Pure.
func resolveDBServer(rows []DBServerRow, name string) (*DBServerRow, []string) {
	for i := range rows {
		if rows[i].ID == name {
			return &rows[i], nil
		}
	}
	var hits []int
	for i := range rows {
		if strings.EqualFold(rows[i].Name, name) {
			hits = append(hits, i)
		}
	}
	if len(hits) == 1 {
		return &rows[hits[0]], nil
	}
	ids := make([]string, 0, len(hits))
	for _, i := range hits {
		ids = append(ids, rows[i].ID)
	}
	return nil, ids
}

func dbStatesText(states []DBState) string {
	if len(states) == 0 {
		return "OK"
	}
	parts := make([]string, 0, len(states))
	for _, s := range states {
		parts = append(parts, fmt.Sprintf("%s (%s): %s", strings.ToUpper(strings.ReplaceAll(s.Kind, "-", " ")), s.Severity, s.Detail))
	}
	return strings.Join(parts, "; ")
}

func dbFigures(r DBServerRow) string {
	var parts []string
	if r.Throughput != nil {
		parts = append(parts, fmt.Sprintf("%s %s", rateText(*r.Throughput), strings.TrimSuffix(r.ThroughputUnit, "/s")))
	}
	if r.LatencyMs != nil {
		parts = append(parts, fmt.Sprintf("%s %s", strings.ToLower(r.LatencyLabel), fmtMs(*r.LatencyMs)))
	}
	if r.Connections != nil {
		c := fmt.Sprintf("%s %s", strings.ToLower(r.ConnectionsLabel), countText(*r.Connections))
		if r.MaxConnections != nil {
			c += " of " + countText(*r.MaxConnections)
		}
		parts = append(parts, c)
	}
	return strings.Join(parts, ", ")
}

// usersText names the services tied to a server, with how.
func usersText(ties DBTiesResponse, id string) string {
	svcs, hosts := serverServices(ties, id)
	if len(svcs) == 0 {
		return "no service tied"
	}
	names := make([]string, 0, len(svcs))
	for i, s := range svcs {
		if i == 8 {
			names = append(names, fmt.Sprintf("+%d more", len(svcs)-8))
			break
		}
		names = append(names, s.Service)
	}
	addrs := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if !containsString(addrs, h.Address) {
			addrs = append(addrs, h.Address)
		}
	}
	return strings.Join(names, ", ") + " (via " + strings.Join(addrs, ", ") + ")"
}

// formatDBList is the server list as text. Pure.
func formatDBList(list DatabasesResponse, ties DBTiesResponse, start, end time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Database servers, %s to %s (UTC): %d.\n", start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), len(list.Servers))
	if len(list.Incomplete) > 0 || len(ties.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer from %s.\n", strings.Join(append(append([]string{}, list.Incomplete...), ties.Incomplete...), ", "))
	}
	if list.Note != "" {
		b.WriteString(list.Note + "\n")
	}
	for i, r := range list.Servers {
		if i == maxAPMRows {
			fmt.Fprintf(&b, "… %d more.\n", len(list.Servers)-maxAPMRows)
			break
		}
		fmt.Fprintf(&b, "- %s %q (id %s", r.Kind, r.Name, r.ID)
		if r.Scope != "" {
			fmt.Fprintf(&b, ", in %s", r.Scope)
		}
		if r.Environment != "" {
			fmt.Fprintf(&b, ", environment %s", r.Environment)
		}
		fmt.Fprintf(&b, "): %s.", dbStatesText(r.States))
		if f := dbFigures(r); f != "" {
			fmt.Fprintf(&b, " %s.", f)
		}
		fmt.Fprintf(&b, " Used by: %s.\n", usersText(ties, r.ID))
	}
	var untied []string
	for _, h := range ties.Hosts {
		if h.ServerID == "" {
			untied = append(untied, fmt.Sprintf("%s (%s): %s", h.Address, h.System, h.Reason))
		}
	}
	if len(untied) > 0 {
		b.WriteString("Hosts the services call that no server is tied to:\n")
		for i, u := range untied {
			if i == maxAPMRows {
				break
			}
			b.WriteString("- " + u + "\n")
		}
	}
	return b.String()
}

// formatDBServer is one server's page as text. Pure.
func formatDBServer(r DBServerRow, d DBServerDetailResponse, stmts *DBStatementsResponse, ties DBTiesResponse, start, end time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s server %q (id %s), %s to %s (UTC).\n", r.Kind, r.Name, r.ID, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	if r.Version != "" {
		fmt.Fprintf(&b, "Version %s. ", r.Version)
	}
	fmt.Fprintf(&b, "Instances: %d", len(r.Members))
	for _, m := range r.Members {
		state := "up"
		if !m.Up {
			state = "not up at the end"
		}
		role := ""
		if m.Role != "" {
			role = " " + m.Role
		}
		fmt.Fprintf(&b, "; %s%s %s", m.Name, role, state)
	}
	b.WriteString(".\n")
	if r.Ambiguous {
		b.WriteString(r.Note + "\n")
		return b.String()
	}
	fmt.Fprintf(&b, "States: %s.\n", dbStatesText(r.States))
	if f := dbFigures(r); f != "" {
		fmt.Fprintf(&b, "%s.\n", f)
	}
	for _, s := range r.Stats {
		line := fmt.Sprintf("- %s: %s", s.Label, statText(s))
		if s.Help != "" {
			line += " (" + s.Help + ")"
		}
		b.WriteString(line + "\n")
	}
	if len(d.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer from %s.\n", strings.Join(d.Incomplete, ", "))
	}
	fmt.Fprintf(&b, "Used by: %s.\n", usersText(ties, r.ID))
	if stmts != nil {
		fmt.Fprintf(&b, "Top statements by time (every client; %d digests in the window):\n", stmts.Digests)
		for i, s := range stmts.Statements {
			if i == 10 {
				break
			}
			fmt.Fprintf(&b, "- %.1f%% of time, %s calls, avg %s, %.1f rows examined per row returned, no index %.0f%%, %s temp tables on disk, lock %s/call, %s errors: %s",
				s.TimeShare*100, countText(s.Calls), fmtMs(s.AvgLatencyMs), s.RowsExaminedPerReturned, s.NoIndexShare*100,
				countText(s.TmpDiskTables), fmtMs(s.LockTimeMsPerCall), countText(s.Errors), truncateText(s.Statement, 200))
			if len(s.Flags) > 0 {
				flags := make([]string, 0, len(s.Flags))
				for _, f := range s.Flags {
					flags = append(flags, f.Text)
				}
				fmt.Fprintf(&b, " [%s]", strings.Join(flags, "; "))
			}
			b.WriteString("\n")
		}
	}
	if len(d.Commands) > 0 {
		b.WriteString("Busiest commands (by time, the primary):\n")
		for i, c := range d.Commands {
			if i == 10 {
				break
			}
			fmt.Fprintf(&b, "- %s: %s, avg %.0f µs, p50 %.0f µs, p99 %.0f µs, %.0f%% of command time\n", c.Command, rateText(c.Rate), c.AvgUs, c.P50Us, c.P99Us, c.Share*100)
		}
	}
	if len(d.Databases) > 0 {
		b.WriteString("Databases:\n")
		for _, db := range d.Databases {
			fmt.Fprintf(&b, "- %s: %s, %s transactions, %s deadlocks, cache hit %.1f%%\n", db.Name, fmtBytes(db.SizeBytes), rateText(db.Transactions), countText(db.Deadlocks), db.CacheHitPct)
		}
	}
	return b.String()
}

func statText(s ServerStat) string {
	switch s.Unit {
	case "text":
		return s.Text
	case "percent":
		return fmt.Sprintf("%.2f%%", s.Value)
	case "ms":
		return fmtMs(s.Value)
	case "s":
		return fmt.Sprintf("%.1f s", s.Value)
	case "bytes":
		return fmtBytes(s.Value)
	case "ops":
		return rateText(s.Value)
	}
	return countText(s.Value)
}

func truncateText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
