package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
)

const testStack = "OrderNotFoundError: No order 4711\n" +
	"    at OrderService.get (/app/dist/orders/order.service.js:38:19)\n" +
	"    at async OrderController.get (/app/dist/orders/order.controller.js:30:47)"

func errSeries(kind, name, exType, stack, version string, points ...tmPoint) tmSeries {
	return tmSeries{Labels: map[string]string{
		"kind": kind, "name": name, "event.exception.type": exType,
		"event.exception.stacktrace": stack, "resource.service.version": version,
	}, Points: points}
}

func TestIdentifyError(t *testing.T) {
	a, ok := identifyError("internal", "OrderService.get", "OrderNotFoundError", testStack)
	if !ok || a.kind != "exception" || !strings.HasPrefix(a.fp, "v1:") {
		t.Errorf("exception = %+v", a)
	}
	other := strings.Replace(testStack, "No order 4711", "No order 99", 1)
	if b, _ := identifyError("internal", "OrderService.get", "OrderNotFoundError", other); b.fp != a.fp {
		t.Error("the same throw site with another message must be the same group")
	}
	if s, ok := identifyError("server", "GET /orders", "", ""); !ok || s.kind != "status" {
		t.Errorf("failed request = %+v", s)
	}
	if _, ok := identifyError("internal", "OrderController.get", "", ""); ok {
		t.Error("an internal span passing an error up is not a group")
	}
}

func TestWindowSlots(t *testing.T) {
	from := time.UnixMilli(6_575_000)
	to := time.UnixMilli(8_351_000)
	first, n := windowSlots(from, to, 300*time.Second)
	// Tempo stamps (T-step, T]: the first slot after from is 6600, the last covering to is 8400.
	if first != 6_600_000 || n != 7 {
		t.Errorf("slots = %d x %d", first, n)
	}
}

func TestGroupErrorSeries(t *testing.T) {
	from := time.UnixMilli(0)
	to := time.UnixMilli(600_000)
	step := time.Minute
	other := strings.Replace(testStack, "No order 4711", "No order 99", 1)
	series := []tmSeries{
		errSeries("internal", "OrderService.get", "OrderNotFoundError", testStack, "v2",
			tmPoint{TimeMs: 0, Value: 50}, // before the window: Tempo's extra first bucket
			tmPoint{TimeMs: 120_000, Value: 2}, tmPoint{TimeMs: 180_000, Value: 1}),
		errSeries("internal", "OrderService.get", "OrderNotFoundError", other, "v1", tmPoint{TimeMs: 300_000, Value: 4}),
		errSeries("server", "GET /orders/:id", "", "", "v2", tmPoint{TimeMs: 240_000, Value: 3}),
		errSeries("internal", "OrderController.get", "", "", "v2", tmPoint{TimeMs: 240_000, Value: 9}),
	}
	groups := groupErrorSeries(series, nil, from, to, step)
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want the stack group and the failed request", len(groups))
	}
	var ex, st *errorGroupAcc
	for _, g := range groups {
		if g.g.Kind == "exception" {
			ex = g
		} else {
			st = g
		}
	}
	if ex.g.Count != 7 || len(ex.g.Buckets) != 10 || ex.g.Buckets[1] != 2 || ex.g.Buckets[4] != 4 {
		t.Errorf("exception counts = %v %v", ex.g.Count, ex.g.Buckets)
	}
	if ex.g.FirstSeen != 60_000 || ex.g.LastSeen != 300_000 {
		t.Errorf("first/last = %d/%d", ex.g.FirstSeen, ex.g.LastSeen)
	}
	// Each version with the end of its own first bucket in the window.
	if len(ex.versions) != 2 || ex.versions["v1"] != 300_000 || ex.versions["v2"] != 120_000 {
		t.Errorf("versions = %v", ex.versions)
	}
	if ex.g.Message != "No order <num>" || len(ex.g.Frames) != 2 || !strings.HasPrefix(ex.g.Frames[0], "OrderService.get (") {
		t.Errorf("message %q frames %v", ex.g.Message, ex.g.Frames)
	}
	// The frames' lines are the busiest variant's (4 on v1 against 3 on v2), and so is the version.
	if len(ex.g.Stack) != 2 || ex.g.Stack[0].Line != 38 || ex.g.Stack[1].Line != 30 || ex.g.StackVersion != "v1" {
		t.Errorf("stack %+v on %q", ex.g.Stack, ex.g.StackVersion)
	}
	if st.g.Count != 3 || st.g.Where != "GET /orders/:id" || st.g.SpanKind != "server" {
		t.Errorf("failed request group = %+v", st.g)
	}

	// With the instant answer the counts are exactly the window's: the last slot (10 min) also
	// counts the 15s after a window ending at 9:45, and a series seen only there is no group.
	end := time.UnixMilli(585_000)
	edge := errSeries("server", "GET /late", "", "", "v2", tmPoint{TimeMs: 600_000, Value: 2})
	totals := []tmSeries{
		instant(series[0].Labels, 3), instant(series[1].Labels, 4), instant(series[2].Labels, 2), instant(series[3].Labels, 9),
	}
	exact := groupErrorSeries(append(series, edge), totals, from, end, step)
	if len(exact) != 2 {
		t.Fatalf("groups = %d, want the two in the window", len(exact))
	}
	for _, g := range exact {
		if want := map[string]float64{"exception": 7, "status": 2}[g.g.Kind]; g.g.Count != want || g.g.LastSeen > end.UnixMilli() {
			t.Errorf("%s group = %v errors, last seen %d; want %v", g.g.Kind, g.g.Count, g.g.LastSeen, want)
		}
	}
}

