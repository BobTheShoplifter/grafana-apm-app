package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The investigation's APM tools: the same exact numbers the service, endpoint and dependency
// pages show, computed from every span with TraceQL metrics (from span metrics for the windows
// spanMetricsWindow allows, as on the pages), plus raw TraceQL metrics for anything else. They answer in one call what would otherwise take many raw queries.

const maxAPMRows = 15

func apmInvestigationTools() []investigationTool {
	return []investigationTool{
		{
			name: "service_overview",
			description: "Exact numbers for a service from every request (span metrics or TraceQL metrics, not a sample): request rate, " +
				"error rate, p50/p95/p99; its endpoints, busiest by total time, with error rates and p95; what it calls " +
				"(databases, caches, HTTP hosts, queues) with calls per request, error rate, p95 and share of request " +
				"time; its callers; deployed versions with first/last seen, error rate and p95; and error groups with " +
				"their newest message and trace id. Good first call. Defaults to the service under investigation." +
				handlersToolNote + trafficShapeToolNote,
			properties: withTimeProps(map[string]any{
				"service":   map[string]any{"type": "string", "description": "Another service to look at instead (its name in resource.service.name)."},
				"namespace": map[string]any{"type": "string", "description": "That service's namespace (resource.service.namespace). Omitted, it is the investigated service's namespace when service is the investigated service, else any namespace."},
			}),
			run: runServiceOverviewTool,
		},
		{
			name: "endpoint_detail",
			description: "Exact numbers for one endpoint of the service (a server span name such as \"GET /v1/users/:id\", " +
				"or a consumer span name), from every span: rate, errors, p50/p95/p99, callers, downstream calls with " +
				"their share of the endpoint's time, versions, error groups, and the span summary (which spans each " +
				"request runs, how many, how long). Take endpoint names from service_overview." +
				trafficShapeToolNote,
			properties: withTimeProps(map[string]any{
				"endpoint":  map[string]any{"type": "string", "description": "The endpoint's span name, exactly."},
				"kind":      map[string]any{"type": "string", "enum": []string{"server", "consumer"}, "description": "server (default) or consumer."},
				"service":   map[string]any{"type": "string", "description": "Another service instead of the investigated one."},
				"namespace": map[string]any{"type": "string", "description": "That service's namespace."},
			}),
			required: []string{"endpoint"},
			run:      runEndpointDetailTool,
		},
		{
			name: "dependency_detail",
			description: "Exact numbers for one dependency (an external host, a database host or a queue host) from every " +
				"call to it by every service: calls, errors, p50/p95/p99, total time spent, operations per calling service, " +
				"and error groups (exception or error type, status code, newest message, trace id). Pass the name " +
				"service_overview and endpoint_detail print after \"dependency_detail name:\" in their calls-out list.",
			properties: withTimeProps(map[string]any{
				"name": map[string]any{"type": "string", "description": "The host (server.address), database name (db.name) or peer.service."},
			}),
			required: []string{"name"},
			run:      runDependencyDetailTool,
		},
		{
			name: "traceql_metrics",
			description: "Run a TraceQL metrics query over every span (Tempo), for anything the other tools do not cover. " +
				"Examples: {resource.service.name=\"api\" && status=error} | rate() by (span:name); " +
				"{resource.service.name=\"api\" && span:kind=server} | quantile_over_time(span:duration, .99) by (span:name); " +
				"{resource.service.name=\"api\" && span:name=\"GET /x\"} >> {span:kind=client} | sum_over_time(span:duration) by (span.server.address). " +
				"Functions: rate, count_over_time, sum_over_time, avg_over_time, min/max_over_time, quantile_over_time, " +
				"histogram_over_time, then optionally | topk(n). Durations are in seconds.",
			properties: withTimeProps(map[string]any{
				"query":   map[string]any{"type": "string", "description": "The TraceQL metrics query."},
				"instant": map[string]any{"type": "boolean", "description": "One value per series over the whole range instead of a series. Default false."},
			}),
			required: []string{"query"},
			run:      runTraceQLMetricsTool,
		},
	}
}

