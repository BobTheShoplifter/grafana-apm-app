package plugin

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func changeNames(cs []EndpointChange) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func TestEndpointChanges(t *testing.T) {
	before := win(10_000, 50, 100,
		ep("GET /slower", 3_000, 0, 100),
		ep("POST /failing", 3_000, 3, 80),
		ep("GET /faster", 2_000, 0, 900),
		ep("GET /same", 1_500, 15, 50),
		ep("GET /tiny", 10, 0, 10),
		ep("GET /assets/app.css", 400, 0, 5),
	)
	after := win(10_000, 400, 100,
		ep("GET /slower", 3_000, 0, 450),
		ep("POST /failing", 3_000, 300, 85),
		ep("GET /faster", 2_000, 0, 200),
		ep("GET /same", 1_500, 16, 55),
		ep("GET /tiny", 10, 5, 5_000),
		ep("GET /assets/app.css", 400, 0, 900),
	)
	reg, imp := endpointChanges(before, after)
	if got := strings.Join(changeNames(reg), ","); got != "GET /slower,POST /failing" {
		t.Errorf("regressions = %s", got)
	}
	if got := strings.Join(changeNames(imp), ","); got != "GET /faster" {
		t.Errorf("improvements = %s", got)
	}
	f := reg[1]
	if f.BeforeErrorRate != 0.1 || f.AfterErrorRate != 10 || f.BeforeP95Ms != 80 || f.AfterP95Ms != 85 || f.AfterRequests != 3_000 {
		t.Errorf("POST /failing = %+v", f)
	}
	mixedBefore := win(1_000, 170, 60, ep("GET /mixed", 1_000, 170, 60))
	mixedAfter := win(1_000, 40, 105, ep("GET /mixed", 1_000, 40, 105))
	if reg, imp := endpointChanges(mixedBefore, mixedAfter); len(reg) != 0 || len(imp) != 1 {
		t.Errorf("p95 +75%% with errors 17%% -> 4%% is better on the whole: worse %v, better %v", changeNames(reg), changeNames(imp))
	}
	if r, i := endpointChanges(nil, after); len(r) != 0 || i == nil {
		t.Error("no before window: empty lists")
	}
}

func TestErrorTypeChanges(t *testing.T) {
	deploy := int64(1_700_000_000_000)
	pt := func(minutes int, v float64) tmPoint {
		return tmPoint{TimeMs: deploy + int64(minutes)*time.Minute.Milliseconds(), Value: v}
	}
	series := []tmSeries{
		{Labels: map[string]string{"event.exception.type": "TimeoutError", "name": "GET /a"}, Points: []tmPoint{pt(1, 4)}},
		{Labels: map[string]string{"event.exception.type": "TimeoutError", "name": "GET /b"}, Points: []tmPoint{pt(2, 9)}},
		{Labels: map[string]string{"event.exception.type": "ZodError", "name": "POST /c"}, Points: []tmPoint{pt(-5, 2), pt(5, 40)}},
		{Labels: map[string]string{"event.exception.type": "SteadyError", "name": "POST /c"}, Points: []tmPoint{pt(-5, 20), pt(5, 22)}},
		{Labels: map[string]string{"event.exception.type": "OnceError", "name": "POST /c"}, Points: []tmPoint{pt(5, 1)}},
		{Labels: map[string]string{"event.exception.type": "", "name": "POST /c"}, Points: []tmPoint{pt(5, 99)}},
	}
	got := errorTypeChanges(series, deploy, nil)
	if len(got) != 2 {
		t.Fatalf("changes = %+v", got)
	}
	if g := got[0]; g.Type != "TimeoutError" || !g.New || g.After != 13 || g.Where != "GET /b" {
		t.Errorf("new type = %+v", g)
	}
	if g := got[1]; g.Type != "ZodError" || g.New || g.Before != 2 || g.After != 40 {
		t.Errorf("grown type = %+v", g)
	}
	// Seen in the day before the deploy: not new, though its jump from none to 13 still shows.
	got = errorTypeChanges(series, deploy, map[string]bool{"TimeoutError": true})
	if len(got) != 2 || got[0].Type != "ZodError" || got[1].Type != "TimeoutError" || got[1].New {
		t.Errorf("with history = %+v", got)
	}
}