func TestHistoryDeployAndNew(t *testing.T) {
	from := time.UnixMilli(10 * 3_600_000)
	to := from.Add(time.Hour)
	step := time.Minute
	old := errSeries("internal", "OrderService.get", "OrderNotFoundError", testStack, "v2", tmPoint{TimeMs: from.UnixMilli() + 600_000, Value: 1})
	freshStack := strings.Replace(testStack, "OrderService.get", "OrderService.place", 1)
	fresh := errSeries("internal", "OrderService.place", "OrderNotFoundError", freshStack, "v2", tmPoint{TimeMs: from.UnixMilli() + 1_800_000, Value: 1})
	both := errSeries("server", "GET /a", "", "", "v1", tmPoint{TimeMs: from.UnixMilli() + 1_800_000, Value: 1})
	both2 := errSeries("server", "GET /a", "", "", "v2", tmPoint{TimeMs: from.UnixMilli() + 2_400_000, Value: 1})
	groups := groupErrorSeries([]tmSeries{old, fresh, both, both2}, nil, from, to, step)

	hist := buildErrorHistory([]tmSeries{
		errSeries("internal", "OrderService.get", "OrderNotFoundError", testStack, "",
			tmPoint{TimeMs: 3_600_000, Value: 0}, tmPoint{TimeMs: 4 * 3_600_000, Value: 2}),
	}, time.UnixMilli(3_000_000), 10*time.Minute)
	applyErrorHistory(groups, &hist)

	timeline := buildVersionTimeline([]tmSeries{
		{Labels: map[string]string{"resource.service.version": "v1"}, Points: []tmPoint{{TimeMs: 3_300_000, Value: 9}, {TimeMs: from.UnixMilli() + 1_800_000, Value: 9}}},
		{Labels: map[string]string{"resource.service.version": "v2"}, Points: []tmPoint{{TimeMs: from.UnixMilli() + 600_000, Value: 0}, {TimeMs: from.UnixMilli() + 900_000, Value: 9}, {TimeMs: to.UnixMilli(), Value: 9}}},
	}, time.UnixMilli(3_000_000), 5*time.Minute)
	d := latestDeploy(&timeline, groups, step.Milliseconds())
	if d == nil || d.Version != "v2" || d.Previous != "v1" || d.At != from.UnixMilli()+600_000 {
		t.Fatalf("deploy = %+v", d)
	}
	markNewErrors(groups, d)
	for _, acc := range groups {
		switch acc.g.Where {
		case "OrderService.get":
			if acc.g.FirstSeen != 4*3_600_000-600_000 || acc.g.New {
				t.Errorf("seen before the window: first %d new %v", acc.g.FirstSeen, acc.g.New)
			}
		case "OrderService.place":
			if !acc.g.New {
				t.Error("first seen after the deploy, on the new version only: new")
			}
		case "GET /a":
			if acc.g.New {
				t.Error("seen on the previous version too: not new")
			}
		}
	}

	// One version all along may only mean the data starts there: no deploy time.
	single := errVersionTimeline{From: 0, StepMs: 300_000, Versions: []versionSpan{{Version: "v2", FirstEnd: 900_000, LastEnd: 9_000_000}}}
	if d := latestDeploy(&single, nil, 60_000); d == nil || d.At != 0 {
		t.Errorf("single version deploy = %+v", d)
	}
	// A version the errors show but the cached timeline does not know yet is the newest.
	g := groupErrorSeries([]tmSeries{errSeries("server", "GET /b", "", "", "v3", tmPoint{TimeMs: from.UnixMilli() + 3_000_000, Value: 1})}, nil, from, to, step)
	if d := latestDeploy(&timeline, g, step.Milliseconds()); d.Version != "v3" || d.Previous != "v2" || d.At != from.UnixMilli()+2_940_000 {
		t.Errorf("fresh deploy = %+v", d)
	}
	if latestDeploy(&errVersionTimeline{}, nil, 1) != nil {
		t.Error("no versions: no deploy")
	}
}

