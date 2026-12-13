package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func TestReportWindowFor(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 41, 7, 0, time.UTC)
	midnight := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		period, week string
		from, to     time.Time
		wantErr      bool
	}{
		// The last 7 full days by default.
		{"", "", midnight.Add(-7 * reportDay), midnight, false},
		{"week", "2026-12-06", time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), false},
		// A week that has not ended yet is the latest full one.
		{"week", "2026-12-12", midnight.Add(-7 * reportDay), midnight, false},
		{"24h", "2026-12-06", time.Date(2026, 12, 9, 9, 40, 0, 0, time.UTC), time.Date(2026, 12, 10, 9, 40, 0, 0, time.UTC), false},
		{"week", "12/06/2026", time.Time{}, time.Time{}, true},
		{"month", "", time.Time{}, time.Time{}, true},
		{"week", "2024-01-01", time.Time{}, time.Time{}, true},
	} {
		w, err := reportWindowFor(c.period, c.week, now)
		if (err != nil) != c.wantErr {
			t.Errorf("%q %q: error %v", c.period, c.week, err)
			continue
		}
		if !c.wantErr && (!w.from.Equal(c.from) || !w.to.Equal(c.to)) {
			t.Errorf("%q %q: %s..%s, want %s..%s", c.period, c.week, w.from, w.to, c.from, c.to)
		}
	}
}

