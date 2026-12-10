package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The investigation's backend tools: the Backend tab's slowest database statements and error
// tracking, as compact text. Statements are normalized (literals replaced by ?) and messages
// normalized (numbers, ids, emails and URLs replaced), so no raw value reaches the model.

const (
	defaultToolQueries = 15
	maxToolStatement   = 300
	toolQueryLinks     = 5
)

func backendInvestigationTools() []investigationTool {
	serviceProps := func(extra map[string]any) map[string]any {
		props := map[string]any{
			"service":   map[string]any{"type": "string", "description": "Another service to look at instead (its name in resource.service.name)."},
			"namespace": map[string]any{"type": "string", "description": "That service's namespace. Omitted, it is the investigated service's namespace when service is the investigated service, else any namespace."},
		}
		for k, v := range extra {
			props[k] = v
		}
		return withTimeProps(props)
	}
	return []investigationTool{
		{
			name: "database_queries",
			description: "The service's database work. view \"statements\" (default): its statements from every client span " +
				"(TraceQL metrics, not a sample), slowest by total time: the normalized statement (literals replaced by ?), " +
				"database system, calls, errors, total time, share of the service's database time, average and p95, and for " +
				"the top ones a TraceQL query that finds spans running it (for search_traces). Redis-like stores are listed by " +
				"command. view \"n_plus_one\": N+1 patterns over the last hour of the window at most, every request checked: " +
				"requests that ran one statement at least 10 times, grouped by the service's own endpoint (its server or " +
				"consumer span, not the trace root), with repeats per request, the time the repeated calls take and their " +
				"share of the request, where the loop is in the code (from an example trace) and example trace ids. view " +
				"\"servers\": the database servers the service talks to, from their exporters (MySQL, Redis, CloudNativePG), " +
				"each with how it was tied to the host (or why a host could not be), server health numbers, Redis per-command " +
				"latency, and for MySQL the server's own numbers per statement (rows examined and sent per call, no-index " +
				"share, temporary tables on disk, lock time, errors) with flags. Defaults to the service under investigation.",
			properties: serviceProps(map[string]any{
				"view":  map[string]any{"type": "string", "enum": []string{"statements", "n_plus_one", "servers"}, "description": "What to show (default statements)."},
				"limit": map[string]any{"type": "integer", "description": "How many statements or patterns to list (default 15, at most 50)."},
			}),
			run: runDatabaseQueriesTool,
		},
		{
			name: "error_groups",
			description: "The service's errors grouped by stack trace (exception type plus the top in-app frames), from every " +
				"error span (TraceQL metrics): count in the window, first seen (looking back up to 7 days before the " +
				"window) and last seen, whether the group is new since the latest deploy (service.version) and which " +
				"versions it happened on, the in-app frames, and, from the newest traces, the endpoints it happened in, " +
				"their HTTP status and a trace id. Also lists failed requests and calls that carry no exception. Messages " +
				"are normalized. Defaults to the service under investigation.",
			properties: serviceProps(nil),
			run:        runErrorGroupsTool,
		},
	}
}

func runDatabaseQueriesTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		apmServiceArgs
		View  string `json:"view"`
		Limit int    `json:"limit"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	api, err := inv.tempo()
	if err != nil {
		return "", err
	}
	ns, svc := inv.serviceArg(args.apmServiceArgs)
	switch args.View {
	case "n_plus_one":
		from, to := nplusoneWindow(start, end)
		return formatNPlusOne(svc, inv.app.nplusoneAnswer(ctx, api, ns, svc, from, to), args.Limit), nil
	case "servers":
		base := inv.app.proxyURL(inv.app.settings.MetricsDataSource.Resolve(inv.env).UID)
		if base == "" {
			return "", errors.New("no metrics datasource is configured")
		}
		prom := queries.NewPrometheusClient(base, inv.token).WithAuthHeaders(inv.headers)
		top := func() TopQueriesResponse { return inv.app.queryTopDatabaseQueries(ctx, api, ns, svc, start, end) }
		return formatDatabaseServers(svc, inv.app.databaseServers(ctx, api, prom, top, ns, svc, inv.env, start, end), args.Limit), nil
	}
	resp := inv.app.queryTopDatabaseQueries(ctx, api, ns, svc, start, end)
	return formatTopQueries(svc, resp, args.Limit, start, end), nil
}

func runErrorGroupsTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args apmServiceArgs
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	api, err := inv.tempo()
	if err != nil {
		return "", err
	}
	ns, svc := inv.serviceArg(args)
	scope := "investigation|" + inv.app.settings.TracesDataSource.Resolve(inv.env).UID
	resp := inv.app.queryServiceErrors(ctx, api, scope, ns, svc, start, end)
	return formatErrorGroups(svc, resp, start, end), nil
}

// formatTopQueries renders the statements as compact text.
func formatTopQueries(service string, r TopQueriesResponse, limit int, start, end time.Time) string {
	if r.Mode != "traceql" {
		return fmt.Sprintf("Database statements of %s: no trace metrics (%s).", service, r.Note)
	}
	if limit <= 0 {
		limit = defaultToolQueries
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Database statements of %s, %s to %s, from every span: %s calls, %s in total, %d distinct statements (literals shown as ?).\n",
		service, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), fmtNum(float64(r.Spans)), fmtMs(r.TotalTimeMs), r.Statements)
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: Tempo did not answer for %s. Those numbers read 0 but are unknown; retry with a shorter window.\n", strings.Join(r.Incomplete, ", "))
	}
	if len(r.Queries) == 0 {
		b.WriteString("No database client spans in the window.\n")
		return b.String()
	}
	b.WriteString("Slowest by total time:\n")
	for i, q := range r.Queries {
		if i == limit {
			fmt.Fprintf(&b, "… %d more\n", len(r.Queries)-limit)
			break
		}
		stmt := q.Statement
		if stmt == "" {
			stmt = "(statement not recorded)"
		}
		fmt.Fprintf(&b, "%d. [%s] %s\n   %s calls, %s errors (%.2f%%), total %s (%.1f%% of database time), avg %s, p95 %s\n",
			i+1, orDefault(q.DBSystem, "unknown"), truncateRunes(stmt, maxToolStatement), fmtNum(float64(q.Count)), fmtNum(float64(q.Errors)),
			pct(float64(q.Errors), float64(q.Count)), fmtMs(q.TotalTimeMs), q.TimeShare*100, fmtMs(q.AvgTimeMs), fmtMs(q.P95Ms))
		if i < toolQueryLinks && q.TraceQL != "" {
			fmt.Fprintf(&b, "   spans: %s\n", q.TraceQL)
		}
	}
	return truncate(b.String(), maxToolResultChars)
}

// formatErrorGroups renders the error groups as compact text.
func formatErrorGroups(service string, r ErrorTrackingResponse, start, end time.Time) string {
	if r.Mode != "traceql" {
		return fmt.Sprintf("Errors of %s: no trace metrics (%s).", service, r.Note)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Errors of %s, %s to %s, from every error span: %s errors in %d groups. First seen looks back to %s.\n",
		service, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), fmtNum(r.Errors), len(r.Groups), fmtTime(r.LookbackFrom))
	switch d := r.Deploy; {
	case d == nil:
		b.WriteString("Deploys: unknown (no service.version on the requests).\n")
	case d.At == 0:
		fmt.Fprintf(&b, "Latest version %s, serving since before %s (no version change seen in the last day): no group is marked new.\n",
			d.Version, fmtTime(end.Add(-errorDeployLookback).UnixMilli()))
	default:
		fmt.Fprintf(&b, "Latest version %s started serving at %s", d.Version, fmtTime(d.At))
		if d.Previous != "" {
			fmt.Fprintf(&b, " (previous %s)", d.Previous)
		}
		b.WriteString(".\n")
	}
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: Tempo did not answer for %s; those parts are unknown, not empty.\n", strings.Join(r.Incomplete, ", "))
	}
	if len(r.Groups) == 0 {
		b.WriteString("No errors in the window.\n")
		return b.String()
	}
	b.WriteString("Groups, most frequent first:\n")
	for i, g := range r.Groups {
		if i == maxAPMRows {
			fmt.Fprintf(&b, "… %d more\n", len(r.Groups)-maxAPMRows)
			break
		}
		b.WriteString("- ")
		if g.New && r.Deploy != nil {
			fmt.Fprintf(&b, "NEW since %s: ", r.Deploy.Version)
		}
		if g.Kind == "status" {
			fmt.Fprintf(&b, "failed %s span %q (%s)", g.SpanKind, g.Where, g.Type)
			if g.Peer != "" {
				fmt.Fprintf(&b, " to %s", g.Peer)
			}
		} else {
			b.WriteString(g.Type)
			fmt.Fprintf(&b, " recorded on %q", g.Where)
		}
		if g.Message != "" {
			fmt.Fprintf(&b, ", message %q", truncateRunes(g.Message, 200))
		}
		fmt.Fprintf(&b, ": %s times, first seen %s", fmtNum(g.Count), fmtTime(g.FirstSeen))
		if g.FirstSeenBeyond {
			b.WriteString(" or earlier")
		}
		fmt.Fprintf(&b, ", last seen %s", fmtTime(g.LastSeen))
		if len(g.Versions) > 0 {
			fmt.Fprintf(&b, ", versions %s", strings.Join(g.Versions, ", "))
		}
		if len(g.Frames) > 0 {
			fmt.Fprintf(&b, "; frames %s", strings.Join(g.Frames, " < "))
		}
		if len(g.Endpoints) > 0 {
			fmt.Fprintf(&b, "; in %s", strings.Join(g.Endpoints, ", "))
			if g.StatusCode != "" {
				fmt.Fprintf(&b, " (HTTP %s)", g.StatusCode)
			}
		}
		if g.TraceID != "" {
			fmt.Fprintf(&b, "; trace %s", g.TraceID)
		}
		b.WriteString("\n")
	}
	return truncate(b.String(), maxToolResultChars)
}

// formatNPlusOne renders the N+1 patterns as compact text.
func formatNPlusOne(service string, r NPlusOneResponse, limit int) string {
	from, to := time.UnixMilli(r.From).UTC().Format(time.RFC3339), time.UnixMilli(r.To).UTC().Format(time.RFC3339)
	if r.Mode != "traceql" {
		return fmt.Sprintf("N+1 patterns of %s: trace search unavailable (%s).", service, r.Note)
	}
	if limit <= 0 {
		limit = defaultToolQueries
	}
	var b strings.Builder
	fmt.Fprintf(&b, "N+1 patterns of %s, %s to %s, every request checked", service, from, to)
	if r.Requests > 0 {
		fmt.Fprintf(&b, " (%s requests)", fmtNum(float64(r.Requests)))
	}
	fmt.Fprintf(&b, ": %d requests ran one statement at least %d times.\n", r.AffectedRequests, r.Threshold)
	if r.Truncated {
		b.WriteString("The search hit its trace limit: the counts are a lower bound.\n")
	}
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: Tempo did not answer for %s.\n", strings.Join(r.Incomplete, ", "))
	}
	if r.Unattributed > 0 {
		fmt.Fprintf(&b, "%d repeat groups ran outside any request of the service (work started by a request that outlived it, such as a timer) and are left out.\n", r.Unattributed)
	}
	if len(r.Patterns) == 0 {
		b.WriteString("No N+1 pattern.\n")
		return b.String()
	}
	b.WriteString("Worst first by the time the repeated calls took:\n")
	for i, p := range r.Patterns {
		if i == limit {
			fmt.Fprintf(&b, "… %d more\n", len(r.Patterns)-limit)
			break
		}
		fmt.Fprintf(&b, "%d. %s (%s): [%s] %s, %d times per request (median, max %d) in %d", i+1, p.Endpoint, p.EndpointKind,
			p.DBSystem, truncateRunes(p.Statement, maxToolStatement), p.MedianRepeats, p.MaxRepeats, p.Requests)
		if p.EndpointRequests > 0 {
			fmt.Fprintf(&b, " of %s", fmtNum(float64(p.EndpointRequests)))
		}
		fmt.Fprintf(&b, " requests; the repeated calls take %s per request (%.0f%% of it), %s in total.\n",
			fmtMs(p.MedianTimeMs), p.MedianShare*100, fmtMs(p.TotalTimeMs))
		if w := p.Where; w != nil {
			switch {
			case len(w.Spread) > 0:
				sites := make([]string, 0, len(w.Spread))
				for _, s := range w.Spread {
					sites = append(sites, fmt.Sprintf("%s (%d)", s.Function, s.Count))
				}
				fmt.Fprintf(&b, "   No single loop: the calls come from %s.\n", strings.Join(sites, ", "))
			case w.InHandler:
				fmt.Fprintf(&b, "   Loop: in the request handler itself (%d of the %d calls).\n", w.Repeats, w.Of)
			default:
				fmt.Fprintf(&b, "   Loop: %s", w.Function)
				if w.Calls != "" {
					fmt.Fprintf(&b, " calls %s %d times", w.Calls, w.Iterations)
				}
				fmt.Fprintf(&b, " (%d of the %d calls).\n", w.Repeats, w.Of)
			}
		}
		ids := make([]string, 0, len(p.Examples))
		for _, e := range p.Examples {
			ids = append(ids, e.TraceID)
		}
		fmt.Fprintf(&b, "   Fix: %s Traces: %s\n", p.Remediation, strings.Join(ids, ", "))
	}
	return truncate(b.String(), maxToolResultChars)
}

// formatDatabaseServers renders the database servers and the statements' server numbers.
func formatDatabaseServers(service string, r DatabaseServersResponse, limit int) string {
	if r.Mode != "ok" {
		return fmt.Sprintf("Database servers of %s: unavailable (%s).", service, r.Note)
	}
	if limit <= 0 {
		limit = defaultToolQueries
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Database servers of %s (their exporters' numbers over the window).\n", service)
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer for %s.\n", strings.Join(r.Incomplete, ", "))
	}
	for _, s := range r.Servers {
		fmt.Fprintf(&b, "- [%s] %s: the app made %s calls (%s errors, p95 %s). Server %s, %s. Tied: %s\n", s.Host.System, s.Host.Address,
			fmtNum(s.Host.Calls), fmtNum(s.Host.Errors), fmtMs(s.Host.P95Ms), s.Target, map[bool]string{true: "up", false: "down at some point"}[s.Up], s.MatchedBy)
		parts := make([]string, 0, len(s.Stats))
		for _, st := range s.Stats {
			v := st.Text
			if v == "" {
				v = fmtStatValue(st)
			}
			if st.Status != "" {
				v += " [" + st.Status + "]"
			}
			parts = append(parts, st.Label+" "+v)
		}
		if len(parts) > 0 {
			fmt.Fprintf(&b, "  %s\n", strings.Join(parts, "; "))
		}
		for _, c := range s.Commands {
			fmt.Fprintf(&b, "  %s: server %s calls (this service %s), avg %.0fµs, p99 %.0fµs\n", c.Command, fmtNum(c.Calls), fmtNum(c.ClientCalls), c.AvgUs, c.P99Us)
		}
	}
	for _, h := range r.Unmatched {
		fmt.Fprintf(&b, "- [%s] %s: the app made %s calls; no server shown: %s\n", h.System, h.Address, fmtNum(h.Calls), h.Reason)
	}
	if len(r.Servers) == 0 && len(r.Unmatched) == 0 {
		b.WriteString("The service calls no database host in the window.\n")
	}
	if len(r.Statements) > 0 || r.AmbiguousStatements > 0 {
		fmt.Fprintf(&b, "MySQL's numbers per statement (%d matched to one digest; %d matched several and %d none, not shown):\n",
			len(r.Statements), r.AmbiguousStatements, r.UnmatchedStatements)
		if r.DigestTextLimit > 0 {
			fmt.Fprintf(&b, "(digest texts are cut at %d characters, so long statements often match several)\n", r.DigestTextLimit)
		}
	}
	for i, s := range r.Statements {
		if i == limit {
			fmt.Fprintf(&b, "… %d more\n", len(r.Statements)-limit)
			break
		}
		fmt.Fprintf(&b, "%d. %s\n   server: %s calls, avg %s, rows examined %.1f and sent %.1f per call, no index %.0f%%, %s temp tables on disk, lock %.2fms per call, %s errors",
			i+1, truncateRunes(s.Statement, maxToolStatement), fmtNum(s.Calls), fmtMs(s.AvgLatencyMs), s.RowsExaminedPerCall, s.RowsSentPerCall,
			s.NoIndexShare*100, fmtNum(s.TmpDiskTables), s.LockTimeMsPerCall, fmtNum(s.Errors))
		if len(s.Flags) > 0 {
			texts := make([]string, 0, len(s.Flags))
			for _, f := range s.Flags {
				texts = append(texts, f.Text)
			}
			fmt.Fprintf(&b, "; FLAGS: %s", strings.Join(texts, ", "))
		}
		b.WriteString("\n")
	}
	return truncate(b.String(), maxToolResultChars)
}

func fmtStatValue(s ServerStat) string {
	switch s.Unit {
	case "percent":
		return fmt.Sprintf("%.2f%%", s.Value)
	case "ms":
		return fmtMs(s.Value)
	case "s":
		return fmtMs(s.Value * 1000)
	case "bytes":
		return fmtBytes(s.Value)
	case "ops":
		return fmtNum(s.Value) + "/s"
	}
	return fmtNum(s.Value)
}