// The cached version timeline does not know v3 yet. A chronic group thrown on v2 since the window
// started and, in the last minutes, on v3 too dates v3's deploy at v3's own first error, not at
// the group's first. With v4 showing up later still, v4 is the newest.
func TestFreshDeployIsDatedByItsOwnErrors(t *testing.T) {
	from := time.UnixMilli(10 * 3_600_000)
	to := from.Add(time.Hour)
	step := time.Minute
	timeline := errVersionTimeline{From: from.UnixMilli() - 24*3_600_000, StepMs: 300_000, Versions: []versionSpan{
		{Version: "v1", FirstEnd: from.UnixMilli() - 20*3_600_000, LastEnd: from.UnixMilli() - 3_600_000},
		{Version: "v2", FirstEnd: from.UnixMilli() - 3_600_000, LastEnd: to.UnixMilli()},
	}}
	var chronic []tmPoint
	for ms := from.UnixMilli() + 60_000; ms <= to.UnixMilli(); ms += 60_000 {
		chronic = append(chronic, tmPoint{TimeMs: ms, Value: 2})
	}
	v3At := to.UnixMilli() - 5*60_000
	groups := groupErrorSeries([]tmSeries{
		errSeries("server", "GET /a", "", "", "v2", chronic...),
		errSeries("server", "GET /a", "", "", "v3", tmPoint{TimeMs: v3At, Value: 1}, tmPoint{TimeMs: to.UnixMilli(), Value: 1}),
	}, nil, from, to, step)
	d := latestDeploy(&timeline, groups, step.Milliseconds())
	if d == nil || d.Version != "v3" || d.Previous != "v2" || d.At != v3At-60_000 {
		t.Fatalf("deploy = %+v, want v3 from %d", d, v3At-60_000)
	}
	markNewErrors(groups, d)
	for _, acc := range groups {
		if acc.g.New {
			t.Error("a group thrown on v2 before v3 is not new")
		}
	}

	v4At := to.UnixMilli() - 2*60_000
	groups = groupErrorSeries([]tmSeries{
		errSeries("server", "GET /a", "", "", "v3", tmPoint{TimeMs: v3At, Value: 1}),
		errSeries("server", "GET /b", "", "", "v4", tmPoint{TimeMs: v4At, Value: 1}),
	}, nil, from, to, step)
	if d := latestDeploy(&timeline, groups, step.Milliseconds()); d.Version != "v4" || d.At != v4At-60_000 {
		t.Errorf("two fresh versions: deploy = %+v, want v4 from %d", d, v4At-60_000)
	}
}

func TestFirstSeenBeyondLookback(t *testing.T) {
	from := time.UnixMilli(10 * 3_600_000)
	groups := groupErrorSeries([]tmSeries{errSeries("server", "GET /a", "", "", "", tmPoint{TimeMs: from.UnixMilli() + 60_000, Value: 1})}, nil, from, from.Add(time.Hour), time.Minute)
	hist := buildErrorHistory([]tmSeries{errSeries("server", "GET /a", "", "", "", tmPoint{TimeMs: 3_600_000, Value: 1})}, time.UnixMilli(3_000_000), 10*time.Minute)
	applyErrorHistory(groups, &hist)
	for _, acc := range groups {
		if !acc.g.FirstSeenBeyond || acc.g.FirstSeen != 3_000_000 {
			t.Errorf("group already there when the lookback starts: %+v", acc.g)
		}
		markNewErrors(groups, &ErrorDeploy{Version: "v2", At: 3_500_000})
		if acc.g.New {
			t.Error("a group older than the lookback is never new")
		}
	}
}