func TestReportSLOTarget(t *testing.T) {
	for raw, want := range map[string]float64{"0.99": 0.99, "0.9999": 0.9999, "": 0.999, "0.5": 0.999, "x": 0.999} {
		if got := reportSLOTarget(raw); got != want {
			t.Errorf("reportSLOTarget(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestReportDayPieces(t *testing.T) {
	from := time.Date(2026, 12, 2, 9, 40, 0, 0, time.UTC)
	to := time.Date(2026, 12, 4, 9, 40, 0, 0, time.UTC)
	got := reportDayPieces(from, to)
	want := []time.Time{from, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), to}
	if len(got) != 3 {
		t.Fatalf("%d pieces, want 3: %v", len(got), got)
	}
	for i, p := range got {
		if !p[0].Equal(want[i]) || !p[1].Equal(want[i+1]) {
			t.Errorf("piece %d = %v, want %v..%v", i, p, want[i], want[i+1])
		}
	}
}

func TestReportQueriesFollowLabelOverrides(t *testing.T) {
	cfg := otelconfig.Default()
	cfg.Labels.ServiceName, cfg.Labels.ServiceNamespace, cfg.Labels.DeploymentEnv = "service", "service_namespace", "deployment_environment"
	a := &App{otelCfg: cfg}
	qs := a.reportQueries(anchoredCaps(), "shop", "", "prod,dev", true)
	if len(qs) != 3 {
		t.Fatalf("%d queries, want 3", len(qs))
	}
	for _, q := range qs {
		if q.by[0] != "service" || !strings.Contains(q.filter, `service_namespace="shop"`) || !strings.Contains(q.filter, `deployment_environment=~"prod|dev"`) {
			t.Errorf("query %s: by %v filter %s", q.key, q.by, q.filter)
		}
	}
	if qs := a.reportQueries(anchoredCaps(), "shop", "orders", "", false); len(qs) != 2 || !strings.Contains(qs[0].filter, `service="orders"`) {
		t.Errorf("service scope without latency: %+v", qs)
	}
}

const (
	reportCallsKey    = fakeCalls + "|service_name, span_name, span_kind, status_code"
	reportVersionsKey = fakeCalls + "|service_name, service_version"
	reportLatencyKey  = fakeLatency + "|service_name, span_name, span_kind, le"
)

var (
	reportLes  = []string{"0.05", "0.1", "0.25", "0.5", "1", "+Inf"}
	reportFast = []float64{0.5, 0.9, 0.97, 0.99, 1, 1}
	reportSlow = []float64{0.1, 0.3, 0.5, 0.7, 0.9, 1}
)

// reportModel is a namespace over two weeks (prevFrom..to, unix seconds; this week from from):
// orders got slower and fails more and deployed v2; checkout is steady; payments got faster;
// legacy stopped answering; search is new this week; cron barely runs.
func reportModel(prevFrom, from int64) map[string][]fakeSeries {
	ep := func(svc, name string, kv ...string) map[string]string {
		return fakeLabels(append([]string{"service_name", svc, "span_name", name, "span_kind", "SPAN_KIND_SERVER"}, kv...)...)
	}
	ok := func(svc, name string) map[string]string { return ep(svc, name, "status_code", "STATUS_CODE_UNSET") }
	failed := func(svc, name string) map[string]string { return ep(svc, name, "status_code", "STATUS_CODE_ERROR") }
	m := map[string][]fakeSeries{
		reportCallsKey: {
			{ok("orders", "POST /orders"), steady(1, prevFrom, 0)},
			{failed("orders", "POST /orders"), steady(0.001, prevFrom, from)},
			{failed("orders", "POST /orders"), steady(0.1, from, 0)},
			{ok("checkout", "GET /cart"), steady(2, prevFrom, 0)},
			{ok("payments", "POST /pay"), steady(1, prevFrom, 0)},
			{ok("legacy", "GET /old"), steady(1, prevFrom, from)},
			{ok("search", "GET /search"), steady(1, from, 0)},
			{ok("cron", "run"), steady(0.0001, prevFrom, 0)},
		},
		reportVersionsKey: {
			{fakeLabels("service_name", "orders", "service_version", "v1"), steady(1, prevFrom, from+2*86400)},
			{fakeLabels("service_name", "orders", "service_version", "v2"), steady(1, from+2*86400, 0)},
			{fakeLabels("service_name", "checkout"), steady(2, prevFrom, 0)},
		},
	}
	lat := func(svc, name string, rate float64, since, until int64, share []float64) {
		m[reportLatencyKey] = append(m[reportLatencyKey], latencyModel(ep(svc, name), rate, since, until, reportLes, share)...)
	}
	lat("orders", "POST /orders", 1, prevFrom, from, reportFast)
	lat("orders", "POST /orders", 1.1, from, 0, reportSlow)
	lat("checkout", "GET /cart", 2, prevFrom, 0, reportFast)
	lat("payments", "POST /pay", 1, prevFrom, from, reportSlow)
	lat("payments", "POST /pay", 1, from, 0, reportFast)
	lat("legacy", "GET /old", 1, prevFrom, from, reportFast)
	lat("search", "GET /search", 1, from, 0, reportFast)
	return m
}

func TestWeeklyReportFromSpanMetrics(t *testing.T) { //nolint:gocyclo // one scenario, many independent assertions
	to := time.Now().UTC().Truncate(reportDay)
	from := to.Add(-reportWeek)
	prevFrom := from.Add(-reportWeek)
	srv, recorded := fakeSpanMetricsStore(t, reportModel(prevFrom.Unix(), from.Unix()), nil, 0)
	a, src := anchoredApp(t, srv.URL)
	win := reportWindow{period: "week", from: from, to: to}
	r := reportRequest{namespace: "shop", win: win, latency: true, target: 0.999}

	rep := finishWeeklyReport(a.weeklySpanReport(context.Background(), src.prom, anchoredCaps(), r, log.DefaultLogger), nil, r.target, time.Now())

	if len(rep.Incomplete) > 0 || !rep.Compared || !rep.LatencyIncluded {
		t.Fatalf("report incomplete %v compared %v latency %v notes %v", rep.Incomplete, rep.Compared, rep.LatencyIncluded, rep.Notes)
	}
	// Two requests (one per batch), each one range query over the 14 days in day steps on UTC
	// midnights: no partial steps, every step a day the query frontend caches.
	calls := recorded()
	if len(calls) != 2 {
		t.Fatalf("%d requests, want 2: %+v", len(calls), calls)
	}
	for _, c := range calls {
		if !strings.HasSuffix(c.path, "/query_range") || c.step != 86400 || c.start != prevFrom.Add(reportDay).Unix() || c.end != to.Unix() {
			t.Errorf("request %s %d..%d step %d", c.path, c.start, c.end, c.step)
		}
		if !strings.Contains(c.query, `service_namespace="shop"`) || !strings.Contains(c.query, "[86400s] anchored") {
			t.Errorf("query %s", c.query)
		}
	}

	order := make([]string, len(rep.Services))
	byName := map[string]ReportService{}
	for i, s := range rep.Services {
		order[i] = s.Name + ":" + s.State
		byName[s.Name] = s
	}
	// Most important regression first (a service that stopped answering), quiet ones last.
	want := []string{"legacy:regressed", "orders:regressed", "search:new", "payments:improved", "checkout:steady", "cron:quiet"}
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Errorf("order %v, want %v", order, want)
	}

	orders := byName["orders"]
	kinds := map[string]string{}
	for _, f := range orders.Flags {
		kinds[f.Kind] = f.Severity
	}
	if kinds["latency"] != "critical" || kinds["errors"] == "" {
		t.Errorf("orders flags %+v", orders.Flags)
	}
	if !near(orders.Current.Requests, 1.1*7*86400, 1e-6) || !near(orders.Previous.ErrorRate, 0.1, 1e-3) || !near(orders.Current.ErrorRate, 9.0909, 1e-3) {
		t.Errorf("orders numbers %+v / %+v", orders.Current, orders.Previous)
	}
	// p99 reaches the highest finite bucket: "at least" that.
	if orders.LatencyCapMs != 1000 || orders.Current.P99Ms != 1000 || orders.Current.P95Ms <= orders.Previous.P95Ms {
		t.Errorf("orders latency %+v / %+v cap %v", orders.Current, orders.Previous, orders.LatencyCapMs)
	}
	if len(orders.Endpoints) != 1 || !orders.Endpoints[0].Significant || !orders.Endpoints[0].LatencyChanged || !orders.Endpoints[0].ErrorsChanged {
		t.Errorf("orders endpoints %+v", orders.Endpoints)
	}
	if orders.Deploys.Count != 1 || orders.Deploys.Versions[0].Version != "v2" || orders.Deploys.Versions[0].FirstSeen != (from.Unix()+2*86400)*1000 {
		t.Errorf("orders deploys %+v", orders.Deploys)
	}
	// 9% of requests failed against a 0.1% budget.
	if !orders.Budget.EnoughData || !near(orders.Budget.Used, 90.909, 1e-3) || !near(orders.Budget.PreviousUsed, 1, 1e-3) {
		t.Errorf("orders budget %+v", orders.Budget)
	}
	if c := byName["checkout"]; c.Deploys.Known || len(c.Flags) != 0 {
		t.Errorf("checkout %+v", c)
	}
	if p := byName["payments"]; len(p.Improvements) != 1 || p.Improvements[0].Kind != "latency" || len(p.ImprovedEndpoints) != 1 {
		t.Errorf("payments %+v", p)
	}
	if l := byName["legacy"]; len(l.Flags) != 1 || l.Flags[0].Kind != "traffic" || l.Flags[0].Severity != "critical" {
		t.Errorf("legacy flags %+v", l.Flags)
	}
	if len(rep.Endpoints) != 1 || rep.Endpoints[0].Service != "orders" {
		t.Errorf("namespace endpoints %+v", rep.Endpoints)
	}
	s := rep.Summary
	if s.Services != 6 || s.Regressed != 2 || s.Improved != 1 || s.New != 1 || s.Steady != 1 || s.Quiet != 1 || s.Deploys != 1 || s.OverBudget != 1 {
		t.Errorf("summary %+v", s)
	}
}

// The query text names no dates: reports over overlapping weeks ask the same queries, so the
// metrics store's results cache answers the days they share.
func TestWeeklyReportQueriesDoNotDependOnTheWeek(t *testing.T) {
	to := time.Now().UTC().Truncate(reportDay)
	srv, recorded := fakeSpanMetricsStore(t, nil, nil, 0)
	a, src := anchoredApp(t, srv.URL)
	for _, end := range []time.Time{to, to.Add(-reportDay)} {
		r := reportRequest{namespace: "shop", win: reportWindow{period: "week", from: end.Add(-reportWeek), to: end}, latency: true}
		a.weeklySpanReport(context.Background(), src.prom, anchoredCaps(), r, log.DefaultLogger)
	}
	calls := recorded()
	if len(calls) != 4 {
		t.Fatalf("%d requests, want 4", len(calls))
	}
	texts := map[string]bool{}
	for _, c := range calls {
		texts[c.query] = true
	}
	if len(texts) != 2 {
		t.Errorf("%d distinct query texts over two weeks, want 2", len(texts))
	}
}

func TestWeeklyReportWithoutLatency(t *testing.T) {
	to := time.Now().UTC().Truncate(reportDay)
	from := to.Add(-reportWeek)
	srv, recorded := fakeSpanMetricsStore(t, reportModel(from.Add(-reportWeek).Unix(), from.Unix()), nil, 0)
	a, src := anchoredApp(t, srv.URL)
	r := reportRequest{namespace: "shop", win: reportWindow{period: "week", from: from, to: to}}
	rep := finishWeeklyReport(a.weeklySpanReport(context.Background(), src.prom, anchoredCaps(), r, log.DefaultLogger), nil, 0.999, time.Now())
	if n := len(recorded()); n != 1 {
		t.Errorf("%d requests, want only the requests batch", n)
	}
	if rep.LatencyIncluded {
		t.Error("latency included")
	}
	for _, s := range rep.Services {
		if s.Current.HasLatency {
			t.Errorf("%s has latency", s.Name)
		}
		for _, f := range s.Flags {
			if f.Kind == "latency" {
				t.Errorf("%s latency flag %+v", s.Name, f)
			}
		}
	}
	// Errors still regress without latency.
	if rep.Services[1].Name != "orders" || rep.Services[1].State != reportRegressed {
		t.Errorf("services %+v", rep.Services)
	}
}

func TestWeeklyReportLast24Hours(t *testing.T) {
	now := time.Now()
	win, err := reportWindowFor("24h", "", now)
	if err != nil {
		t.Fatal(err)
	}
	model := reportModel(win.prevFrom().Add(-reportWeek).Unix(), win.from.Unix())
	srv, recorded := fakeSpanMetricsStore(t, model, nil, 0)
	a, src := anchoredApp(t, srv.URL)
	r := reportRequest{namespace: "shop", win: win, latency: true}
	rep := finishWeeklyReport(a.weeklySpanReport(context.Background(), src.prom, anchoredCaps(), r, log.DefaultLogger), nil, 0.999, now)
	if rep.Period != "24h" || rep.WeekEnding != "" || len(rep.Incomplete) > 0 {
		t.Fatalf("report %+v", rep)
	}
	// Hour steps over both 24 hours, a week apart.
	var ranges int
	for _, c := range recorded() {
		if strings.HasSuffix(c.path, "/query_range") {
			ranges++
			if c.step != 3600 {
				t.Errorf("step %d", c.step)
			}
		}
	}
	if ranges != 4 {
		t.Errorf("%d range queries, want 4 (two batches for each 24 hours)", ranges)
	}
	var orders ReportService
	for _, s := range rep.Services {
		if s.Name == "orders" {
			orders = s
		}
	}
	if orders.State != reportRegressed || !near(orders.Current.Requests, 1.1*86400, 1e-6) {
		t.Errorf("orders %+v", orders)
	}
	if len(orders.Flags) == 0 || !strings.Contains(orders.Flags[0].Detail, "the same hours last week") {
		t.Errorf("orders flags %+v", orders.Flags)
	}
}

func TestWeeklyReportNotComparedWhenLastWeekIsMissing(t *testing.T) {
	to := time.Now().UTC().Truncate(reportDay)
	from := to.Add(-reportWeek)
	// Span metrics start on the last day of last week.
	srv, _ := fakeSpanMetricsStore(t, reportModel(from.Add(-reportDay).Unix(), from.Unix()), nil, 0)
	a, src := anchoredApp(t, srv.URL)
	r := reportRequest{namespace: "shop", win: reportWindow{period: "week", from: from, to: to}, latency: true}
	rep := finishWeeklyReport(a.weeklySpanReport(context.Background(), src.prom, anchoredCaps(), r, log.DefaultLogger), nil, 0.999, time.Now())
	if rep.Compared || !near(rep.PreviousCoverage, 1.0/7, 1e-9) {
		t.Fatalf("compared %v coverage %v", rep.Compared, rep.PreviousCoverage)
	}
	for _, s := range rep.Services {
		if len(s.Flags) > 0 || s.State == reportRegressed {
			t.Errorf("%s compared anyway: %+v", s.Name, s)
		}
	}
	if !strings.Contains(strings.Join(rep.Notes, " "), "Not compared with last week") {
		t.Errorf("notes %v", rep.Notes)
	}
}

func TestReportDeploysSkipTheVersionRunningWhenLabelsStart(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	day := int64(86400000)
	pt := func(start int64) smPoint { return smPoint{startMs: start, endMs: start + day, value: 5} }
	series := []smSeries{
		// Versions are known from day 3; v1 was running then, v2 and v3 started this week.
		{labels: fakeLabels("service_name", "orders", "service_version", "v1"), points: []smPoint{pt(3 * day), pt(8 * day)}},
		{labels: fakeLabels("service_name", "orders", "service_version", "v2"), points: []smPoint{pt(9 * day)}},
		{labels: fakeLabels("service_name", "orders", "service_version", "v3"), points: []smPoint{pt(10 * day)}},
		// Version labels start this week: the first one seen is not a deploy.
		{labels: fakeLabels("service_name", "cart", "service_version", "a"), points: []smPoint{pt(8 * day)}},
		{labels: fakeLabels("service_name", "cart"), points: []smPoint{pt(1 * day)}},
	}
	got := a.reportDeploys(series, 7*day)
	if d := got["orders"]; d.Count != 2 || d.Versions[0].Version != "v3" || d.Versions[1].Version != "v2" {
		t.Errorf("orders %+v", d)
	}
	if d := got["cart"]; d.Count != 0 || !d.Known {
		t.Errorf("cart %+v", d)
	}
}

func TestFinishWeeklyReportAddsNewErrorTypes(t *testing.T) {
	base := WeeklyReport{
		From: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC).UnixMilli(),
		Services: []ReportService{
			{Name: "orders", State: reportSteady, Current: ReportNumbers{Requests: 5000}, Flags: []ChangeFlag{}},
			{Name: "checkout", State: reportImproved, Current: ReportNumbers{Requests: 9000}, Flags: []ChangeFlag{}},
		},
	}
	errs := &reportErrorResult{
		info:      ReportErrorTypes{Checked: true, Total: 1},
		byService: map[string][]ReportErrorType{"orders": {{Service: "orders", Type: "TimeoutError", Count: 42}}},
	}
	rep := finishWeeklyReport(base, errs, 0.99, time.Now())
	if rep.Services[0].Name != "orders" || rep.Services[0].State != reportRegressed || rep.Summary.NewErrorTypes != 1 {
		t.Fatalf("services %+v summary %+v", rep.Services, rep.Summary)
	}
	f := rep.Services[0].Flags[0]
	if f.Kind != "new_error" || f.ErrorType != "TimeoutError" || !strings.Contains(f.Detail, "none in the 7 days before") {
		t.Errorf("flag %+v", f)
	}
	// The kept report is not changed.
	if base.Services[0].State != reportSteady || len(base.Services[0].Flags) != 0 {
		t.Errorf("base changed: %+v", base.Services[0])
	}
	if rep.Services[0].Budget.Target != 0.99 || rep.ErrorTypes == nil || !rep.ErrorTypes.Checked {
		t.Errorf("budget %+v error types %+v", rep.Services[0].Budget, rep.ErrorTypes)
	}
}

