package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// win builds a window: requests, errors, p95 (ms) and endpoints.
func win(requests, errors, p95 float64, eps ...*spanEndpointStats) *spanWindowStats {
	w := newSpanWindowStats()
	w.Requests, w.Errors = requests, errors
	if p95 > 0 {
		w.P50Ms, w.P95Ms, w.P99Ms, w.HasLatency = p95/2, p95, p95*1.5, true
	}
	for _, e := range eps {
		w.Endpoints[e.Name+"\x00"+e.Kind] = e
	}
	return w
}

func ep(name string, requests, errors, p95 float64) *spanEndpointStats {
	return &spanEndpointStats{Name: name, Kind: "server", Requests: requests, Errors: errors, P95Ms: p95, HasP95: p95 > 0}
}

func flagTitles(fs []ChangeFlag) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.Title)
	}
	return out
}

func TestDetectChangesQuietService(t *testing.T) {
	out := detectChanges(changeInputs{cur: win(40, 30, 900), lastWeek: win(1000, 0, 10)})
	if !out.quiet || len(out.flags) != 0 {
		t.Errorf("a quiet service gets no flags: %+v", out)
	}
	if out := detectChanges(changeInputs{}); !out.quiet || out.flags == nil {
		t.Error("no data is quiet, with an empty (not nil) list")
	}
}

func TestDetectChangesNothingUnusual(t *testing.T) {
	out := detectChanges(changeInputs{
		cur:      win(10_000, 30, 120, ep("GET /a", 9_000, 20, 110)),
		lastWeek: win(9_000, 20, 100, ep("GET /a", 8_000, 15, 100)),
	})
	if out.quiet || !out.lastWeekChecked || out.deployChecked || len(out.flags) != 0 {
		t.Errorf("got %+v", out)
	}
}

func TestDetectChangesLastWeek(t *testing.T) {
	out := detectChanges(changeInputs{
		cur:      win(4_000, 10, 820, ep("GET /slow", 400, 0, 2_000), ep("GET /fine", 3_600, 10, 50)),
		lastWeek: win(10_000, 10, 265, ep("GET /slow", 1_000, 0, 300), ep("GET /fine", 9_000, 10, 50)),
	})
	titles := flagTitles(out.flags)
	// Critical first, the service before its endpoints.
	want := []string{"p95 is 3.1× last week", "p95 of GET /slow is 6.7× last week", "Requests down 60% vs last week"}
	if strings.Join(titles, "|") != strings.Join(want, "|") {
		t.Fatalf("titles = %q, want %q", titles, want)
	}
	lat := out.flags[0]
	if lat.Severity != "critical" || lat.Baseline != "last_week" || lat.Current != 820 || lat.Previous != 265 || lat.Detail != "820ms now, 265ms the same hours last week" {
		t.Errorf("latency flag = %+v", lat)
	}
	if e := out.flags[1]; e.Scope != "endpoint" || e.Endpoint != "GET /slow" || e.EndpointKind != "server" {
		t.Errorf("endpoint flag = %+v", e)
	}
}

func TestDetectChangesNeedsAbsoluteDeltas(t *testing.T) {
	out := detectChanges(changeInputs{
		// p95 3× but only 10ms more; error rate 3× but under a point; requests -30%.
		cur:      win(7_000, 21, 15),
		lastWeek: win(10_000, 10, 5),
	})
	if len(out.flags) != 0 {
		t.Errorf("small deltas must not flag: %q", flagTitles(out.flags))
	}
	out = detectChanges(changeInputs{
		// 5% errors, but only 6 of them.
		cur:      win(120, 6, 10),
		lastWeek: win(120, 0, 10),
	})
	if len(out.flags) != 0 {
		t.Errorf("a handful of errors must not flag: %q", flagTitles(out.flags))
	}
}