func TestClampCompareWindow(t *testing.T) {
	cases := map[time.Duration]time.Duration{
		0:                   time.Hour,
		time.Minute:         5 * time.Minute,
		90*time.Minute + 30: 90 * time.Minute,
		48 * time.Hour:      24 * time.Hour,
	}
	for in, want := range cases {
		if got := clampCompareWindow(in); got != want {
			t.Errorf("clampCompareWindow(%s) = %s, want %s", in, got, want)
		}
	}
}

// compareFixture is a service whose 1.1.0 canary started 2h53m before now, taking a third of
// the traffic, with a burst of a new error type after it.
type compareFixture struct {
	app                       *App
	src                       changeSources
	now, deployAt             time.Time
	tempoQueries, promQueries *[]string
}

func newCompareFixture(t *testing.T) compareFixture {
	t.Helper()
	now := time.Unix(1_700_000_000, 0)
	deployAt := now.Add(-3 * time.Hour).Add(7 * time.Minute).Truncate(time.Minute)
	traceStart := now.Add(-2 * 24 * time.Hour)

	tempo, tempoQueries := fakeTempo(t, func(q string, start, end time.Time, step time.Duration) []tmSeries {
		switch {
		case strings.Contains(q, "by (resource.service.version)"):
			var old, cur []tmPoint
			// Like Tempo, the bucket at the end of the range is included, and a bucket stamped
			// ts counts [ts, ts+step).
			for ts := start; !ts.After(end); ts = ts.Add(step) {
				switch {
				case ts.Before(traceStart):
				case !ts.Add(step).After(deployAt):
					old = append(old, tmPoint{TimeMs: ts.UnixMilli(), Value: 60})
				default:
					// A canary: the new version takes a third of the traffic.
					cur = append(cur, tmPoint{TimeMs: ts.UnixMilli(), Value: 20})
					old = append(old, tmPoint{TimeMs: ts.UnixMilli(), Value: 40})
				}
			}
			return []tmSeries{
				{Labels: map[string]string{"resource.service.version": "1.0.0"}, Points: old},
				{Labels: map[string]string{"resource.service.version": "1.1.0"}, Points: cur},
			}
		case strings.Contains(q, "status=error"):
			// One burst after the deploy; the history query (the day before) sees nothing.
			burst := deployAt.Add(10 * time.Minute)
			if burst.Before(start) || burst.After(end) {
				return nil
			}
			return []tmSeries{{Labels: map[string]string{"event.exception.type": "TimeoutError", "name": "GET /a"}, Points: []tmPoint{{burst.UnixMilli(), 12}}}}
		}
		t.Errorf("unexpected Tempo query %q", q)
		return nil
	})
	calls := []queries.PromResult{
		promResult(6_000, "apm_window", "before", "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"),
		promResult(5_700, "apm_window", "after", "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"),
		promResult(300, "apm_window", "after", "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_ERROR"),
	}
	// p95 100ms before; after, half the requests take up to a second.
	latency := []queries.PromResult{
		promResult(95, "apm_window", "before", "le", "0.1"),
		promResult(100, "apm_window", "before", "le", "1"),
		promResult(100, "apm_window", "before", "le", "+Inf"),
		promResult(50, "apm_window", "after", "le", "0.1"),
		promResult(100, "apm_window", "after", "le", "1"),
		promResult(100, "apm_window", "after", "le", "+Inf"),
	}
	prom, promQueries := queryCapturingPromServer(t, map[string][]queries.PromResult{
		`sum by (span_name, span_kind, status_code)`: calls,
		`histogram_quantile`:                         latency,
	})
	t.Cleanup(prom.Close)
	return compareFixture{
		app: &App{otelCfg: otelconfig.Default(), respCache: newResponseCache()},
		src: changeSources{
			prom:  queries.NewPrometheusClient(prom.URL, ""),
			tempo: tempo,
			caps:  queries.Capabilities{SpanMetrics: queries.SpanMetricsCapability{Detected: true, CallsMetric: "traces_spanmetrics_calls_total", DurationMetric: "traces_spanmetrics_latency_bucket", DurationUnit: "s"}},
		},
		now: now, deployAt: deployAt, tempoQueries: tempoQueries, promQueries: promQueries,
	}
}

