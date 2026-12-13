package plugin

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
)

func approx(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestParseTempoMetrics(t *testing.T) {
	body := []byte(`{"series":[
	  {"labels":[{"key":"span.db.system","value":{"stringValue":"nil"}},{"key":"span.http.response.status_code","value":{"intValue":"200"}}],
	   "samples":[{"timestampMs":"1000","value":2},{"timestampMs":"2000"}],
	   "exemplars":[{"labels":[{"key":"trace:id","value":{"stringValue":"abc"}},{"key":"span:id","value":{"stringValue":"s1"}}],"value":0.5,"timestampMs":"1500"}]},
	  {"labels":[{"key":"p","value":{"doubleValue":0.95}}],"value":0.25}
	]}`)
	series, err := parseTempoMetrics(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 2 {
		t.Fatalf("got %d series", len(series))
	}
	if v, ok := series[0].Labels["span.db.system"]; !ok || v != "" {
		t.Errorf("nil label should read as empty, got %q (present %v)", v, ok)
	}
	if series[0].Labels["span.http.response.status_code"] != "200" {
		t.Errorf("int label = %q", series[0].Labels["span.http.response.status_code"])
	}
	if len(series[0].Points) != 2 || series[0].Points[1].TimeMs != 2000 || series[0].Points[1].Value != 0 {
		t.Errorf("points = %+v", series[0].Points)
	}
	if ex := series[0].Exemplars; len(ex) != 1 || ex[0].TraceID != "abc" || ex[0].SpanID != "s1" || ex[0].TimeMs != 1500 {
		t.Errorf("exemplars = %+v", ex)
	}
	if series[1].Labels["p"] != "0.95" || series[1].Value != 0.25 {
		t.Errorf("instant series = %+v", series[1])
	}
}

func TestParseTempoSearchDedupesAndPads(t *testing.T) {
	body := []byte(`{"traces":[{"traceID":"1234567890abcdef1234567890abcde","rootServiceName":"api","startTimeUnixNano":"5000000",
	  "spanSet":{"spans":[{"spanID":"a","startTimeUnixNano":"5000000","durationNanos":"2000000","attributes":[{"key":"kind","value":{"stringValue":"server"}}]}]},
	  "spanSets":[{"spans":[{"spanID":"a","durationNanos":"2000000"},{"spanID":"b","name":"SELECT","durationNanos":"1000000","attributes":[{"key":"db.system","value":{"stringValue":"mysql"}}]}]}]}]}`)
	traces, err := parseTempoSearch(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 1 {
		t.Fatalf("got %d traces", len(traces))
	}
	tr := traces[0]
	if tr.TraceID != "01234567890abcdef1234567890abcde" {
		t.Errorf("trace id not padded: %q", tr.TraceID)
	}
	if len(tr.Spans) != 2 {
		t.Fatalf("spans not deduplicated: %d", len(tr.Spans))
	}
	if tr.Spans[0].Attrs["kind"] != "server" || tr.Spans[0].Duration != 2*time.Millisecond || tr.Spans[0].StartMs != 5 {
		t.Errorf("span a = %+v", tr.Spans[0])
	}
	if tr.Spans[1].Name != "SELECT" || tr.Spans[1].Attrs["db.system"] != "mysql" {
		t.Errorf("span b = %+v", tr.Spans[1])
	}
}

func TestEndpointSelectorsQuoteAndScope(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	s := a.endpointSelectors("staging", "api", `GET /v1/"x"`, "server")
	want := `resource.service.name="api" && resource.service.namespace="staging" && span:name="GET /v1/\"x\"" && span:kind=server`
	if s.ep != want {
		t.Errorf("ep = %s\nwant %s", s.ep, want)
	}
	if got := s.outbound("status=error"); !strings.Contains(got, "(span:kind=client || span:kind=producer) && status=error}") {
		t.Errorf("outbound = %s", got)
	}
	noNS := a.endpointSelectors("", "api", "x", "consumer")
	if strings.Contains(noNS.svc, "namespace") || !strings.HasSuffix(noNS.ep, "span:kind=consumer") {
		t.Errorf("no-namespace selector = %s", noNS.ep)
	}
	for _, scope := range []bool{false, true} {
		for _, q := range buildEndpointQueries(s, scope) {
			if strings.Count(q.query, "{") != strings.Count(q.query, "}") {
				t.Errorf("%s: unbalanced braces: %s", q.key, q.query)
			}
		}
	}
	svc := a.serviceSelectors("staging", "api")
	if !strings.HasSuffix(svc.ep, `&& (span:kind=server || span:kind=consumer)`) || strings.Contains(svc.ep, "span:name") {
		t.Errorf("service selector = %s", svc.ep)
	}
	keys := map[string]bool{}
	for _, q := range buildEndpointQueries(svc, true) {
		keys[q.key] = true
	}
	if !keys["epCount"] || keys["spDownCount"] || !keys["errSelf"] {
		t.Errorf("service scope queries: %v", keys)
	}
}

func TestWithoutErrorGroups(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	all := buildEndpointQueries(a.serviceSelectors("staging", "api"), true)
	kept := withoutErrorGroups(all)
	if len(kept) != len(all)-len(errorGroupQueries) {
		t.Fatalf("kept %d of %d queries, want all but %d", len(kept), len(all), len(errorGroupQueries))
	}
	keys := map[string]bool{}
	for _, q := range kept {
		keys[q.key] = true
	}
	if keys["errSelf"] || keys["errInner"] {
		t.Errorf("error-group queries kept: %v", keys)
	}
	// The summary's error count is not an error group.
	if !keys["errors"] || !keys["verErrors"] || !keys["epErrors"] {
		t.Errorf("summary, version or endpoint error counts dropped: %v", keys)
	}
}

func TestMetricsStep(t *testing.T) {
	from := time.Unix(0, 0)
	if got := metricsStep(from, from.Add(30*time.Minute)); got != time.Minute {
		t.Errorf("30m/60 = %v, want 1m floor", got)
	}
	if got := metricsStep(from, from.Add(7*24*time.Hour)); got != 168*time.Minute {
		t.Errorf("7d/60 = %v, want 168m", got)
	}
	if got := metricsStep(from, from.Add(61*time.Minute)); got != 2*time.Minute {
		t.Errorf("61m/60 = %v, want rounded up to 2m", got)
	}
}

func instant(labels map[string]string, v float64) tmSeries {
	return tmSeries{Labels: labels, Value: v}
}

func TestAssembleEndpointDetail(t *testing.T) {
	from := time.Unix(0, 0)
	to := from.Add(100 * time.Second)
	step := 10 * time.Second
	mysql := map[string]string{"span.db.system": "mysql", "span.server.address": "db1", "span.messaging.system": ""}
	geo := map[string]string{"span.db.system": "", "span.server.address": "geo.example.com", "span.messaging.system": ""}
	r := map[string][]tmSeries{
		"count":     {instant(nil, 200)},
		"errors":    {instant(nil, 10)},
		"totalTime": {instant(nil, 20)}, // seconds of endpoint time
		"quantiles": {
			instant(map[string]string{"p": "0.5"}, 0.05),
			instant(map[string]string{"p": "0.95"}, 0.2),
			instant(map[string]string{"p": "0.99"}, 0.4),
		},
		"upCount":    {instant(map[string]string{"resource.service.name": "frontend", "kind": "client"}, 150)},
		"upErrors":   {instant(map[string]string{"resource.service.name": "frontend", "kind": "client"}, 3)},
		"downCount":  {instant(mysql, 400), instant(geo, 20)},
		"downErrors": {instant(geo, 1)},
		"downTime":   {instant(mysql, 8), instant(geo, 30)}, // parallel calls: more than the endpoint
		"downP95":    {instant(mysql, 0.01)},
		// Bucketed by Tempo, the sample at T counting (T-step, T]: the one at 0 is before the window.
		"verCount": {
			{Labels: map[string]string{"resource.service.version": "v1"}, Points: []tmPoint{{0, 7}, {10000, 50}, {20000, 50}, {30000, 0}}},
			{Labels: map[string]string{"resource.service.version": "v2"}, Points: []tmPoint{{20000, 0}, {90000, 60}, {100000, 40}}},
		},
		"verTotal":  {instant(map[string]string{"resource.service.version": "v1"}, 100), instant(map[string]string{"resource.service.version": "v2"}, 100)},
		"verErrors": {instant(map[string]string{"resource.service.version": "v2"}, 10)},
		"errSelf": {{Labels: map[string]string{"event.exception.type": "TimeoutError", "span.http.response.status_code": "504"},
			Points: []tmPoint{{0, 0}, {50000, 4}, {60000, 6}}}},
	}
	resp := assembleEndpointDetail("GET /x", "server", r, from, to, step)

	if resp.Mode != "traceql" {
		t.Errorf("mode = %s", resp.Mode)
	}
	approx(t, "rate", resp.Summary.Rate, 2)
	approx(t, "errorRate", resp.Summary.ErrorRate, 5)
	approx(t, "p95", resp.Summary.P95Ms, 200)
	approx(t, "untraced", resp.Summary.UntracedRate, 0.5)

	if len(resp.Upstreams) != 1 || resp.Upstreams[0].Service != "frontend" {
		t.Fatalf("upstreams = %+v", resp.Upstreams)
	}
	approx(t, "upstream errorRate", resp.Upstreams[0].ErrorRate, 2)

	if len(resp.Downstreams) != 2 {
		t.Fatalf("downstreams = %+v", resp.Downstreams)
	}
	// geo took 30s of a 20s total (parallel calls): share is capped at 1 and sorts first.
	if resp.Downstreams[0].Address != "geo.example.com" || resp.Downstreams[0].Type != "http" {
		t.Errorf("first downstream = %+v", resp.Downstreams[0])
	}
	approx(t, "geo share", resp.Downstreams[0].TimeShare, 1)
	approx(t, "geo errorRate", resp.Downstreams[0].ErrorRate, 5)
	if d := resp.Downstreams[1]; d.Type != "database" || d.Name != "mysql · db1" {
		t.Errorf("mysql peer = %+v", d)
	}
	approx(t, "mysql share", resp.Downstreams[1].TimeShare, 0.4)
	approx(t, "mysql per request", resp.Downstreams[1].PerRequest, 2)
	approx(t, "mysql p95", resp.Downstreams[1].P95Ms, 10)

	if len(resp.Versions) != 2 {
		t.Fatalf("versions = %+v", resp.Versions)
	}
	v2, v1 := resp.Versions[0], resp.Versions[1]
	if v2.Version != "v2" || !v2.Active || v2.FirstSeen != 80000 || v2.LastSeen != 100000 {
		t.Errorf("v2 = %+v", v2)
	}
	if v1.Version != "v1" || v1.Active || v1.FirstSeen != 0 || v1.LastSeen != 20000 || v1.Requests != 100 {
		t.Errorf("v1 = %+v", v1)
	}
	approx(t, "v2 errorRate", v2.ErrorRate, 10)

	if len(resp.Errors) != 1 {
		t.Fatalf("errors = %+v", resp.Errors)
	}
	if e := resp.Errors[0]; e.Type != "TimeoutError" || e.StatusCode != "504" || e.Count != 10 || e.FirstSeen != 50000 || e.LastSeen != 60000 || len(e.Buckets) != 2 { // the sample at from counts only time before the window
		t.Errorf("error group = %+v", e)
	}
}

func TestBuildSpanRows(t *testing.T) {
	k := func(svc, name, kind string) map[string]string {
		return map[string]string{"resource.service.name": svc, "name": name, "kind": kind}
	}
	counts := []tmSeries{instant(k("api", "SELECT users", "client"), 300), instant(k("api", "cache.get", "internal"), 100)}
	times := []tmSeries{instant(k("api", "SELECT users", "client"), 3), instant(k("api", "cache.get", "internal"), 1)}
	errs := []tmSeries{instant(k("api", "SELECT users", "client"), 30)}
	rows := buildSpanRows(counts, times, errs, 100, 10, false)
	if len(rows) != 2 || rows[0].Span != "SELECT users" {
		t.Fatalf("rows = %+v", rows)
	}
	approx(t, "per request", rows[0].PerRequest, 3)
	approx(t, "avg ms", rows[0].AvgMs, 10)
	approx(t, "error rate", rows[0].ErrorRate, 10)
	approx(t, "share", rows[0].TimeShare, 0.3)
	up := buildSpanRows(counts, times, nil, 100, 10, true)
	if up[0].TimeShare != 0 {
		t.Errorf("upstream rows must not claim a share of the endpoint's time: %+v", up[0])
	}
}

func TestWithin(t *testing.T) {
	root := tempoSpan{StartMs: 1000, Duration: 100 * time.Millisecond}
	cases := []struct {
		start float64
		want  bool
	}{
		{1000, true}, {1050, true}, {1100, true}, {999.5, true},
		{900, false}, {1102, false}, // another request of the same trace
	}
	for _, c := range cases {
		if got := within(root, tempoSpan{StartMs: c.start, Duration: 10 * time.Millisecond}); got != c.want {
			t.Errorf("within(start %v) = %v, want %v", c.start, got, c.want)
		}
	}
}

func TestBuildTraceRow(t *testing.T) {
	root := tempoSpan{SpanID: "r", StartMs: 1000, Duration: 100 * time.Millisecond, Attrs: map[string]string{
		"kind": "server", "status": "error", "http.request.method": "GET", "http.response.status_code": "500",
		"client.address": "1.2.3.4", "statusMessage": "boom",
	}}
	db := func(ms int) tempoSpan {
		return tempoSpan{Duration: time.Duration(ms) * time.Millisecond, Attrs: map[string]string{"kind": "client", "db.system": "mysql", "server.address": "db1"}}
	}
	http := tempoSpan{Duration: 30 * time.Millisecond, Attrs: map[string]string{"kind": "client", "server.address": "geo.example.com"}}

	row := buildTraceRow("t", root, []tempoSpan{db(10), db(20), http})
	if !row.Error || row.StatusCode != "500" || row.Method != "GET" || row.ClientIP != "1.2.3.4" || row.Calls != 3 {
		t.Errorf("row = %+v", row)
	}
	if len(row.Breakdown) != 3 || row.Breakdown[0].Label != "self" {
		t.Fatalf("breakdown = %+v", row.Breakdown)
	}
	approx(t, "self", row.Breakdown[0].Ms, 40)
	if row.Breakdown[1].Label != "mysql" {
		t.Errorf("largest call first: %+v", row.Breakdown)
	}
	approx(t, "mysql", row.Breakdown[1].Ms, 30)
	approx(t, "geo", row.Breakdown[2].Ms, 30)

	// Parallel calls adding up to more than the request are scaled to fit.
	par := buildTraceRow("t", root, []tempoSpan{db(150), http})
	approx(t, "self (parallel)", par.Breakdown[0].Ms, 0)
	var sum float64
	for _, p := range par.Breakdown {
		sum += p.Ms
	}
	approx(t, "parts sum to the request", sum, 100)
}

func TestPadTraceID(t *testing.T) {
	cases := map[string]string{
		"abc":                              "0000000000000abc",
		"1234567890abcdef":                 "1234567890abcdef",
		"234567890abcdef1234567890abcdef":  "0234567890abcdef1234567890abcdef",
		"1234567890abcdef1234567890abcdef": "1234567890abcdef1234567890abcdef",
		"":                                 "",
	}
	for in, want := range cases {
		if got := padTraceID(in); got != want {
			t.Errorf("padTraceID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildServiceEndpoints(t *testing.T) {
	ep := func(name, kind string, extra ...string) map[string]string {
		m := map[string]string{"name": name, "kind": kind}
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}
	r := map[string][]tmSeries{
		"epCount":  {instant(ep("GET /a", "server"), 100), instant(ep("GET /b", "server"), 10), instant(ep("q", "consumer"), 0)},
		"epErrors": {instant(ep("GET /b", "server"), 5)},
		"epQuantiles": {
			instant(ep("GET /a", "server", "p", "0.95"), 0.2),
			instant(ep("GET /b", "server", "p", "0.5"), 0.01),
		},
		"epTime": {instant(ep("GET /a", "server"), 5), instant(ep("GET /b", "server"), 50)},
	}
	rows := buildServiceEndpoints(r, 100)
	if len(rows) != 2 || rows[0].Name != "GET /b" {
		t.Fatalf("rows by total time, empty endpoints dropped: %+v", rows)
	}
	approx(t, "b error rate", rows[0].ErrorRate, 50)
	approx(t, "b p50", rows[0].P50Ms, 10)
	approx(t, "a p95", rows[1].P95Ms, 200)
	approx(t, "a rate", rows[1].Rate, 1)
}

func TestServiceErrorGroupsNameTheEndpoint(t *testing.T) {
	self := []tmSeries{{Labels: map[string]string{"name": "GET /a", "event.exception.type": "TypeError"}, Points: []tmPoint{{1000, 2}}}}
	groups := buildErrorGroups(self, nil, nil, nil, time.UnixMilli(10_000))
	if len(groups) != 1 || groups[0].Where != "GET /a" {
		t.Fatalf("groups: %+v", groups)
	}
}

func TestFormatRequestDetail(t *testing.T) {
	r := emptyEndpointDetail("api", "service", "")
	r.Mode = "traceql"
	r.Summary = EndpointSummary{Requests: 10, Rate: 0.1, P95Ms: 120}
	r.Endpoints = []ServiceEndpointRow{{Name: "GET /a", Kind: "server", Requests: 10, Errors: 2, ErrorRate: 20}}
	r.Downstreams = []EndpointPeer{{Name: "mysql · db1", Type: "database", PerRequest: 2, TimeShare: 0.4}}
	r.Errors = []EndpointErrorGroup{{Where: "GET /a", Type: "TypeError", Count: 2, Message: "x is undefined", TraceID: "abc"}}
	out := formatRequestDetail("Service api", r, time.Unix(0, 0), time.Unix(100, 0))
	for _, want := range []string{"p95 120.0ms", `"GET /a" (server)`, "Most errors", "mysql · db1 [database]", "40.0% of time", "TypeError at GET /a", "trace abc"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(formatRequestDetail("x", emptyEndpointDetail("x", "server", "down"), time.Unix(0, 0), time.Unix(1, 0)), "no trace metrics") {
		t.Error("unavailable detail must say so")
	}
}

func TestAPMToolsRegistered(t *testing.T) {
	tools := investigationTools()
	for _, name := range []string{"service_overview", "endpoint_detail", "dependency_detail", "traceql_metrics"} {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("tool %s not registered", name)
			continue
		}
		if tool.run == nil || tool.description == "" {
			t.Errorf("tool %s incomplete", name)
		}
	}
}

func TestIncompleteSections(t *testing.T) {
	got := incompleteSections([]string{"errSelf", "epCount", "errors", "downP95", "downTime", "spUpTime"})
	want := []string{"summary", "endpoints", "calls out", "error groups", "span summary"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("incompleteSections = %v, want %v", got, want)
	}
	if incompleteSections(nil) != nil {
		t.Error("nothing failed: no sections")
	}
}

func TestPartialAnswersAreNotCached(t *testing.T) {
	c := newResponseCache()
	calls := 0
	partial := func(context.Context) (any, error) {
		calls++
		return EndpointDetailResponse{Mode: "traceql", Incomplete: []string{"summary"}}, nil
	}
	for i := 0; i < 2; i++ {
		if _, err := c.getOrCompute(context.Background(), "k", partial); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Errorf("a partial answer was served from the cache (computed %d times)", calls)
	}
	full := func(context.Context) (any, error) {
		calls++
		return EndpointDetailResponse{Mode: "traceql"}, nil
	}
	calls = 0
	_, _ = c.getOrCompute(context.Background(), "k2", full)
	_, _ = c.getOrCompute(context.Background(), "k2", full)
	if calls != 1 {
		t.Errorf("a full answer must be cached (computed %d times)", calls)
	}
}

func TestServiceScopeInnerErrorsSkipNestedRequests(t *testing.T) {
	s := endpointSelectors{svc: `resource.service.name="api"`, ep: `resource.service.name="api" && (span:kind=server || span:kind=consumer)`}
	find := func(qs []endpointQuery) string {
		for _, q := range qs {
			if q.key == "errInner" {
				return q.query
			}
		}
		return ""
	}
	if q := find(buildEndpointQueries(s, true)); !strings.Contains(q, "span:kind!=server && span:kind!=consumer") {
		t.Errorf("service scope errInner counts nested requests twice: %s", q)
	}
	if q := find(buildEndpointQueries(s, false)); strings.Contains(q, "span:kind!=server") {
		t.Errorf("endpoint scope errInner must keep nested requests of other endpoints: %s", q)
	}
}

func TestBuildErrorGroupsMergesSameKey(t *testing.T) {
	pts := func(v ...float64) []tmPoint {
		out := make([]tmPoint, len(v))
		for i, x := range v {
			out[i] = tmPoint{TimeMs: int64(i+1) * 1000, Value: x}
		}
		return out
	}
	self := []tmSeries{{Labels: map[string]string{"name": "GET /a", "event.exception.type": "E"}, Points: pts(1, 0, 2)}}
	inner := []tmSeries{{Labels: map[string]string{"name": "GET /a", "event.exception.type": "E"}, Points: pts(0, 3, 0)}}
	groups := buildErrorGroups(self, inner, nil, nil, time.UnixMilli(10_000))
	if len(groups) != 1 {
		t.Fatalf("groups = %+v, want one", groups)
	}
	g := groups[0]
	if g.Count != 6 || g.FirstSeen != 1000 || g.LastSeen != 3000 || g.Buckets[1] != 3 {
		t.Errorf("merged group = %+v", g)
	}
}

// The range answer's last slot reaches past the window's end: the counts come from the
// instant answer over exactly the window, a series seen only after the window makes no group,
// and last seen stays inside the window.
func TestBuildErrorGroupsCountExactlyTheWindow(t *testing.T) {
	a := map[string]string{"name": "GET /a", "event.exception.type": "E"}
	late := map[string]string{"name": "GET /b", "event.exception.type": "E"}
	self := []tmSeries{
		{Labels: a, Points: []tmPoint{{TimeMs: 60_000, Value: 4}, {TimeMs: 120_000, Value: 3}}},
		{Labels: late, Points: []tmPoint{{TimeMs: 120_000, Value: 2}}},
	}
	totals := map[string]float64{labelsKey(a): 5} // 4 + the 1 of the last slot inside the window
	end := time.UnixMilli(90_000)
	groups := buildErrorGroups(self, nil, totals, map[string]float64{}, end)
	if len(groups) != 1 || groups[0].Where != "GET /a" {
		t.Fatalf("groups = %+v, want only GET /a", groups)
	}
	if g := groups[0]; g.Count != 5 || g.LastSeen != 90_000 {
		t.Errorf("group = %+v, want count 5 and last seen at the window's end", g)
	}
	// Without the instant answer (its query failed) the range sum is the count.
	if g := buildErrorGroups(self[:1], nil, nil, nil, end)[0]; g.Count != 7 {
		t.Errorf("fallback count = %v, want 7", g.Count)
	}
}

func TestExactTotals(t *testing.T) {
	l := map[string]string{"event.exception.type": "E"}
	r := map[string][]tmSeries{"ok": {{Labels: l, Value: 2}, {Labels: l, Value: 1}}, "empty": nil}
	if got := exactTotals(r, "ok"); got[labelsKey(l)] != 3 {
		t.Errorf("ok = %v", got)
	}
	if got := exactTotals(r, "empty"); got == nil || len(got) != 0 {
		t.Errorf("an answered query with no series must be an empty, non-nil map: %v", got)
	}
	if got := exactTotals(r, "failed"); got != nil {
		t.Errorf("a failed query must be nil: %v", got)
	}
}

func TestAPMToolArgs(t *testing.T) {
	inv := &investigation{service: "api", namespace: "prod"}
	cases := []struct {
		args         apmServiceArgs
		wantNs, want string
	}{
		{apmServiceArgs{}, "prod", "api"},
		{apmServiceArgs{Service: "api"}, "prod", "api"},
		{apmServiceArgs{Service: "api", Namespace: "staging"}, "staging", "api"},
		{apmServiceArgs{Service: "worker"}, "", "worker"},
	}
	for _, c := range cases {
		ns, svc := inv.serviceArg(c.args)
		if ns != c.wantNs || svc != c.want {
			t.Errorf("serviceArg(%+v) = %q, %q; want %q, %q", c.args, ns, svc, c.wantNs, c.want)
		}
	}
	for in, want := range map[string]string{"api.example.com": "api.example.com", "postgresql · db1:5432": "db1:5432", " redis · cache ": "cache"} {
		if got := dependencyToolName(in); got != want {
			t.Errorf("dependencyToolName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatRequestDetailFlagsGapsAndNamesDependencies(t *testing.T) {
	r := emptyEndpointDetail("api", "service", "")
	r.Mode = "traceql"
	r.Incomplete = []string{"summary", "endpoints"}
	r.Downstreams = []EndpointPeer{{Name: "mysql · db1:3306", Type: "database", Address: "db1:3306"}}
	out := formatRequestDetail("Service api", r, time.Unix(0, 0), time.Unix(100, 0))
	for _, want := range []string{"INCOMPLETE", "summary, endpoints", "dependency_detail name: db1:3306"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in: %s", want, out)
		}
	}
}

// Tempo answers at most 7 days: a 30-day window's counts cover the last 7 days, and the rates
// must divide by those, not by 30 days.
func TestRequestDetailRateCoversOnlyWhatTempoAnswers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
		end, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
		// One request a second over the range Tempo was asked for.
		_, _ = io.WriteString(w, `{"series":[{"labels":[],"value":`+strconv.FormatInt(end-start, 10)+`}]}`)
	}))
	defer srv.Close()
	app := endpointDetailTestApp(srv.URL)
	to := time.Now().Truncate(time.Minute)
	from := to.Add(-30 * 24 * time.Hour)
	w := httptest.NewRecorder()
	app.handleEndpointDetail(w, endpointDetailRequest(context.Background(), from, to))
	var resp EndpointDetailResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if math.Abs(resp.Summary.Rate-1) > 0.01 {
		t.Errorf("rate = %v req/s, want 1 (counts over the clamped window divided by it)", resp.Summary.Rate)
	}
}