func TestDetectChangesDeployComesFirst(t *testing.T) {
	deploy := &DeployEvent{Version: "1.42.0", Previous: "1.41.0", At: 1_700_000_000_000, Source: "version"}
	out := detectChanges(changeInputs{
		cur:          win(5_000, 250, 100),
		lastWeek:     win(5_000, 10, 100),
		deploy:       deploy,
		beforeDeploy: win(2_000, 6, 100),
		sinceDeploy:  win(3_000, 240, 100),
	})
	if !out.deployChecked || !out.lastWeekChecked {
		t.Errorf("checked = %+v", out)
	}
	if len(out.flags) != 1 {
		t.Fatalf("the same change vs last week is not repeated: %q", flagTitles(out.flags))
	}
	f := out.flags[0]
	if f.Title != "Errors up since 1.42.0" || f.Baseline != "deploy" || f.Version != "1.42.0" || f.DeployedAt != deploy.At || f.Severity != "critical" {
		t.Errorf("flag = %+v", f)
	}
	if f.Detail != "8.0% of requests failed, 0.3% in the hour before 1.42.0" {
		t.Errorf("detail = %q", f.Detail)
	}

	// A rollout without a version reads as such.
	rollout := &DeployEvent{At: deploy.At, Source: "replicaset"}
	out = detectChanges(changeInputs{cur: win(5_000, 250, 100), deploy: rollout, beforeDeploy: win(2_000, 6, 100), sinceDeploy: win(3_000, 240, 100)})
	if len(out.flags) != 1 || out.flags[0].Title != "Errors up since the last rollout" {
		t.Errorf("rollout flag = %q", flagTitles(out.flags))
	}
}

func TestEndpointFlagsIgnoreSmallStaticAndDominant(t *testing.T) {
	out := detectChanges(changeInputs{
		cur: win(10_000, 0, 100,
			ep("GET /tiny", 40, 30, 5_000),          // under the minimum requests
			ep("GET /static/app.js", 500, 0, 4_000), // a static asset
			ep("GET /rare", 60, 0, 4_000),           // under 1% of the traffic
		),
		lastWeek: win(10_000, 0, 100,
			ep("GET /tiny", 40, 0, 50),
			ep("GET /static/app.js", 500, 0, 50),
			ep("GET /rare", 60, 0, 50),
		),
	})
	if len(out.flags) != 0 {
		t.Errorf("got %q", flagTitles(out.flags))
	}
	// One endpoint carrying all the traffic is the service: its flag would repeat the service's.
	out = detectChanges(changeInputs{
		cur:      win(10_000, 1_000, 100, ep("POST /pay", 9_500, 1_000, 100)),
		lastWeek: win(10_000, 10, 100, ep("POST /pay", 9_500, 10, 100)),
	})
	if titles := flagTitles(out.flags); len(titles) != 1 || titles[0] != "Errors up vs last week" {
		t.Errorf("got %q", titles)
	}
}

func TestNewErrorTypes(t *testing.T) {
	from := time.Unix(1_700_000_000, 0)
	at := func(m int) int64 { return from.Add(time.Duration(m) * time.Minute).UnixMilli() }
	series := []tmSeries{
		{Labels: map[string]string{"event.exception.type": "TimeoutError"}, Points: []tmPoint{{at(5), 8}, {at(10), 30}}},
		{Labels: map[string]string{"event.exception.type": "OldError"}, Points: []tmPoint{{at(-300), 1}, {at(5), 50}}},
		{Labels: map[string]string{"event.exception.type": "RareError"}, Points: []tmPoint{{at(5), 3}}},
		{Labels: map[string]string{"event.exception.type": ""}, Points: []tmPoint{{at(5), 500}}},
	}
	got := newErrorTypes(series, from)
	if len(got) != 1 || got[0].Type != "TimeoutError" || got[0].Count != 38 || got[0].FirstMs != at(5) {
		t.Fatalf("newErrorTypes = %+v", got)
	}
	deploy := &DeployEvent{Version: "2.0.0", At: at(3)}
	out := detectChanges(changeInputs{
		cur: win(1_000, 38, 100), lastWeek: win(1_000, 38, 100),
		deploy: deploy, newErrors: got, errorTypesChecked: true, errorHistory: 20 * time.Hour,
	})
	if len(out.flags) != 1 {
		t.Fatalf("flags = %q", flagTitles(out.flags))
	}
	f := out.flags[0]
	if f.Title != "New error type: TimeoutError" || f.Detail != "38 times in this window, none in the 20 hours before it, first seen after 2.0.0" || f.Version != "2.0.0" {
		t.Errorf("flag = %+v", f)
	}
}