// reportTempo answers the report's Tempo reads: spans from traceStart on; errors by service and
// type at the given hours.
func reportTempo(t *testing.T, traceStart time.Time, errors map[[2]string][]int64) (*tempoAPI, *[]string) {
	return fakeTempo(t, func(q string, start, end time.Time, _ time.Duration) []tmSeries {
		if !strings.Contains(q, "status=error") {
			if !start.Before(traceStart) {
				return []tmSeries{{Labels: map[string]string{}, Points: []tmPoint{{TimeMs: start.UnixMilli(), Value: 100}}}}
			}
			return nil
		}
		var out []tmSeries
		for k, hours := range errors {
			s := tmSeries{Labels: map[string]string{"resource.service.name": k[0], "event.exception.type": k[1]}}
			for _, h := range hours {
				if h >= start.UnixMilli() && h < end.UnixMilli() && h >= traceStart.UnixMilli() {
					s.Points = append(s.Points, tmPoint{TimeMs: h, Value: 6})
				}
			}
			if len(s.Points) > 0 {
				out = append(out, s)
			}
		}
		return out
	})
}

func TestReportErrorTypes(t *testing.T) {
	reportTempoAnswers = newChangeMemo[[]tmSeries]()
	a := &App{otelCfg: otelconfig.Default()}
	to := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	win := reportWindow{period: "week", from: to.Add(-reportWeek), to: to}
	h := func(day, hour int) int64 { return win.from.Add(time.Duration(day)*reportDay + time.Duration(hour)*time.Hour).UnixMilli() }
	errs := map[[2]string][]int64{
		{"orders", "TimeoutError"}: {h(1, 3), h(2, 5)},     // 12 this week, none before: new
		{"orders", "ParseError"}:   {h(-3, 1), h(2, 1)},    // seen last week too
		{"cart", "RareError"}:      {h(4, 4)},              // too few to call new
		{"cart", "BurstError"}:     {h(5, 1), h(5, 2), h(6, 3)}, // 18: new
	}
	api, seen := reportTempo(t, win.from.Add(-30*reportDay), errs)
	res := a.reportErrorTypes(context.Background(), api, "shop", "", win, to.Add(time.Hour), log.DefaultLogger)
	if !res.info.Checked || res.info.Failed || res.info.Total != 2 || res.info.HistoryFrom != win.from.Add(-reportWeek).UnixMilli() || res.info.Note != "" {
		t.Fatalf("info %+v", res.info)
	}
	if o := res.byService["orders"]; len(o) != 1 || o[0].Type != "TimeoutError" || o[0].Count != 12 || o[0].FirstSeen != h(1, 3) {
		t.Errorf("orders %+v", o)
	}
	if c := res.byService["cart"]; len(c) != 1 || c[0].Type != "BurstError" {
		t.Errorf("cart %+v", c)
	}
	// 14 days, one query each, and 7 probes of the days before.
	if len(*seen) != 21 {
		t.Errorf("%d Tempo queries, want 21", len(*seen))
	}
	for _, q := range *seen {
		if !strings.Contains(q, `resource.service.namespace="shop"`) {
			t.Errorf("query %s", q)
		}
	}
	// Finished days are kept: a second report reads nothing.
	before := len(*seen)
	a.reportErrorTypes(context.Background(), api, "shop", "", win, to.Add(time.Hour), log.DefaultLogger)
	if len(*seen) != before {
		t.Errorf("%d more queries for kept days", len(*seen)-before)
	}
}