// tempoAPI for the investigation: Grafana's proxy to the investigation's traces datasource,
// with the request's auth.
func (inv *investigation) tempo() (*tempoAPI, error) {
	base := inv.app.tempoURL(inv.env)
	if base == "" {
		return nil, errors.New("no traces datasource is configured")
	}
	return &tempoAPI{base: base, headers: inv.headers, token: inv.token, client: inv.http}, nil
}

type apmServiceArgs struct {
	Service   string `json:"service"`
	Namespace string `json:"namespace"`
	timeArgs
}

// serviceArg is the service a tool looks at: the investigated one by default. A namespace
// left out stays the investigated service's for that service, and matches any namespace for
// another service.
func (inv *investigation) serviceArg(a apmServiceArgs) (string, string) {
	svc, ns := strings.TrimSpace(a.Service), strings.TrimSpace(a.Namespace)
	if svc == "" || (svc == inv.service && ns == "") {
		return inv.namespace, inv.service
	}
	return ns, svc
}

func runServiceOverviewTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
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
	shape := inv.startTrafficShape(ctx, api, trafficScope{namespace: ns, service: svc}, start, end)
	ctx, src := inv.detailSources(ctx, api)
	handlers := inv.app.startServiceHandlers(ctx, src.prom, queries.ParseNamespace(ns), queries.MustSanitizeLabel(svc), inv.env, start, end)
	resp := inv.app.detail(ctx, src, detailTarget{namespace: ns, service: svc, env: inv.env}, detailScope{service: true, errorGroups: true}, start, end, log.DefaultLogger)
	return withServiceHandlers(withTrafficShape(formatRequestDetail("Service "+svc, resp, start, end), shape()), handlers()), nil
}

// detailSources are the investigation's Tempo and metrics store for a detail, and a context
// the capability probe can read the metrics client from.
func (inv *investigation) detailSources(ctx context.Context, api *tempoAPI) (context.Context, detailSources) {
	src := detailSources{tempo: api}
	if c, err := inv.promClient(); err == nil {
		src.prom = c.WithMaxResponseBytes(spanMetricsMaxResponse)
		ctx = withAuthContext(ctx, c)
	}
	return ctx, src
}

func runEndpointDetailTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		Endpoint string `json:"endpoint"`
		Kind     string `json:"kind"`
		apmServiceArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if strings.TrimSpace(args.Endpoint) == "" {
		return "", errors.New("endpoint is required")
	}
	kind := args.Kind
	if !endpointKinds[kind] {
		kind = "server"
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
	shape := inv.startTrafficShape(ctx, api, trafficScope{namespace: ns, service: svc, endpoint: args.Endpoint, kind: kind}, start, end)
	ctx, src := inv.detailSources(ctx, api)
	t := detailTarget{namespace: ns, service: svc, env: inv.env, endpoint: args.Endpoint, kind: kind}
	resp := inv.app.detail(ctx, src, t, detailScope{errorGroups: true}, start, end, log.DefaultLogger)
	return withTrafficShape(formatRequestDetail(fmt.Sprintf("Endpoint %q of %s", args.Endpoint, svc), resp, start, end), shape()), nil
}

func runDependencyDetailTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		Name string `json:"name"`
		timeArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if strings.TrimSpace(args.Name) == "" {
		return "", errors.New("name is required")
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	api, err := inv.tempo()
	if err != nil {
		return "", err
	}
	name := dependencyToolName(args.Name)
	resp := inv.app.dependencyAnalysis(ctx, api, name, start, end, log.DefaultLogger)
	return formatDependencyAnalysis(name, resp, start, end), nil
}

// dependencyToolName takes the host out of a display name such as "postgresql · db:5432",
// in case the model passes the label instead of the name.
func dependencyToolName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndex(name, " · "); i >= 0 {
		name = strings.TrimSpace(name[i+len(" · "):])
	}
	return name
}

func runTraceQLMetricsTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		Query   string `json:"query"`
		Instant bool   `json:"instant"`
		timeArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if !strings.Contains(args.Query, "|") {
		return "", errors.New("a TraceQL metrics query needs a pipeline, e.g. {…} | rate()")
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	api, err := inv.tempo()
	if err != nil {
		return "", err
	}
	if args.Instant {
		series, err := api.metricsInstant(ctx, args.Query, start, end)
		if err != nil {
			return "", err
		}
		return formatTraceQLSeries(series, true), nil
	}
	series, err := api.metricsRange(ctx, args.Query, start, end, metricsStep(start, end))
	if err != nil {
		return "", err
	}
	return formatTraceQLSeries(series, false), nil
}

