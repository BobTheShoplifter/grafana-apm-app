package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Short windows from span metrics: with a metrics store that takes the `anchored` modifier,
// windows under longRangeThreshold read span metrics too, in minute steps.

func anchoredCaps() queries.Capabilities {
	c := longRangeCaps()
	c.SpanMetrics.Anchored = true
	return c
}

func anchoredApp(t *testing.T, promURL string) (*App, detailSources) {
	t.Helper()
	a, src := longRangeApp(t, promURL)
	a.capCache = &cachedCapabilities{caps: anchoredCaps(), fetchedAt: time.Now()}
	return a, src
}

func TestShortWindowServiceOverviewFromAnchoredSpanMetrics(t *testing.T) {
	to := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	from := to.Add(-time.Hour)
	srv, recorded := fakeSpanMetricsStore(t, serviceModel(from.Add(-time.Hour).Unix()), nil, 0)
	a, src := anchoredApp(t, srv.URL)

	// No Tempo: the service overview of a short window needs none.
	resp := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)

	if resp.Source != "spanmetrics" || resp.MetricsStepMs != time.Minute.Milliseconds() || len(resp.Incomplete) != 0 {
		t.Fatalf("source %q step %d incomplete %v (note %q)", resp.Source, resp.MetricsStepMs, resp.Incomplete, resp.Note)
	}
	calls := recorded()
	if len(calls) == 0 {
		t.Fatal("no span-metric requests")
	}
	for _, c := range calls {
		if !strings.Contains(c.query, "] anchored") {
			t.Errorf("not anchored: %s", c.query)
		}
		if strings.HasSuffix(c.path, "/query_range") && c.step != 60 {
			t.Errorf("range step %ds, want 60s: %s", c.step, c.query)
		}
	}
	// Every request of the minutes the plan covers (2.9 + 0.1 per second for GET /a and the
	// consumer's 1 per second would be 3; the model's endpoints add up to 3 per second), and
	// rates over those minutes, not the parts left out.
	covered := 0.0
	for _, s := range resp.Timeline.Seconds {
		covered += s
	}
	if covered < 58*60 || covered > 60*60 {
		t.Errorf("timeline covers %vs of the hour", covered)
	}
	approx(t, "requests", resp.Summary.Requests, 3*covered)
	approx(t, "rate", resp.Summary.Rate, 3)
	if n := len(resp.Timeline.Times); n < 58 || n > 60 {
		t.Errorf("%d timeline buckets, want one per minute", n)
	}
	if len(resp.Endpoints) != 2 || len(resp.Versions) == 0 {
		t.Errorf("endpoints %+v versions %+v", resp.Endpoints, resp.Versions)
	}
}

func TestShortWindowStaysOnTraceQLWithoutAnchored(t *testing.T) {
	to := time.Now().Add(-2 * time.Minute)
	if spanMetricsWindow(longRangeCaps(), to.Add(-time.Hour), to) {
		t.Error("a 1h window without anchored must stay on TraceQL")
	}
	if !spanMetricsWindow(anchoredCaps(), to.Add(-time.Hour), to) {
		t.Error("a 1h window with anchored reads span metrics")
	}
}