func TestCompareDeploymentEndToEnd(t *testing.T) {
	f := newCompareFixture(t)
	deployAt, promQueries := f.deployAt, f.promQueries
	r := f.app.compareDeployment(t.Context(), f.src, "shop", "checkout", "", "1.1.0", time.Hour, f.now)
	if r.Mode != "ok" {
		t.Fatalf("mode %s: %s", r.Mode, r.Note)
	}
	if r.DeployedAt != deployAt.UnixMilli() || r.Previous != "1.0.0" || r.WindowSec != 3600 {
		t.Errorf("deploy = %d (want %d), previous %q, window %d", r.DeployedAt, deployAt.UnixMilli(), r.Previous, r.WindowSec)
	}
	if r.VersionShare < 0.33 || r.VersionShare > 0.34 {
		t.Errorf("share = %v, want a third", r.VersionShare)
	}
	if r.Before.Requests != 6_000 || r.After.ErrorRate != 5 || r.Before.Rate != 6_000.0/3600 {
		t.Errorf("before %+v after %+v", r.Before, r.After)
	}
	if r.Before.P95Ms != 100 || r.After.P95Ms != 910 {
		t.Errorf("p95 should rise: %v -> %v", r.Before.P95Ms, r.After.P95Ms)
	}
	var windowQueries int
	for _, q := range *promQueries {
		if strings.Contains(q, `"apm_q"`) {
			// Looking for the version's first hour in span metrics (none here: TraceQL then).
			continue
		}
		windowQueries++
		if !strings.Contains(q, fmt.Sprintf("[3600s] @ %d", deployAt.Unix())) || !strings.Contains(q, fmt.Sprintf("[3600s] @ %d", deployAt.Add(time.Hour).Unix())) {
			t.Errorf("query lacks the two windows: %s", q)
		}
	}
	if !r.ErrorTypesChecked || len(r.ErrorTypes) != 1 || !r.ErrorTypes[0].New || r.ErrorTypes[0].Type != "TimeoutError" {
		t.Errorf("error types = %+v (checked %v)", r.ErrorTypes, r.ErrorTypesChecked)
	}
	if len(r.Regressions) != 1 || r.Regressions[0].Name != "GET /a" {
		t.Errorf("regressions = %+v", r.Regressions)
	}
	// Versions coarse and fine, error types in the windows and the day before.
	if len(*f.tempoQueries) != 4 || windowQueries != 2 || len(*promQueries) != 4 {
		t.Errorf("queries: Tempo %d, metrics store %d (%d for the windows)", len(*f.tempoQueries), len(*promQueries), windowQueries)
	}
}