func formatTraceQLSeries(series []tmSeries, instant bool) string {
	if len(series) == 0 {
		return "No series matched."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d series", len(series))
	if len(series) > maxToolSeries {
		fmt.Fprintf(&b, " (showing %d; filter or topk to see the rest)", maxToolSeries)
		series = series[:maxToolSeries]
	}
	b.WriteString(".\n")
	for _, s := range series {
		b.WriteString(formatLabels(s.Labels))
		if instant {
			fmt.Fprintf(&b, " = %s\n", fmtNum(finite(s.Value)))
			continue
		}
		values := make([][2]any, 0, len(s.Points))
		for _, p := range s.Points {
			values = append(values, [2]any{float64(p.TimeMs) / 1000, strconv.FormatFloat(p.Value, 'f', -1, 64)})
		}
		b.WriteString(summariseSeries(values))
	}
	return truncate(b.String(), maxToolResultChars)
}

func fmtMs(ms float64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.2fs", ms/1000)
	}
	return fmt.Sprintf("%.1fms", ms)
}

func fmtTime(ms int64) string {
	if ms == 0 {
		return "-"
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// formatRequestDetail renders a service overview or endpoint detail as compact text.
func formatRequestDetail(title string, r EndpointDetailResponse, start, end time.Time) string {
	if r.Mode != "traceql" {
		return fmt.Sprintf("%s: no trace metrics (%s).", title, r.Note)
	}
	var b strings.Builder
	s := r.Summary
	if r.Source == "spanmetrics" {
		writeSpanMetricsHeader(&b, title, r, start, end)
	} else {
		fmt.Fprintf(&b, "%s, %s to %s, from every span.\n", title, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
		if len(r.Incomplete) > 0 {
			fmt.Fprintf(&b, "INCOMPLETE: Tempo did not answer for %s. Numbers in those parts read 0 but are unknown; do not treat them as zero. Retry with a shorter window.\n",
				strings.Join(r.Incomplete, ", "))
		}
	}
	fmt.Fprintf(&b, "Requests %s (%.3f/s), errors %s (%.2f%%), p50 %s, p95 %s, p99 %s. Requests with no traced caller: %.3f/s.\n",
		fmtNum(s.Requests), s.Rate, fmtNum(s.Errors), s.ErrorRate, fmtMs(s.P50Ms), fmtMs(s.P95Ms), fmtMs(s.P99Ms), s.UntracedRate)

	if len(r.Endpoints) > 0 {
		b.WriteString("\nEndpoints (busiest by total time):\n")
		for i, e := range r.Endpoints {
			if i == maxAPMRows {
				fmt.Fprintf(&b, "… %d more\n", len(r.Endpoints)-maxAPMRows)
				break
			}
			fmt.Fprintf(&b, "- %q (%s): %s requests, %.2f%% errors, p50 %s, p95 %s, p99 %s, total %.1fs\n",
				e.Name, e.Kind, fmtNum(e.Requests), e.ErrorRate, fmtMs(e.P50Ms), fmtMs(e.P95Ms), fmtMs(e.P99Ms), e.TotalSec)
		}
		// The ones with the most errors, if not already near the top.
		byErr := append([]ServiceEndpointRow(nil), r.Endpoints...)
		sort.Slice(byErr, func(i, j int) bool { return byErr[i].Errors > byErr[j].Errors })
		if len(byErr) > 0 && byErr[0].Errors > 0 {
			b.WriteString("Most errors: ")
			for i := 0; i < len(byErr) && i < 5 && byErr[i].Errors > 0; i++ {
				fmt.Fprintf(&b, "%q %s (%.1f%%); ", byErr[i].Name, fmtNum(byErr[i].Errors), byErr[i].ErrorRate)
			}
			b.WriteString("\n")
		}
	}
	if len(r.Downstreams) > 0 {
		if r.CallShares {
			b.WriteString("\nCalls out (share of all the service's call time, background jobs included; calls per request unknown):\n")
		} else {
			b.WriteString("\nCalls out (share of request time):\n")
		}
		for i, d := range r.Downstreams {
			if i == maxAPMRows {
				break
			}
			if r.CallShares {
				fmt.Fprintf(&b, "- %s [%s]: %.3f/s, %.2f%% errors, p95 %s, %.1f%% of call time",
					d.Name, d.Type, d.Rate, d.ErrorRate, fmtMs(d.P95Ms), d.TimeShare*100)
			} else {
				fmt.Fprintf(&b, "- %s [%s]: %.2f calls/request, %.3f/s, %.2f%% errors, p95 %s, %.1f%% of time",
					d.Name, d.Type, d.PerRequest, d.Rate, d.ErrorRate, fmtMs(d.P95Ms), d.TimeShare*100)
			}
			if d.Address != "" {
				fmt.Fprintf(&b, " (dependency_detail name: %s)", d.Address)
			}
			b.WriteString("\n")
		}
	}
	if len(r.Upstreams) > 0 {
		b.WriteString("\nCallers:\n")
		for i, u := range r.Upstreams {
			if i == maxAPMRows {
				break
			}
			fmt.Fprintf(&b, "- %s: %.3f/s, %.2f%% errors, caller-side p95 %s\n", u.Name, u.Rate, u.ErrorRate, fmtMs(u.P95Ms))
		}
	}
	if len(r.Versions) > 0 {
		b.WriteString("\nVersions (newest first):\n")
		for i, v := range r.Versions {
			if i == 8 {
				break
			}
			fmt.Fprintf(&b, "- %s: first seen %s, last seen %s%s, %.3f/s, %.2f%% errors, p95 %s\n",
				v.Version, fmtTime(v.FirstSeen), fmtTime(v.LastSeen), map[bool]string{true: " (active)", false: ""}[v.Active], v.Rate, v.ErrorRate, fmtMs(v.P95Ms))
		}
	}
	writeStatusErrors(&b, r)
	if len(r.Errors) > 0 {
		b.WriteString("\nError groups (newest first):\n")
		for i, e := range r.Errors {
			if i == maxAPMRows {
				break
			}
			where := e.Where
			if where == "" {
				where = "the request span"
			}
			fmt.Fprintf(&b, "- %s at %s", orDefault(e.Type, "error"), where)
			if e.StatusCode != "" {
				fmt.Fprintf(&b, " (HTTP %s)", e.StatusCode)
			}
			fmt.Fprintf(&b, ": %s times, first %s, last %s", fmtNum(e.Count), fmtTime(e.FirstSeen), fmtTime(e.LastSeen))
			if e.Message != "" {
				fmt.Fprintf(&b, ", message %q", truncate(e.Message, 200))
			}
			if e.TraceID != "" {
				fmt.Fprintf(&b, ", trace %s", e.TraceID)
			}
			b.WriteString("\n")
		}
	}
	if len(r.SpansDownstream) > 0 {
		b.WriteString("\nSpans inside each request (by time spent):\n")
		for i, sp := range r.SpansDownstream {
			if i == maxAPMRows {
				break
			}
			fmt.Fprintf(&b, "- %s %q [%s]: %.2f per request, avg %s, %.2f%% errors, %.1f%% of time\n",
				sp.Service, sp.Span, sp.Kind, sp.PerRequest, fmtMs(sp.AvgMs), sp.ErrorRate, sp.TimeShare*100)
		}
	}
	return truncate(b.String(), maxToolResultChars)
}

// writeStatusErrors lists the failed requests by HTTP or gRPC status code (span metrics only).
func writeStatusErrors(b *strings.Builder, r EndpointDetailResponse) {
	if len(r.ErrorsByStatus) == 0 {
		return
	}
	b.WriteString("\nFailed requests by status code")
	if r.StatusCodesFrom > 0 {
		fmt.Fprintf(b, " (from %s on only)", fmtTime(r.StatusCodesFrom))
	}
	b.WriteString(": ")
	for i, e := range r.ErrorsByStatus {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%s %s", statusText(e.StatusCode, e.Protocol), fmtNum(e.Count))
	}
	b.WriteString("\n")
}

// stepWords names a span-metric step: "per-minute", "5-minute", "hourly", "3-hourly", "daily".
func stepWords(ms int64) string {
	switch d := time.Duration(ms) * time.Millisecond; {
	case d >= 24*time.Hour:
		return "daily"
	case d > time.Hour:
		return fmt.Sprintf("%d-hourly", int(d/time.Hour))
	case d == time.Hour || d <= 0:
		return "hourly"
	case d <= time.Minute:
		return "per-minute"
	default:
		return fmt.Sprintf("%d-minute", int(d/time.Minute))
	}
}

// writeSpanMetricsHeader opens a span-metric answer: where its numbers come from, which parts
// cover only the end of the window, and what did not answer.
func writeSpanMetricsHeader(b *strings.Builder, title string, r EndpointDetailResponse, start, end time.Time) {
	step := stepWords(r.MetricsStepMs)
	fmt.Fprintf(b, "%s, %s to %s, from span metrics (every request, %s totals; p50/p95/p99 are interpolated in power-of-two latency buckets, as TraceQL's are).\n",
		title, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), step)
	if r.LatencyCapMs > 0 {
		fmt.Fprintf(b, "A percentile of %s means at least %s (the highest latency bucket).\n", fmtMs(r.LatencyCapMs), fmtMs(r.LatencyCapMs))
	}
	if len(r.TraceSections) > 0 {
		if r.TraceFrom > 0 {
			fmt.Fprintf(b, "From the traces of %s to %s only: %s.\n", fmtTime(r.TraceFrom), fmtTime(r.TraceTo), strings.Join(r.TraceSections, ", "))
		} else {
			fmt.Fprintf(b, "No traces are kept this far back, so these are empty: %s.\n", strings.Join(r.TraceSections, ", "))
		}
	}
	if r.VersionsFrom > 0 {
		fmt.Fprintf(b, "Versions cover only %s onwards (span metrics carry the version from then).\n", fmtTime(r.VersionsFrom))
	}
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(b, "INCOMPLETE: no answer for %s. Numbers in those parts read 0 but are unknown; do not treat them as zero. Retry later.\n",
			strings.Join(r.Incomplete, ", "))
	}
}

func formatDependencyAnalysis(name string, r DependencyAnalysisResponse, start, end time.Time) string {
	if r.Mode != "traceql" {
		return fmt.Sprintf("Dependency %s: no trace metrics (%s).", name, r.Note)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Dependency %s, %s to %s, from every call.\n", name, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	if r.Partial {
		fmt.Fprintf(&b, "INCOMPLETE: %s. Do not treat those numbers as zero; retry with a shorter window.\n", r.Note)
	}
	fmt.Fprintf(&b, "Calls %s, errors %s (%.2f%%), p50 %s, p95 %s, p99 %s, total time spent %.1fs.\n",
		fmtNum(r.Calls), fmtNum(r.Errors), pct(r.Errors, r.Calls), fmtMs(r.P50Ms), fmtMs(r.P95Ms), fmtMs(r.P99Ms), r.TotalSec)
	if len(r.Operations) > 0 {
		b.WriteString("\nOperations (by total time):\n")
		for i, o := range r.Operations {
			if i == maxAPMRows {
				break
			}
			fmt.Fprintf(&b, "- %q from %s: %s calls, %.2f%% errors, p95 %s, total %.1fs\n",
				o.Operation, o.Service, fmtNum(o.Calls), o.ErrorRate, fmtMs(o.P95Ms), o.TotalSec)
		}
	}
	if len(r.ErrorGroups) > 0 {
		b.WriteString("\nError groups:\n")
		for i, e := range r.ErrorGroups {
			if i == maxAPMRows {
				break
			}
			fmt.Fprintf(&b, "- %s from %s", orDefault(e.Type, "error"), orDefault(e.Where, "unknown"))
			if e.StatusCode != "" && e.StatusCode != e.Type {
				fmt.Fprintf(&b, " (HTTP %s)", e.StatusCode)
			}
			fmt.Fprintf(&b, ": %s times, last %s", fmtNum(e.Count), fmtTime(e.LastSeen))
			if e.Message != "" {
				fmt.Fprintf(&b, ", message %q", truncate(e.Message, 200))
			}
			if e.TraceID != "" {
				fmt.Fprintf(&b, ", trace %s", e.TraceID)
			}
			b.WriteString("\n")
		}
	}
	return truncate(b.String(), maxToolResultChars)
}