func TestShortWindowDeploysFromAnchoredSpanMetrics(t *testing.T) {
	to := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	from := to.Add(-time.Hour)
	deployAt := to.Add(-3 * time.Hour).Unix()
	model := map[string][]fakeSeries{
		fakeCalls + "|service_version, status_code": {
			{fakeLabels("service_version", "1.0", "status_code", "STATUS_CODE_UNSET"), steady(2, 0, deployAt)},
			{fakeLabels("service_version", "2.0", "status_code", "STATUS_CODE_UNSET"), steady(2, deployAt, 0)},
		},
	}
	srv, recorded := fakeSpanMetricsStore(t, model, nil, 0)
	a, src := anchoredApp(t, srv.URL)
	// Tempo answers nothing: deploys must not need it.
	var mu sync.Mutex
	var tempoCalls []string
	tempo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tempoCalls = append(tempoCalls, r.URL.Query().Get("q"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"series":[]}`))
	}))
	t.Cleanup(tempo.Close)

	changes := changeSources{prom: srcProm(src), caps: anchoredCaps(), tempo: &tempoAPI{base: tempo.URL, client: tempo.Client()}}
	resp := a.serviceChanges(context.Background(), changes, "", "api", "", from, to)

	if resp.Deploy == nil || resp.Deploy.Version != "2.0" || resp.Deploy.Previous != "1.0" {
		t.Fatalf("deploy = %+v (incomplete %v)", resp.Deploy, resp.Incomplete)
	}
	// The labels batch over the day and an hour before the window: 30-minute steps.
	at := resp.Deploy.At / 1000
	if at > deployAt || at < deployAt-1800 {
		t.Errorf("deploy at %d, want the 30-minute step holding %d", at, deployAt)
	}
	var labels bool
	for _, c := range recorded() {
		if strings.Contains(c.query, "service_version, status_code") && strings.HasSuffix(c.path, "/query_range") {
			labels = true
			if c.step != 1800 || !strings.Contains(c.query, "anchored") {
				t.Errorf("labels batch step %ds: %s", c.step, c.query)
			}
		}
	}
	if !labels {
		t.Error("versions were not read from span metrics")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, q := range tempoCalls {
		if strings.Contains(q, "by (resource.service.version)") && !strings.Contains(q, "resource.service.version=") {
			t.Errorf("TraceQL by version over the scan: %s", q)
		}
	}
	// A short window's comparisons stay instant queries over the window and last week.
	if resp.ErrorTypesWindow != "" {
		t.Errorf("error types window %q: a short window keeps its own", resp.ErrorTypesWindow)
	}
}

// With exact counts, a short window's change flags and traffic shape compare the weeks from the
// overview's span-metric plan (shared with the overview, last week step-aligned and cacheable),
// not from instant queries that read every bucket of every endpoint for each window again.
func TestShortWindowWeeksFromThePlan(t *testing.T) {
	to := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	from := to.Add(-time.Hour)
	srv, recorded := fakeSpanMetricsStore(t, serviceModel(0), nil, 0)
	a, src := anchoredApp(t, srv.URL)
	tempo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"series":[]}`))
	}))
	t.Cleanup(tempo.Close)
	api := &tempoAPI{base: tempo.URL, client: tempo.Client()}

	changes := changeSources{prom: srcProm(src), caps: anchoredCaps(), tempo: api}
	resp := a.serviceChanges(context.Background(), changes, "", "api", "", from, to)
	if !resp.LastWeekChecked {
		t.Errorf("last week not compared (incomplete %v)", resp.Incomplete)
	}
	shape := a.queryTrafficShape(context.Background(), api, srcProm(src), anchoredCaps(), trafficScope{service: "api"}, from, to, log.DefaultLogger)
	if shape.Week == nil || shape.Week.Failed || shape.Week.Source != "span metrics" {
		t.Errorf("traffic shape week = %+v", shape.Week)
	}

	weekOffsetSecs := int64(weekOffset / time.Second)
	var thisWeek, lastWeek bool
	for _, c := range recorded() {
		if strings.Contains(c.query, `"apm_window"`) || strings.Contains(c.query, "offset 7d") {
			t.Errorf("instant window query: %s", c.query)
		}
		if c.path != "/api/v1/query_range" || !strings.Contains(c.query, `"smLatency"`) {
			continue
		}
		if !strings.Contains(c.query, "anchored") || c.step != 60 {
			t.Errorf("requests batch not anchored per minute: step %d: %s", c.step, c.query)
		}
		// A range query's first point counts the first whole step after the window's start.
		switch {
		case c.start >= from.Unix() && c.start <= from.Unix()+120:
			thisWeek = true
		case c.start >= from.Unix()-weekOffsetSecs && c.start <= from.Unix()-weekOffsetSecs+120:
			lastWeek = true
		}
	}
	if !thisWeek || !lastWeek {
		t.Errorf("requests batch read this week %v, last week %v", thisWeek, lastWeek)
	}
}