func TestCompareDeploymentUnavailable(t *testing.T) {
	f := newCompareFixture(t)
	app, src, now := f.app, f.src, f.now
	// The version that was running when the traces begin cannot be compared.
	old := app.compareDeployment(t.Context(), src, "shop", "checkout", "", "1.0.0", time.Hour, now)
	if old.Mode != "unavailable" || !strings.Contains(old.Note, "already running") {
		t.Errorf("old = %+v", old)
	}
	// An unknown version says so.
	if r := app.compareDeployment(t.Context(), src, "shop", "checkout", "", "9.9.9", time.Hour, now); r.Mode != "unavailable" || !strings.Contains(r.Note, "No requests") {
		t.Errorf("unknown = %+v", r)
	}
	// A deploy minutes ago: too soon.
	soon := app.compareDeployment(t.Context(), src, "shop", "checkout", "", "1.1.0", time.Hour, f.deployAt.Add(3*time.Minute))
	if soon.Mode != "unavailable" || !strings.Contains(soon.Note, "Compare again") {
		t.Errorf("soon = %+v", soon)
	}
	// Without traces there is no deploy time.
	if r := app.compareDeployment(t.Context(), changeSources{}, "shop", "checkout", "", "1.1.0", time.Hour, now); r.Mode != "unavailable" || r.Regressions == nil {
		t.Errorf("no traces = %+v", r)
	}
}

func TestChangeToolsRegisteredAndFormatted(t *testing.T) {
	tools := investigationTools()
	for _, name := range []string{"what_changed", "deployment_compare"} {
		if tool, ok := tools[name]; !ok || tool.run == nil || tool.description == "" {
			t.Errorf("tool %s missing or incomplete", name)
		}
	}
	start, end := time.Unix(1_700_000_000, 0), time.Unix(1_700_003_600, 0)
	changes := ServiceChangesResponse{
		Flags: []ChangeFlag{{
			Severity: "critical", Title: "p95 of GET /a is 4.0× last week", Detail: "400ms now, 100ms the same hours last week",
			Endpoint: "GET /a", EndpointKind: "server",
		}},
		LastWeekChecked: true,
		Deploy:          &DeployEvent{Version: "1.1.0", Previous: "1.0.0", At: start.UnixMilli(), Source: "version"},
		Windows:         []ChangeWindowSummary{{Key: "current", From: start.UnixMilli(), To: end.UnixMilli(), Requests: 1234, ErrorRate: 0.5, P95Ms: 400}},
		Incomplete:      []string{"new error types"},
	}
	text := formatServiceChanges("checkout", changes, start, end)
	for _, want := range []string{"INCOMPLETE", "version 1.1.0", "replacing 1.0.0", "[critical] p95 of GET /a", `endpoint_detail endpoint: "GET /a"`, "this window", "1234 requests"} {
		if !strings.Contains(text, want) {
			t.Errorf("what_changed text lacks %q:\n%s", want, text)
		}
	}
	quiet := formatServiceChanges("checkout", ServiceChangesResponse{LastWeekChecked: true}, start, end)
	if !strings.Contains(quiet, "No unusual changes") {
		t.Errorf("quiet text: %s", quiet)
	}

	cmp := DeploymentComparison{
		Mode: "ok", Version: "1.1.0", Previous: "1.0.0", DeployedAt: start.UnixMilli(), WindowSec: 3600, VersionShare: 1,
		Before:            DeploySide{Requests: 100, ErrorRate: 0.1, P95Ms: 100},
		After:             DeploySide{Requests: 120, ErrorRate: 4, P95Ms: 300},
		Regressions:       []EndpointChange{{Name: "GET /a", Kind: "server", BeforeP95Ms: 100, AfterP95Ms: 300}},
		ErrorTypes:        []ErrorTypeChange{{Type: "TimeoutError", After: 12, New: true, Where: "GET /a"}},
		ErrorTypesChecked: true,
	}
	text = formatDeploymentComparison("checkout", cmp)
	for _, want := range []string{"version 1.1.0", "replacing 1.0.0", "the 1h before against the 1h after", "Error rate: 0.10% -> 4.00%", "got worse", "NEW TimeoutError", `mostly in "GET /a"`} {
		if !strings.Contains(text, want) {
			t.Errorf("deployment_compare text lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(formatDeploymentComparison("checkout", emptyDeploymentComparison("2.0.0", "too soon")), "cannot compare. too soon") {
		t.Error("unavailable comparison must say why")
	}
}