// tempoJSON renders series as Tempo's metrics response.
func tempoJSON(series []tmSeries) string {
	type kv struct {
		Key   string            `json:"key"`
		Value map[string]string `json:"value"`
	}
	type sample struct {
		TimestampMs string  `json:"timestampMs"`
		Value       float64 `json:"value"`
	}
	type ser struct {
		Labels  []kv     `json:"labels"`
		Samples []sample `json:"samples"`
	}
	out := struct {
		Series []ser `json:"series"`
	}{Series: []ser{}}
	for _, s := range series {
		var x ser
		for k, v := range s.Labels {
			x.Labels = append(x.Labels, kv{Key: k, Value: map[string]string{"stringValue": v}})
		}
		for _, p := range s.Points {
			x.Samples = append(x.Samples, sample{TimestampMs: strconv.FormatInt(p.TimeMs, 10), Value: p.Value})
		}
		out.Series = append(out.Series, x)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// fakeTempo answers metrics queries with answer(query, start, end, step); it records them.
func fakeTempo(t *testing.T, answer func(q string, start, end time.Time, step time.Duration) []tmSeries) (*tempoAPI, *[]string) {
	t.Helper()
	var mu sync.Mutex
	seen := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		*seen = append(*seen, q.Get("q"))
		mu.Unlock()
		start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
		end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
		step, _ := time.ParseDuration(q.Get("step"))
		_, _ = fmt.Fprint(w, tempoJSON(answer(q.Get("q"), time.Unix(start, 0), time.Unix(end, 0), step)))
	}))
	t.Cleanup(srv.Close)
	return &tempoAPI{base: srv.URL, client: srv.Client()}, seen
}

// promLatencyLeg renders a two-bucket histogram leg for the latency query.
func promLatencyLeg(window string, under, total float64, le string) []queries.PromResult {
	return []queries.PromResult{
		promResult(under, "apm_window", window, "le", le),
		promResult(total, "apm_window", window, "le", "+Inf"),
	}
}