func TestReportErrorTypesNeedTracesBeforeThePeriod(t *testing.T) {
	reportTempoAnswers = newChangeMemo[[]tmSeries]()
	a := &App{otelCfg: otelconfig.Default()}
	to := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	win := reportWindow{period: "week", from: to.Add(-reportWeek), to: to}
	errs := map[[2]string][]int64{{"orders", "TimeoutError"}: {win.from.Add(26 * time.Hour).UnixMilli(), win.from.Add(27 * time.Hour).UnixMilli()}}

	// The traces start two hours before the week: too little history to call anything new.
	api, _ := reportTempo(t, win.from.Add(-2*time.Hour), errs)
	res := a.reportErrorTypes(context.Background(), api, "shop", "", win, to.Add(time.Hour), log.DefaultLogger)
	if res.info.Checked || res.info.Total != 0 || !strings.Contains(res.info.Note, "not checked") {
		t.Errorf("short history: %+v", res.info)
	}

	// Three days before the week: checked against them, and said so.
	reportTempoAnswers = newChangeMemo[[]tmSeries]()
	api, _ = reportTempo(t, win.from.Add(-3*reportDay), errs)
	res = a.reportErrorTypes(context.Background(), api, "shop", "", win, to.Add(time.Hour), log.DefaultLogger)
	if !res.info.Checked || res.info.Total != 1 || !strings.Contains(res.info.Note, "3 days of traces") {
		t.Errorf("three days: %+v", res.info)
	}
}

