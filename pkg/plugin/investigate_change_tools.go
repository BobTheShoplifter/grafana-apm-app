package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The investigation's change tools: what changed for a service (the Backend tab's flags) and
// a deploy before against after (its deployment comparison), as text.

func changeInvestigationTools() []investigationTool {
	return []investigationTool{
		{
			name: "what_changed",
			description: "What changed for a service in the window, from every request: the window against the same hours " +
				"last week (span metrics) and against the hour before the latest deploy, plus error types that are new " +
				"(traces). Flags only clear changes in p95 latency, error rate and request volume, for the service and its " +
				"endpoints, and says so when nothing changed. Also names the latest deploy (version, time, previous " +
				"version) and lists each window's numbers. Then lists every change to the service, its namespace and the " +
				"nodes its pods ran on in the window: deploys and config-only rollouts, Argo Rollouts state, autoscaling " +
				"(3 → 6), container restarts with their reason and exit code, containers that cannot start, node drains, " +
				"additions and removals, evictions, Kubernetes Warning events, ConfigMap edits and Argo CD syncs; nearest " +
				"to `at` first when given. Call it early, after service_overview, and again with start/end and `at` around " +
				"a spike you found.",
			properties: withTimeProps(map[string]any{
				"service":   map[string]any{"type": "string", "description": "Another service to look at instead (its name in resource.service.name)."},
				"namespace": map[string]any{"type": "string", "description": "That service's namespace."},
				"at":        map[string]any{"type": "string", "description": "RFC3339 time of a spike: changes are listed nearest to it first."},
			}),
			run: runWhatChangedTool,
		},
		{
			name: "deployment_compare",
			description: "One deploy of the service, before against after: requests, error rate and p50/p95/p99 in equally " +
				"long windows on both sides of the moment the version first served a request (span metrics, every " +
				"request), the endpoints that got slower or more error-prone (and better), and error types new after " +
				"the deploy (traces). Pass the version as service_overview lists it; omitted, the latest deploy.",
			properties: map[string]any{
				"version":        map[string]any{"type": "string", "description": "The version (resource attribute service.version). Default: the latest deploy."},
				"window_minutes": map[string]any{"type": "integer", "description": "Length of each side, 5-1440 minutes. Default 60; shorter when the deploy is more recent."},
				"service":        map[string]any{"type": "string", "description": "Another service instead of the investigated one."},
				"namespace":      map[string]any{"type": "string", "description": "That service's namespace."},
			},
			run: runDeploymentCompareTool,
		},
		{
			name: "weekly_report",
			description: "The weekly report for a namespace or one service: each service's requests, error rate, p95 and p99 " +
				"over 7 full days (UTC) against the 7 days before, from every request (span metrics), flagged with the same " +
				"rules as what_changed; the endpoints that regressed most; deploys (versions that started serving); error " +
				"budget used; and error types new that week (traces). The most important regression comes first; quiet " +
				"services get one line. Good for \"what got worse this week\" across a team's services.",
			properties: map[string]any{
				"namespace": map[string]any{"type": "string", "description": "The namespace. Default: the investigated service's namespace."},
				"service":   map[string]any{"type": "string", "description": "One service instead of the whole namespace."},
				"week": map[string]any{"type": "string", "description": "The week's last day, YYYY-MM-DD (UTC). Default: " +
					"yesterday (the last 7 full days). \"24h\" compares the last 24 hours with the same hours a week earlier."},
			},
			run: runWeeklyReportTool,
		},
	}
}

func runWeeklyReportTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		Namespace string `json:"namespace"`
		Service   string `json:"service"`
		Week      string `json:"week"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	ns := strings.TrimSpace(args.Namespace)
	if ns == "" {
		ns = inv.namespace
	}
	svc := strings.TrimSpace(args.Service)
	if (ns != "" && queries.MustSanitizeLabel(ns) == "") || (svc != "" && queries.MustSanitizeLabel(svc) == "") {
		return "", errors.New("namespace or service is not a valid name")
	}
	if ns == "" && svc == "" {
		return "", errors.New("pass a namespace or a service")
	}
	period, week := "week", strings.TrimSpace(args.Week)
	if week == "24h" {
		period, week = "24h", ""
	}
	win, err := reportWindowFor(period, week, time.Now())
	if err != nil {
		return "", err
	}
	ctx, src := inv.changeSources(ctx)
	if src.prom == nil {
		return "", errors.New("no metrics datasource is configured")
	}
	r := reportRequest{namespace: ns, service: svc, env: inv.env, win: win, latency: true, errorTypes: true, target: reportDefaultSLO}
	report := inv.app.weeklyReport(ctx, src, inv.headers.Get("X-Grafana-Org-Id"), r)
	return truncate(renderWeeklyReportMarkdown(report), maxToolResultChars), nil
}

// changeSources builds the datasources for the change tools with the investigation's auth.
func (inv *investigation) changeSources(ctx context.Context) (context.Context, changeSources) {
	var src changeSources
	if base := inv.app.proxyURL(inv.app.settings.MetricsDataSource.Resolve(inv.env).UID); base != "" {
		src.prom = queries.NewPrometheusClient(base, inv.token).WithAuthHeaders(inv.headers)
		ctx = withAuthContext(ctx, src.prom)
	}
	src.caps = inv.app.cachedOrDetectCapabilities(ctx)
	if api, err := inv.tempo(); err == nil {
		src.tempo = api
	}
	return ctx, src
}

// changeServiceArg is serviceArg with the names made safe for PromQL label matchers.
func (inv *investigation) changeServiceArg(a apmServiceArgs) (string, string, error) {
	ns, svc := inv.serviceArg(a)
	svc, ns = queries.MustSanitizeLabel(svc), queries.MustSanitizeLabel(ns)
	if svc == "" {
		return "", "", errors.New("service is not a valid name")
	}
	return ns, svc, nil
}

func runWhatChangedTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		At string `json:"at"`
		apmServiceArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	var at time.Time
	if args.At != "" {
		if at, err = time.Parse(time.RFC3339, args.At); err != nil {
			return "", fmt.Errorf("at is not an RFC3339 time: %v", err)
		}
	}
	ns, svc, err := inv.changeServiceArg(args.apmServiceArgs)
	if err != nil {
		return "", err
	}
	ctx, src := inv.changeSources(ctx)
	if src.prom == nil {
		return "", errors.New("no metrics datasource is configured")
	}
	var flags ServiceChangesResponse
	var events ChangesResponse
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		flags = inv.app.serviceChanges(ctx, src, ns, svc, inv.env, start, end)
	}()
	go func() {
		defer wg.Done()
		evSrc := changeEventSources{prom: src.prom, loki: inv.app.changeLoki(inv.headers, inv.token, inv.env),
			runtime: inv.app.cachedOrDetectCapabilities(ctx).Security.RuntimeEvents}
		events = inv.app.changeEvents(ctx, evSrc, changeTarget{namespace: ns, service: svc}, inv.env, start, end)
	}()
	wg.Wait()
	text := formatServiceChanges(svc, flags, start, end) + "\n" + formatChangeEvents(events, at)
	return truncate(text, maxToolResultChars), nil
}

func runDeploymentCompareTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		Version       string `json:"version"`
		WindowMinutes int    `json:"window_minutes"`
		apmServiceArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	ns, svc, err := inv.changeServiceArg(args.apmServiceArgs)
	if err != nil {
		return "", err
	}
	ctx, src := inv.changeSources(ctx)
	if src.tempo == nil {
		return "", errors.New("no traces datasource is configured; the deploy time comes from the traces")
	}
	now := time.Now()
	if inv.end.Before(now) {
		now = inv.end
	}
	version := strings.TrimSpace(args.Version)
	if version == "" {
		// Seven days of versions: span metrics answer in time where TraceQL may not.
		scan := inv.app.scanChanges(ctx, src, ns, svc, inv.env, now.Add(-tracesReach), now, time.Time{}, true)
		for i := len(scan.deploys) - 1; i >= 0; i-- {
			if scan.deploys[i].Version != "" {
				version = scan.deploys[i].Version
				break
			}
		}
		if version == "" {
			return fmt.Sprintf("No deploy of %s found in the last 7 days of traces (no new service.version started serving).", svc), nil
		}
	}
	if len(version) > 256 {
		return "", errors.New("version is too long")
	}
	window := time.Duration(args.WindowMinutes) * time.Minute
	resp := inv.app.compareDeployment(ctx, src, ns, svc, inv.env, version, window, now)
	return formatDeploymentComparison(svc, resp), nil
}

// fmtWindow renders a whole-minute duration as "45m", "1h", "1h30m".
func fmtWindow(d time.Duration) string {
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}

func fmtUTC(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func describeDeploy(d *DeployEvent) string {
	if d.Version == "" {
		return fmt.Sprintf("a rollout (new ReplicaSet, no version on the spans) at %s", fmtUTC(d.At))
	}
	s := fmt.Sprintf("version %s at %s", d.Version, fmtUTC(d.At))
	if d.Previous != "" {
		s += ", replacing " + d.Previous
	}
	return s
}

// formatServiceChanges renders the flags and the compared windows as compact text.
func formatServiceChanges(svc string, r ServiceChangesResponse, start, end time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "What changed for %s, %s to %s.\n", svc, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer for %s; those comparisons are missing, not clean.\n", strings.Join(r.Incomplete, ", "))
	}
	if r.Deploy != nil {
		fmt.Fprintf(&b, "Latest deploy: %s.\n", describeDeploy(r.Deploy))
	} else {
		b.WriteString("No deploy found in the window or the day before it.\n")
	}
	if r.Quiet {
		b.WriteString("Too little traffic in the window (under 100 requests) to compare.\n")
	}
	var checked []string
	if r.LastWeekChecked {
		checked = append(checked, "the same hours last week")
	}
	if r.DeployChecked {
		checked = append(checked, "the hour before the latest deploy")
	}
	if r.ErrorTypesChecked {
		checked = append(checked, "error types seen before the window (new error types)")
	}
	if len(checked) > 0 {
		fmt.Fprintf(&b, "Compared with: %s.\n", strings.Join(checked, "; "))
	}
	if len(r.Flags) == 0 && !r.Quiet {
		b.WriteString("\nNo unusual changes.\n")
	}
	if len(r.Flags) > 0 {
		b.WriteString("\nFlags (most important first):\n")
		for _, f := range r.Flags {
			fmt.Fprintf(&b, "- [%s] %s: %s", f.Severity, f.Title, f.Detail)
			if f.DeployedAt != 0 {
				fmt.Fprintf(&b, " (deploy at %s)", fmtUTC(f.DeployedAt))
			}
			if f.Endpoint != "" {
				fmt.Fprintf(&b, " (endpoint_detail endpoint: %q, kind %s)", f.Endpoint, f.EndpointKind)
			}
			b.WriteString("\n")
		}
	}
	if len(r.Windows) > 0 {
		b.WriteString("\nWindows (span metrics, every request):\n")
		names := map[string]string{"current": "this window", "last_week": "same hours last week", "before_deploy": "hour before the deploy", "since_deploy": "since the deploy"}
		for _, w := range r.Windows {
			fmt.Fprintf(&b, "- %s (%s to %s): %s requests, %.2f%% errors, p50 %s, p95 %s, p99 %s\n",
				orDefault(names[w.Key], w.Key), fmtUTC(w.From), fmtUTC(w.To), fmtNum(roundTo(w.Requests, 0)), w.ErrorRate, fmtMs(w.P50Ms), fmtMs(w.P95Ms), fmtMs(w.P99Ms))
		}
	}
	return truncate(b.String(), maxToolResultChars)
}

// formatDeploymentComparison renders a deployment comparison as compact text.
func formatDeploymentComparison(svc string, r DeploymentComparison) string {
	if r.Mode != "ok" {
		return fmt.Sprintf("Deploy of %s %s: cannot compare. %s", svc, r.Version, r.Note)
	}
	var b strings.Builder
	w := time.Duration(r.WindowSec) * time.Second
	fmt.Fprintf(&b, "Deploy of %s version %s at %s", svc, r.Version, fmtUTC(r.DeployedAt))
	if r.Previous != "" {
		fmt.Fprintf(&b, " (replacing %s)", r.Previous)
	}
	fmt.Fprintf(&b, ": the %s before against the %s after, every request (span metrics).\n", fmtWindow(w), fmtWindow(w))
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer for %s; those numbers read 0 but are unknown.\n", strings.Join(r.Incomplete, ", "))
	}
	fmt.Fprintf(&b, "The version served %.0f%% of the requests after the deploy.\n", r.VersionShare*100)
	be, af := r.Before, r.After
	fmt.Fprintf(&b, "Requests: %s (%.3f/s) -> %s (%.3f/s)\n", fmtNum(roundTo(be.Requests, 0)), be.Rate, fmtNum(roundTo(af.Requests, 0)), af.Rate)
	fmt.Fprintf(&b, "Error rate: %.2f%% -> %.2f%%\n", be.ErrorRate, af.ErrorRate)
	fmt.Fprintf(&b, "p50 %s -> %s, p95 %s -> %s, p99 %s -> %s\n", fmtMs(be.P50Ms), fmtMs(af.P50Ms), fmtMs(be.P95Ms), fmtMs(af.P95Ms), fmtMs(be.P99Ms), fmtMs(af.P99Ms))
	writeChanges := func(title string, rows []EndpointChange) {
		if len(rows) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s:\n", title)
		for _, c := range rows {
			fmt.Fprintf(&b, "- %q (%s): p95 %s -> %s, errors %.2f%% -> %.2f%%, requests %s -> %s\n",
				c.Name, c.Kind, fmtMs(c.BeforeP95Ms), fmtMs(c.AfterP95Ms), c.BeforeErrorRate, c.AfterErrorRate,
				fmtNum(roundTo(c.BeforeRequests, 0)), fmtNum(roundTo(c.AfterRequests, 0)))
		}
	}
	writeChanges("Endpoints that got worse", r.Regressions)
	writeChanges("Endpoints that got better", r.Improvements)
	switch {
	case !r.ErrorTypesChecked:
		b.WriteString("\nError types: not compared (the traces do not cover the window before the deploy).\n")
	case len(r.ErrorTypes) == 0:
		b.WriteString("\nNo new or sharply grown error types after the deploy.\n")
	default:
		b.WriteString("\nError types after the deploy:\n")
		for _, e := range r.ErrorTypes {
			state := "grew"
			if e.New {
				state = "NEW"
			}
			fmt.Fprintf(&b, "- %s %s: %s before, %s after", state, e.Type, fmtNum(e.Before), fmtNum(e.After))
			if e.Where != "" {
				fmt.Fprintf(&b, ", mostly in %q", e.Where)
			}
			b.WriteString("\n")
		}
	}
	return truncate(b.String(), maxToolResultChars)
}
