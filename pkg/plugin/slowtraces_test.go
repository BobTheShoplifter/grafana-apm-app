package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// fakeRequest is one request in the fake Tempo's store.
type fakeRequest struct {
	start time.Time
	dur   time.Duration
	// dbMs is the database call the request made (0: none).
	dbMs int
}

var fakeBoundRe = regexp.MustCompile(`span:duration (>=?) (\d+)us`)

// fakeSlowTempo answers search and quantile queries from reqs the way Tempo does: a search
// keeps the requests within its duration bound, newest first, up to its limit (an &>> search
// only those that made a call), and the quantile query reads the nearest rank. It records
// each query.
func fakeSlowTempo(t *testing.T, reqs []fakeRequest) (*tempoAPI, *[]string) {
	t.Helper()
	var mu sync.Mutex
	seen := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		query := q.Get("q")
		mu.Lock()
		*seen = append(*seen, query)
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/api/metrics/query") {
			_, _ = fmt.Fprint(w, tempoInstantJSON(fakeQuantiles(reqs)))
			return
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		_, _ = fmt.Fprint(w, fakeSearchJSON(reqs, query, limit))
	}))
	t.Cleanup(srv.Close)
	return &tempoAPI{base: srv.URL, client: srv.Client()}, seen
}

func fakeQuantiles(reqs []fakeRequest) []tmSeries {
	if len(reqs) == 0 {
		return nil
	}
	durs := make([]time.Duration, len(reqs))
	for i, r := range reqs {
		durs[i] = r.dur
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	var out []tmSeries
	for _, p := range []float64{0.99, 0.95, 0.9} {
		rank := int(math.Ceil(p*float64(len(durs)))) - 1
		out = append(out, tmSeries{
			Labels: map[string]string{"p": strconv.FormatFloat(p, 'f', -1, 64)},
			Value:  durs[rank].Seconds(),
		})
	}
	return out
}

func fakeSearchJSON(reqs []fakeRequest, query string, limit int) string {
	calls := strings.Contains(query, "&>>")
	var bound time.Duration
	inclusive := false
	if m := fakeBoundRe.FindStringSubmatch(query); m != nil {
		us, _ := strconv.ParseInt(m[2], 10, 64)
		bound, inclusive = time.Duration(us)*time.Microsecond, m[1] == ">="
	}
	var match []int
	for i, r := range reqs {
		if (bound > 0 && (r.dur < bound || (!inclusive && r.dur == bound))) || (calls && r.dbMs == 0) {
			continue
		}
		match = append(match, i)
	}
	sort.SliceStable(match, func(a, b int) bool { return reqs[match[a]].start.After(reqs[match[b]].start) })
	if len(match) > limit {
		match = match[:limit]
	}
	type kv struct {
		Key   string            `json:"key"`
		Value map[string]string `json:"value"`
	}
	type span struct {
		SpanID            string `json:"spanID"`
		Name              string `json:"name"`
		StartTimeUnixNano string `json:"startTimeUnixNano"`
		DurationNanos     string `json:"durationNanos"`
		Attributes        []kv   `json:"attributes"`
	}
	type trace struct {
		TraceID string `json:"traceID"`
		SpanSet struct {
			Spans []span `json:"spans"`
		} `json:"spanSet"`
	}
	out := struct {
		Traces []trace `json:"traces"`
	}{Traces: []trace{}}
	for _, i := range match {
		r := reqs[i]
		tr := trace{TraceID: fmt.Sprintf("%032x", i+1)}
		tr.SpanSet.Spans = append(tr.SpanSet.Spans, span{
			SpanID: fmt.Sprintf("%016x", i+1), Name: "GET /a",
			StartTimeUnixNano: strconv.FormatInt(r.start.UnixNano(), 10),
			DurationNanos:     strconv.FormatInt(int64(r.dur), 10),
			Attributes:        []kv{{Key: "kind", Value: map[string]string{"stringValue": "server"}}},
		})
		if calls {
			tr.SpanSet.Spans = append(tr.SpanSet.Spans, span{
				SpanID: fmt.Sprintf("%016x", 1_000_000+i), Name: "SELECT",
				StartTimeUnixNano: strconv.FormatInt(r.start.Add(time.Millisecond).UnixNano(), 10),
				DurationNanos:     strconv.FormatInt(int64(time.Duration(r.dbMs)*time.Millisecond), 10),
				Attributes: []kv{
					{Key: "kind", Value: map[string]string{"stringValue": "client"}},
					{Key: "db.system", Value: map[string]string{"stringValue": "mysql"}},
				},
			})
		}
		out.Traces = append(out.Traces, tr)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// fakeRequests makes n requests, one a second up to to, with durations a fixed shuffle of
// 1..n ms (so the slowest are spread over the window, not bunched at one end). Every third
// request made a database call.
func fakeRequests(n int, to time.Time) []fakeRequest {
	reqs := make([]fakeRequest, n)
	for i := range reqs {
		ms := (i*7919)%n + 1
		reqs[i] = fakeRequest{start: to.Add(-time.Duration(n-i) * time.Second), dur: time.Duration(ms) * time.Millisecond}
		if i%3 == 0 {
			reqs[i].dbMs = 1
		}
	}
	return reqs
}

// slowestMs is the longest durations of reqs in ms, as many as a list shows, slowest first.
func slowestMs(reqs []fakeRequest) []float64 {
	var ms []float64
	for _, r := range reqs {
		ms = append(ms, float64(r.dur)/float64(time.Millisecond))
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(ms)))
	if len(ms) > endpointTraceRows {
		ms = ms[:endpointTraceRows]
	}
	return ms
}

func rowMs(rows []EndpointTraceRow) []float64 {
	out := make([]float64, len(rows))
	for i, r := range rows {
		out[i] = r.DurationMs
	}
	return out
}

// searchBounds is each search's duration bound, "" for none ("&>>" marks the calls search).
func searchBounds(queries []string) []string {
	var out []string
	for _, q := range queries {
		if strings.Contains(q, "quantile_over_time") {
			out = append(out, "quantiles")
			continue
		}
		b := ""
		if m := fakeBoundRe.FindStringSubmatch(q); m != nil {
			b = m[1] + m[2]
		}
		if strings.Contains(q, "&>>") {
			b = "&>>" + b
		}
		out = append(out, b)
	}
	return out
}

var slowSel = endpointSelectors{svc: `resource.service.name="api"`, ep: `resource.service.name="api" && span:kind=server && span:name="GET /a"`}

func TestSlowestAboveP99IsTheSlowestInTheWindow(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	reqs := fakeRequests(5000, to)
	api, seen := fakeSlowTempo(t, reqs)

	rows, info, err := slowestEndpointTraces(context.Background(), api, slowSel, slowSel.ep, to.Add(-2*time.Hour), to, 0)
	if err != nil {
		t.Fatal(err)
	}
	// p99 of 1..5000 ms is 4950 ms: 50 requests over it, all returned, so the 25 slowest of
	// them are the slowest in the window.
	if got, want := rowMs(rows), slowestMs(reqs); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	if !info.Complete || info.OverMs != 4950 {
		t.Errorf("info = %+v", info)
	}
	if got := strings.Join(searchBounds(*seen), ","); got != "quantiles,>4950000,&>>>=4976000" {
		t.Errorf("searches = %s", got)
	}
	if q := (*seen)[1]; !strings.HasPrefix(q, "{"+slowSel.ep+" && span:duration > 4950000us}") || !strings.Contains(q, "most_recent=true") {
		t.Errorf("bounded search = %s", q)
	}
	// The breakdown query found the calls: every third request made one.
	for _, r := range rows {
		i, _ := strconv.ParseInt(r.TraceID, 16, 64)
		wantCalls := 0
		if (i-1)%3 == 0 {
			wantCalls = 1
		}
		if r.Calls != wantCalls || len(r.Breakdown) != 1+wantCalls {
			t.Errorf("row %s: calls %d, breakdown %+v", r.TraceID, r.Calls, r.Breakdown)
		}
	}
}

func TestSlowestStepsDownWhenTooFewAreOverP99(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	// 300 requests: 3 over p99, 15 over p95, 30 over p90.
	reqs := fakeRequests(300, to)
	api, seen := fakeSlowTempo(t, reqs)

	rows, info, err := slowestEndpointTraces(context.Background(), api, slowSel, slowSel.ep, to.Add(-time.Hour), to, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rowMs(rows), slowestMs(reqs); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	if !info.Complete || info.OverMs != 270 {
		t.Errorf("info = %+v", info)
	}
	if got := strings.Join(searchBounds(*seen), ","); got != "quantiles,>297000,>285000,>270000,&>>>=276000" {
		t.Errorf("searches = %s", got)
	}
}

func TestSlowestWithoutEnoughRequestsListsThemAll(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	reqs := fakeRequests(10, to)
	api, seen := fakeSlowTempo(t, reqs)

	rows, info, err := slowestEndpointTraces(context.Background(), api, slowSel, slowSel.ep, to.Add(-time.Hour), to, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rowMs(rows), slowestMs(reqs); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	if !info.Complete || info.OverMs != 0 {
		t.Errorf("info = %+v", info)
	}
	// p99 and p95 of 1..10 ms are both 10 ms: the step down skips the repeat.
	if got := strings.Join(searchBounds(*seen), ","); got != "quantiles,>10000,>9000,,&>>>=1000" {
		t.Errorf("searches = %s", got)
	}
}

func TestSlowestRaisesTheBoundWhenASearchIsFull(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	reqs := fakeRequests(20000, to)
	api, seen := fakeSlowTempo(t, reqs)

	// The page knows the p99 (19800 ms): 200 requests are over it, more than one search returns.
	rows, info, err := slowestEndpointTraces(context.Background(), api, slowSel, slowSel.ep, to.Add(-6*time.Hour), to, 19800*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rowMs(rows), slowestMs(reqs); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	if !info.Complete || info.OverMs <= 19800 {
		t.Errorf("info = %+v", info)
	}
	bounds := searchBounds(*seen)
	// No quantile query (the page's p99 was enough), one search over it, then raised ones.
	if bounds[0] != ">19800000" || len(bounds) < 3 || !strings.HasPrefix(bounds[1], ">=") || strings.Contains(strings.Join(bounds, ","), "quantiles") {
		t.Errorf("searches = %v", bounds)
	}
}

func TestSlowestKeepsTheSlowestFoundWhenRaisesRunOut(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	// Every request takes 5 ms: no bound can narrow them down.
	reqs := make([]fakeRequest, 300)
	for i := range reqs {
		reqs[i] = fakeRequest{start: to.Add(-time.Duration(300-i) * time.Second), dur: 5 * time.Millisecond}
	}
	api, _ := fakeSlowTempo(t, reqs)
	rows, info, err := slowestEndpointTraces(context.Background(), api, slowSel, slowSel.ep, to.Add(-time.Hour), to, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 25 || info.Complete {
		t.Errorf("%d rows, info %+v", len(rows), info)
	}
}

func TestSlowestTraceListKeepsTheStatusFilter(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	reqs := fakeRequests(500, to)
	api, seen := fakeSlowTempo(t, reqs)

	resp := (&App{}).requestTraces(context.Background(), api, slowSel, "error", traceOrder{slowest: true}, to.Add(-time.Hour), to, log.DefaultLogger)
	if resp.Slowest == nil || !resp.Slowest.Complete || len(resp.Traces) != 25 || len(resp.Points) == 0 {
		t.Fatalf("slowest %+v, %d rows, %d points", resp.Slowest, len(resp.Traces), len(resp.Points))
	}
	for i := 1; i < len(resp.Traces); i++ {
		if resp.Traces[i].DurationMs > resp.Traces[i-1].DurationMs {
			t.Errorf("row %d is slower than the one above it", i)
		}
	}
	// Every query, the scatter's included, keeps to the errors.
	for _, q := range *seen {
		if !strings.Contains(q, slowSel.ep+" && status=error") {
			t.Errorf("query without the status filter: %s", q)
		}
	}

	// The newest list has no slowest info.
	if resp := (&App{}).requestTraces(context.Background(), api, slowSel, "", traceOrder{}, to.Add(-time.Hour), to, log.DefaultLogger); resp.Slowest != nil {
		t.Errorf("newest list: slowest = %+v", resp.Slowest)
	}
}

func TestParseTraceOrder(t *testing.T) {
	cases := []struct {
		query string
		want  traceOrder
		key   string
	}{
		{"", traceOrder{}, ""},
		{"order=newest&minMs=900", traceOrder{}, ""},
		{"order=slowest", traceOrder{slowest: true}, "slowest:0"},
		{"order=slowest&minMs=812.5", traceOrder{slowest: true, p99: 812500 * time.Microsecond}, "slowest:812500"},
		{"order=slowest&minMs=-3", traceOrder{slowest: true}, "slowest:0"},
		{"order=slowest&minMs=NaN", traceOrder{slowest: true}, "slowest:0"},
		{"order=slowest&minMs=Inf", traceOrder{slowest: true}, "slowest:0"},
		{"order=slowest&minMs=1e12", traceOrder{slowest: true}, "slowest:0"},
	}
	for _, c := range cases {
		q, _ := url.ParseQuery(c.query)
		got := parseTraceOrder(q)
		if got != c.want || got.key() != c.key {
			t.Errorf("%q: %+v (key %q), want %+v (key %q)", c.query, got, got.key(), c.want, c.key)
		}
	}
}

func TestDurationBound(t *testing.T) {
	if got := durationBound(0, false); got != "" {
		t.Errorf("no bound = %q", got)
	}
	if got := durationBound(1234567*time.Nanosecond, true); got != " && span:duration >= 1234us" {
		t.Errorf("inclusive = %q", got)
	}
	if got := durationBound(850*time.Millisecond, false); got != " && span:duration > 850000us" {
		t.Errorf("exclusive = %q", got)
	}
}

func TestSlowestRootsPicksTheLongestRequestSpan(t *testing.T) {
	traces := []tempoTrace{
		{TraceID: "a", Spans: []tempoSpan{
			{SpanID: "1", StartMs: 10, Duration: 5 * time.Millisecond, Attrs: map[string]string{"kind": "server"}},
			{SpanID: "2", StartMs: 20, Duration: 9 * time.Millisecond, Attrs: map[string]string{"kind": "server"}},
			{SpanID: "3", StartMs: 30, Duration: 50 * time.Millisecond, Attrs: map[string]string{"kind": "client"}},
		}},
		{TraceID: "b", Spans: []tempoSpan{{SpanID: "4", StartMs: 40, Duration: 9 * time.Millisecond, Attrs: map[string]string{"kind": "consumer"}}}},
		{TraceID: "c", Spans: []tempoSpan{{SpanID: "5", StartMs: 5, Duration: 20 * time.Millisecond, Attrs: map[string]string{"kind": "server"}}}},
	}
	var got []string
	for _, r := range slowestRoots(traces) {
		got = append(got, r.traceID+"/"+r.span.SpanID)
	}
	// Slowest first, newest first among equals; a trace's client span is not a request.
	if strings.Join(got, ",") != "c/5,b/4,a/2" {
		t.Errorf("roots = %v", got)
	}
}