func TestRenderWeeklyReportMarkdown(t *testing.T) {
	to := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	rep := WeeklyReport{
		Namespace: "shop", Period: "week", From: to.Add(-reportWeek).UnixMilli(), To: to.UnixMilli(), Compared: true,
		Summary: ReportSummary{Services: 3, Regressed: 1, Steady: 1, Quiet: 1, Deploys: 2, NewErrorTypes: 1},
		Services: []ReportService{
			{
				Name: "orders", State: reportRegressed,
				Current:  ReportNumbers{Requests: 120000, ErrorRate: 2.5, P95Ms: 820, P99Ms: 2000, HasLatency: true},
				Previous: ReportNumbers{Requests: 100000, ErrorRate: 0.4, P95Ms: 260, P99Ms: 900, HasLatency: true},
				Flags:    []ChangeFlag{{Kind: "latency", Severity: "critical", Title: "p95 is 3.2× last week"}},
				Endpoints: []ReportEndpoint{{Name: "POST /orders", LatencyChanged: true, P95Ms: 1200, PreviousP95Ms: 300}},
				NewErrorTypes: []ReportErrorType{{Type: "TimeoutError", Count: 120}},
				Deploys:       ReportDeploys{Count: 2, Known: true, Versions: []ReportVersion{{Version: "v2"}, {Version: "v1"}}},
				Budget:        ReportBudget{Target: 0.999, Used: 25, EnoughData: true},
			},
			{Name: "checkout", State: reportSteady, Current: ReportNumbers{Requests: 5000}, Previous: ReportNumbers{Requests: 5000}},
			{Name: "cron", State: reportQuiet, Current: ReportNumbers{Requests: 12}},
		},
		Endpoints: []ReportEndpoint{{Service: "orders", Name: "POST /orders", LatencyChanged: true, P95Ms: 1200, PreviousP95Ms: 300}},
		Notes:     []string{reportDBQueriesNote},
	}
	md := renderWeeklyReportMarkdown(rep)
	for _, want := range []string{
		"## Weekly report: shop",
		"Week 2026-12-03 to 2026-12-09 (UTC) vs the week before",
		"**3 services** · 1 regressed · 1 steady · 1 quiet · 2 deploys · 1 new error type",
		"### Regressed\n- **orders**: [critical] p95 is 3.2× last week",
		"120k requests (+20%), errors 2.5% (+2.1 pts), p95 820ms (was 260ms), p99 2.00s (was 900ms)",
		"Endpoints: `POST /orders` p95 1.20s (was 300ms)",
		"New error types: `TimeoutError` (120×)",
		"2 deploys (v2, v1) · error budget used 2500% of 99.9%",
		"### Steady\n- **checkout**",
		"### Quiet\ncron (12 requests)",
		"### Biggest endpoint regressions\n- orders `POST /orders`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "|") {
		t.Errorf("markdown has a table:\n%s", md)
	}
}

