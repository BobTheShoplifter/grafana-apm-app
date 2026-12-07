package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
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
			description: "The service's database statements from every client span (TraceQL metrics, not a sample), slowest " +
				"by total time: the normalized statement (literals replaced by ?), database system, calls, errors, total " +
				"time, share of the service's database time, average and p95, and for the top ones a TraceQL query that " +
				"finds spans running it (for search_traces). Redis-like stores are listed by command. Defaults to the " +
				"service under investigation.",
			properties: serviceProps(map[string]any{
				"limit": map[string]any{"type": "integer", "description": "How many statements to list (default 15, at most 50)."},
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
		Limit int `json:"limit"`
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