func TestAttachErrorTrackingExamples(t *testing.T) {
	from := time.UnixMilli(0)
	to := time.UnixMilli(600_000)
	groups := groupErrorSeries([]tmSeries{
		errSeries("internal", "OrderService.get", "OrderNotFoundError", testStack, "v1", tmPoint{TimeMs: 120_000, Value: 5}),
		errSeries("server", "GET /orders/:id", "", "", "v1", tmPoint{TimeMs: 120_000, Value: 5}),
		errSeries("client", "POST", "", "", "v1", tmPoint{TimeMs: 120_000, Value: 2}),
	}, nil, from, to, time.Minute)
	req := tempoSpan{SpanID: "r1", Name: "GET /orders/:id", StartMs: 1000, Duration: 50 * time.Millisecond,
		Attrs: map[string]string{"kind": "server", "status": "error", "http.response.status_code": "500"}}
	exc := tempoSpan{SpanID: "e1", Name: "OrderService.get", StartMs: 1010, Duration: 10 * time.Millisecond,
		Attrs: map[string]string{"kind": "internal", "status": "error", "exception.type": "OrderNotFoundError",
			"exception.stacktrace": testStack, "exception.message": "No order 4711 for customer 12345"}}
	call := tempoSpan{SpanID: "c1", Name: "POST", StartMs: 2000, Duration: time.Millisecond,
		Attrs: map[string]string{"kind": "client", "status": "error", "error.type": "400", "http.response.status_code": "400", "server.address": "pay.example.com"}}
	attachErrorTrackingExamples(groups, []tempoTrace{
		{TraceID: "t1", Spans: []tempoSpan{req, exc}},
		{TraceID: "t2", Spans: []tempoSpan{call}},
	})
	out := finishErrorGroups(groups)
	if len(out) != 2 {
		t.Fatalf("the 500 is explained by the exception inside it and is not listed again: %+v", out)
	}
	for _, g := range out {
		switch g.Kind {
		case "exception":
			if g.TraceID != "t1" || g.SpanID != "e1" || len(g.Endpoints) != 1 || g.Endpoints[0] != "GET /orders/:id" || g.StatusCode != "500" {
				t.Errorf("exception example = %+v", g)
			}
			if g.Message != "No order <num> for customer <num>" {
				t.Errorf("message must be normalized: %q", g.Message)
			}
		case "status":
			if g.Type != "HTTP 400" || g.Peer != "pay.example.com" || g.Where != "POST" || len(g.Endpoints) != 0 {
				t.Errorf("failed call = %+v", g)
			}
		}
	}
}

func TestBuildErrorQueries(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	q := a.buildErrorQueries("shop", "api")
	for _, query := range []string{q.window, q.history, q.versions} {
		by := query[strings.LastIndex(query, "by (")+4:]
		if strings.Count(by, ",") > 4 {
			t.Errorf("more than five group-by attributes: %s", query)
		}
		if strings.Count(query, "{") != strings.Count(query, "}") {
			t.Errorf("unbalanced: %s", query)
		}
	}
	if strings.Contains(q.history, "resource.service.version") || !strings.Contains(q.window, "resource.service.version") {
		t.Error("only the window query groups by version")
	}
	if !strings.HasPrefix(q.examples, `({resource.service.name="api" && resource.service.namespace="shop" && (span:kind=server || span:kind=consumer)} &>> {`) ||
		!strings.Contains(q.examples, ") || {") || !strings.HasSuffix(q.examples, "with (most_recent=true)") {
		t.Errorf("examples = %s", q.examples)
	}
}

func TestServiceErrorsPartialIsNotCached(t *testing.T) {
	if !(ErrorTrackingResponse{Incomplete: []string{"deployments"}}).uncacheable() || (ErrorTrackingResponse{}).uncacheable() {
		t.Error("only partial answers skip the cache")
	}
}