func TestWeeklyReportHandler(t *testing.T) {
	to := time.Now().UTC().Truncate(reportDay)
	from := to.Add(-reportWeek)
	srv, _ := fakeSpanMetricsStore(t, reportModel(from.Add(-reportWeek).Unix(), from.Unix()), nil, 0)
	a, _ := anchoredApp(t, srv.URL)
	weeklyReportAnswers = newChangeMemo[WeeklyReport]()
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	if rec := get("/namespaces/shop/weekly-report?week=last-friday"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad week: %d", rec.Code)
	}
	if rec := get("/namespaces/_/weekly-report"); rec.Code != http.StatusBadRequest {
		t.Errorf("no namespace: %d", rec.Code)
	}
	rec := get("/namespaces/shop/weekly-report?slo=0.99")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sloTarget":0.99`) || !strings.Contains(rec.Body.String(), `"name":"orders"`) {
		t.Errorf("json %d: %s", rec.Code, rec.Body.String())
	}
	rec = get("/services/shop/orders/weekly-report?format=markdown")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/markdown") ||
		!strings.Contains(rec.Body.String(), "## Weekly report: shop/orders") || strings.Contains(rec.Body.String(), "checkout") {
		t.Errorf("markdown %d %q:\n%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	// Without a traces datasource the markdown says so instead of listing nothing.
	if !strings.Contains(rec.Body.String(), "No traces datasource") {
		t.Errorf("markdown lacks the error types note:\n%s", rec.Body.String())
	}
}

func TestWeeklyReportTool(t *testing.T) {
	if tool, ok := investigationTools()["weekly_report"]; !ok || tool.run == nil || tool.description == "" {
		t.Fatal("weekly_report tool missing or incomplete")
	}
	to := time.Now().UTC().Truncate(reportDay)
	from := to.Add(-reportWeek)
	srv, recorded := fakeSpanMetricsStore(t, reportModel(from.Add(-reportWeek).Unix(), from.Unix()), nil, 0)
	a, _ := anchoredApp(t, srv.URL)
	a.grafanaURL = srv.URL
	a.settings.MetricsDataSource.UID = "metrics"
	weeklyReportAnswers = newChangeMemo[WeeklyReport]()
	inv := &investigation{app: a, namespace: "shop", headers: http.Header{}}

	text, err := runWeeklyReportTool(context.Background(), inv, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Weekly report: shop", "- **orders**: [critical]", "### Quiet\ncron", "No traces datasource"} {
		if !strings.Contains(text, want) {
			t.Errorf("tool text lacks %q:\n%s", want, text)
		}
	}
	if len(recorded()) == 0 || !strings.Contains(recorded()[0].path, "/api/datasources/proxy/uid/metrics/") {
		t.Errorf("requests %+v", recorded())
	}
	for _, args := range []string{`{"week":"friday"}`, `{"service":"bad name!"}`} {
		if _, err := runWeeklyReportTool(context.Background(), inv, []byte(args)); err == nil {
			t.Errorf("%s: no error", args)
		}
	}
	if _, err := runWeeklyReportTool(context.Background(), &investigation{app: a, headers: http.Header{}}, []byte(`{}`)); err == nil {
		t.Error("no namespace or service: no error")
	}
}

// The error types read the traces datasource, which is the environment's own only when one is
// configured for it: from a shared one they cover every environment, and the report says so.
func TestWeeklyReportSaysWhenErrorTypesCoverEveryEnvironment(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default(), settings: queries.PluginSettings{TracesDataSource: queries.EnvAwareDataSource{
		UID: "tempo-all", ByEnvironment: map[string]queries.DataSourceRef{"prod": {UID: "tempo-prod"}},
	}}}
	for _, tc := range []struct {
		env, uid string
		own      bool
	}{{"prod", "tempo-prod", true}, {"prod", "tempo-all", false}, {"dev", "tempo-all", false}, {"prod,dev", "tempo-all", false}} {
		if got := a.tracesOnlyFor(tc.env, tc.uid); got != tc.own {
			t.Errorf("tracesOnlyFor(%q, %q) = %v, want %v", tc.env, tc.uid, got, tc.own)
		}
	}

	to := time.Now().UTC().Truncate(reportDay)
	from := to.Add(-reportWeek)
	srv, _ := fakeSpanMetricsStore(t, reportModel(from.Add(-reportWeek).Unix(), from.Unix()), nil, 0)
	app, src := anchoredApp(t, srv.URL)
	reportTempoAnswers = newChangeMemo[[]tmSeries]()
	reportErrorAnswers = newChangeMemo[reportErrorResult]()
	weeklyReportAnswers = newChangeMemo[WeeklyReport]()
	api, _ := reportTempo(t, from.Add(-30*reportDay), nil)
	prom, _ := src.prom.(*queries.PrometheusClient)
	cs := changeSources{prom: prom, tempo: api, caps: anchoredCaps()}
	r := reportRequest{namespace: "shop", env: "dev", win: reportWindow{period: "week", from: from, to: to}, errorTypes: true, target: 0.999}
	for _, allEnvs := range []bool{true, false} {
		r.errorTypesAllEnvs = allEnvs
		rep := app.weeklyReport(context.Background(), cs, "", r)
		if rep.ErrorTypes == nil || strings.Contains(rep.ErrorTypes.Note, envTracesNote) != allEnvs {
			t.Errorf("all envs %v: error types %+v", allEnvs, rep.ErrorTypes)
		}
	}
}