func TestServiceChangesEndToEnd(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	from := to.Add(-time.Hour)
	deployAt := to.Add(-30 * time.Minute)
	traceStart := to.Add(-20 * time.Hour)
	var startMu sync.Mutex
	var errorTypesStart time.Time

	tempo, tempoQueries := fakeTempo(t, func(q string, start, end time.Time, step time.Duration) []tmSeries {
		switch {
		case strings.Contains(q, "by (resource.service.version)"):
			var old, cur []tmPoint
			for ts := start; ts.Before(end); ts = ts.Add(step) {
				switch {
				case ts.Before(traceStart):
				case ts.Before(deployAt.Add(-step)):
					old = append(old, tmPoint{TimeMs: ts.UnixMilli(), Value: 50})
				default:
					cur = append(cur, tmPoint{TimeMs: ts.UnixMilli(), Value: 50})
				}
			}
			return []tmSeries{
				{Labels: map[string]string{"resource.service.version": "1.0.0"}, Points: old},
				{Labels: map[string]string{"resource.service.version": "1.1.0"}, Points: cur},
			}
		case strings.Contains(q, `resource.service.version="1.1.0"`):
			// The refinement: the first minute the version served.
			return []tmSeries{{Points: []tmPoint{{deployAt.UnixMilli(), 3}, {deployAt.Add(time.Minute).UnixMilli(), 40}}}}
		case strings.Contains(q, "status=error"):
			startMu.Lock()
			if errorTypesStart.IsZero() || start.Before(errorTypesStart) {
				errorTypesStart = start
			}
			startMu.Unlock()
			return []tmSeries{{Labels: map[string]string{"event.exception.type": "TimeoutError"}, Points: []tmPoint{{deployAt.Add(5 * time.Minute).UnixMilli(), 25}}}}
		}
		t.Errorf("unexpected Tempo query %q", q)
		return nil
	})

	callsLeg := func(window string, ok, failed float64) []queries.PromResult {
		return []queries.PromResult{
			promResult(ok, "apm_window", window, "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"),
			promResult(failed, "apm_window", window, "span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_ERROR"),
		}
	}
	var calls, latency []queries.PromResult
	calls = append(calls, callsLeg("current", 5_800, 200)...)
	calls = append(calls, callsLeg("last_week", 6_000, 5)...)
	calls = append(calls, callsLeg("before_deploy", 3_000, 3)...)
	calls = append(calls, callsLeg("since_deploy", 2_800, 200)...)
	for _, w := range []string{"current", "last_week", "before_deploy", "since_deploy"} {
		latency = append(latency, promLatencyLeg(w, 90, 100, "0.1")...)
	}
	prom, promQueries := queryCapturingPromServer(t, map[string][]queries.PromResult{
		`sum by (span_name, span_kind, status_code)`: calls,
		`histogram_quantile`:                         latency,
	})
	defer prom.Close()

	app := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache()}
	src := changeSources{
		prom:  queries.NewPrometheusClient(prom.URL, ""),
		tempo: tempo,
		caps:  queries.Capabilities{SpanMetrics: queries.SpanMetricsCapability{Detected: true, CallsMetric: "traces_spanmetrics_calls_total", DurationMetric: "traces_spanmetrics_latency_bucket", DurationUnit: "s"}},
	}
	resp := app.serviceChanges(t.Context(), src, "shop", "checkout", "", from, to)

	// Requests and latency for this week and last week (read while the deploys are scanned),
	// the same for the deploy windows, and how much of each week span metrics cover.
	if len(*promQueries) != 5 {
		t.Errorf("metrics store queries = %d, want 5 (requests and latency twice, week coverage)", len(*promQueries))
	}
	// Versions, the error types cut into the settled hours and the rest, the deploy minute.
	if len(*tempoQueries) != 4 {
		t.Errorf("Tempo queries = %d, want 4 (versions, error types in two parts, deploy minute): %q", len(*tempoQueries), *tempoQueries)
	}
	if resp.Deploy == nil || resp.Deploy.Version != "1.1.0" || resp.Deploy.Previous != "1.0.0" || resp.Deploy.At != deployAt.UnixMilli() {
		t.Fatalf("deploy = %+v", resp.Deploy)
	}
	deployQueries := 0
	for _, q := range *promQueries {
		if strings.Contains(q, fmt.Sprintf("[3600s] @ %d", deployAt.Unix())) && strings.Contains(q, fmt.Sprintf("[1800s] @ %d", to.Unix())) {
			deployQueries++
			if strings.Contains(q, `"current"`) || strings.Contains(q, `"last_week"`) {
				t.Errorf("a deploy-window query also reads the weeks: %s", q)
			}
		}
	}
	if deployQueries != 2 {
		t.Errorf("%d queries read the deploy windows, want 2 (requests, latency): %q", deployQueries, *promQueries)
	}
	if !resp.LastWeekChecked || !resp.DeployChecked || !resp.ErrorTypesChecked || len(resp.Incomplete) != 0 {
		t.Errorf("checked = %+v", resp)
	}
	titles := flagTitles(resp.Flags)
	if strings.Join(titles, "|") != "Errors up since 1.1.0|New error type: TimeoutError" {
		t.Errorf("flags = %q", titles)
	}
	// New error types: the window against the six hours before it, not the day the deploys
	// are looked for in. The settled hours are read in whole hours (and kept), so the scan
	// starts at the hour the six hours begin in; buckets before them are dropped.
	startMu.Lock()
	defer startMu.Unlock()
	if want := from.Add(-changeNewErrorHistory).Truncate(time.Hour); !errorTypesStart.Equal(want) {
		t.Errorf("error types scanned from %v, want %v", errorTypesStart, want)
	}
	for _, f := range resp.Flags {
		if f.Kind == "new_error" && !strings.Contains(f.Detail, "none in the 6 hours before it") {
			t.Errorf("new error detail = %q", f.Detail)
		}
	}
	if len(resp.Windows) != 4 || resp.Windows[0].Key != "current" || resp.Windows[0].Requests != 6_000 {
		t.Errorf("windows = %+v", resp.Windows)
	}
	if resp.uncacheable() {
		t.Error("a complete answer is cacheable")
	}
}

func TestServiceChangesWithoutTracesOrMetrics(t *testing.T) {
	prom := mockPromServer(t, nil)
	defer prom.Close()
	app := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache()}
	to := time.Unix(1_700_000_000, 0)
	// No traces datasource, and span metrics not detected: nothing to compare, and it says so.
	resp := app.serviceChanges(t.Context(), changeSources{prom: queries.NewPrometheusClient(prom.URL, "")}, "shop", "checkout", "", to.Add(-time.Hour), to)
	if !resp.Quiet || len(resp.Flags) != 0 || !resp.uncacheable() {
		t.Errorf("resp = %+v", resp)
	}
}