func TestHandleServiceErrorsUnconfigured(t *testing.T) {
	a := &App{}
	req := httptest.NewRequest("GET", "/services/shop/api/errors?tracesUid=evil", nil)
	req.SetPathValue("namespace", "shop")
	req.SetPathValue("service", "api")
	rec := httptest.NewRecorder()
	a.handleServiceErrors(rec, req)
	var resp ErrorTrackingResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Mode != "unavailable" || resp.Groups == nil {
		t.Errorf("resp = %+v (%v)", resp, err)
	}
}

func TestStackType(t *testing.T) {
	if got := stackType(testStack); got != "OrderNotFoundError" {
		t.Errorf("type = %q", got)
	}
	if got := stackType("    at foo (x.js:1:1)"); got != "" {
		t.Errorf("a frame has no type: %q", got)
	}
}

// The 7-day history is as long as Tempo's limit, so metricsRange sends a later start
// (clampTempoRange). A group in every bucket Tempo answers for was there when the history
// starts: first seen reads "or earlier", from the start Tempo was asked for.
func TestErrorHistoryStartsWhereTempoWasAsked(t *testing.T) {
	from := time.Unix(1_765_540_800, 0) // on the 10-minute grid
	histEnd := ceilTime(from, errorHistoryStep)
	histFrom := histEnd.Add(-errorFirstSeenLookback)
	sent := clampTempoRange(histFrom, histEnd, errorHistoryStep)
	if !sent.After(histFrom) {
		t.Fatalf("the lookback is not clamped (%v): the test needs it to be", sent)
	}
	lbl := map[string]string{"kind": "server", "name": "GET /x", "event.exception.type": "TypeError", "event.exception.stacktrace": ""}
	api, _ := fakeTempo(t, func(_ string, start, end time.Time, step time.Duration) []tmSeries {
		// A chronic group: errors in every bucket, stamped at their ends from the start sent on.
		s := tmSeries{Labels: lbl}
		for ts := start; !ts.After(end); ts = ts.Add(step) {
			s.Points = append(s.Points, tmPoint{TimeMs: ts.UnixMilli(), Value: 3})
		}
		return []tmSeries{s}
	})
	h, err := cachedErrorHistory(context.Background(), api, t.Name(), "{status=error}", histFrom, histEnd)
	if err != nil {
		t.Fatal(err)
	}
	if h.From != sent.UnixMilli() {
		t.Errorf("history from %v, want the start Tempo was sent, %v", time.UnixMilli(h.From).UTC(), sent.UTC())
	}
	id, _ := identifyErrorSeries(lbl)
	acc := &errorGroupAcc{g: ErrorTrackingGroup{FirstSeen: from.UnixMilli()}}
	applyErrorHistory(map[string]*errorGroupAcc{id.fp: acc}, h)
	if !acc.g.FirstSeenBeyond || acc.g.FirstSeen != sent.UnixMilli() {
		t.Errorf("chronic group: FirstSeenBeyond=%v FirstSeen=%v, want true at %v",
			acc.g.FirstSeenBeyond, time.UnixMilli(acc.g.FirstSeen).UTC(), sent.UTC())
	}
}

// "N errors in M groups" counts every group in the window, not only the errorGroupsMax listed;
// a failed-request group explained by an exception's group counts neither.
func TestErrorTotalsCountEveryGroup(t *testing.T) {
	groups := map[string]*errorGroupAcc{}
	for i := 0; i < errorGroupsMax+30; i++ {
		fp := fmt.Sprintf("g%03d", i)
		groups[fp] = &errorGroupAcc{g: ErrorTrackingGroup{Fingerprint: fp, Count: 2}, versions: map[string]int64{},
			whereCount: map[string]float64{}, endpoints: map[string]int{}, codes: map[string]int{}}
	}
	groups["explained"] = &errorGroupAcc{g: ErrorTrackingGroup{Fingerprint: "explained", Count: 500}, explained: 3,
		versions: map[string]int64{}, whereCount: map[string]float64{}, endpoints: map[string]int{}, codes: map[string]int{}}
	if listed := finishErrorGroups(groups); len(listed) >= errorGroupsMax+30 {
		t.Fatalf("listed %d groups: the list is capped", len(listed))
	}
	total, count := errorTotals(groups)
	if total != 2*float64(errorGroupsMax+30) || count != errorGroupsMax+30 {
		t.Errorf("totals = %v errors in %d groups, want %d in %d", total, count, 2*(errorGroupsMax+30), errorGroupsMax+30)
	}
}