// Tempo stamps a bucket at its end, the sample at T counting (T-step, T], so the period's last
// hour is the bucket stamped at to. The report keeps it: an error type thrown only then is new.
func TestReportErrorTypesKeepThePeriodsLastHour(t *testing.T) {
	reportTempoAnswers = newChangeMemo[[]tmSeries]()
	a := &App{otelCfg: otelconfig.Default()}
	to := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	win := reportWindow{period: "week", from: to.Add(-reportWeek), to: to}
	api, _ := fakeTempo(t, func(q string, start, end time.Time, st time.Duration) []tmSeries {
		if !strings.Contains(q, "status=error") {
			return []tmSeries{{Labels: map[string]string{}, Points: []tmPoint{{TimeMs: start.UnixMilli(), Value: 100}}}}
		}
		s := tmSeries{Labels: map[string]string{"resource.service.name": "orders", "event.exception.type": "LateError"}}
		for ts := start.Truncate(st); !ts.After(end); ts = ts.Add(st) {
			if ts.Equal(to) {
				s.Points = append(s.Points, tmPoint{TimeMs: ts.UnixMilli(), Value: 12})
			}
		}
		return []tmSeries{s}
	})
	res := a.reportErrorTypes(context.Background(), api, "shop", "", win, to.Add(time.Hour), log.DefaultLogger)
	if o := res.byService["orders"]; len(o) != 1 || o[0].Type != "LateError" || o[0].Count != 12 {
		t.Errorf("orders %+v, want LateError from the period's last hour (info %+v)", o, res.info)
	}
}
