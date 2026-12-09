package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// timelineEnd is the end of an overview timeline's last bucket (what the page sends as `to`).
func timelineEnd(tl *SpanMetricsTimeline) time.Time {
	last := len(tl.Times) - 1
	return time.UnixMilli(tl.Times[last] + int64(tl.Seconds[last]*1000))
}

func TestLastWeekLinesUpWithTheOverview(t *testing.T) {
	to := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	from := to.Add(-time.Hour)
	// The model's series run for weeks, so last week is covered. The short window's last-week
	// read asks for every request by status and every latency bucket (lastWeekBatch).
	model := serviceModel(from.Add(-30 * 24 * time.Hour).Unix())
	model[fakeCalls+"|status_code"] = []fakeSeries{
		{fakeLabels("status_code", "STATUS_CODE_UNSET"), steady(2.9, 0, 0)},
		{fakeLabels("status_code", "STATUS_CODE_ERROR"), steady(0.1, 0, 0)},
	}
	model[fakeLatency+"|le"] = latencyModel(map[string]string{}, 3, 0, 0,
		[]string{"0.002", "0.004", "0.008", "0.016", "+Inf"}, []float64{0.2, 0.5, 0.9, 0.99, 1})
	srv, recorded := fakeSpanMetricsStore(t, model, nil, 0)
	a, src := anchoredApp(t, srv.URL)
	overview := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)
	if overview.Timeline == nil || overview.MetricsStepMs != time.Minute.Milliseconds() {
		t.Fatalf("overview = %+v", overview)
	}
	before := len(recorded())

	step := time.Duration(overview.MetricsStepMs) * time.Millisecond
	lw := a.lastWeekTimeline(context.Background(), src.prom, anchoredCaps(), detailTarget{service: "api"}, true, from, timelineEnd(overview.Timeline), step, log.DefaultLogger)

	if lw.Failed || lw.Coverage != 1 {
		t.Fatalf("last week = %+v", lw)
	}
	// Bucket for bucket with this week's timeline.
	if len(lw.Times) != len(overview.Timeline.Times) {
		t.Fatalf("%d buckets, the overview has %d", len(lw.Times), len(overview.Timeline.Times))
	}
	for i, ts := range lw.Times {
		if ts != overview.Timeline.Times[i] {
			t.Fatalf("bucket %d at %d, the overview's at %d", i, ts, overview.Timeline.Times[i])
		}
		// Every request (3 a second, 0.1 of them failed) and a p95.
		if lw.Requests[i] == nil || !near(*lw.Requests[i], 3, 1e-9) || !near(*lw.Errors[i], 0.1, 1e-9) || lw.P95[i] == nil || *lw.P95[i] <= 0 {
			t.Errorf("bucket %d: requests %v errors %v p95 %v", i, lw.Requests[i], lw.Errors[i], lw.P95[i])
		}
	}
	// A short window reads only the totals and the latency buckets, anchored, a week back.
	calls := recorded()[before:]
	if len(calls) == 0 {
		t.Fatal("no last-week requests")
	}
	for _, c := range calls {
		if !strings.Contains(c.query, "] anchored") || strings.Contains(c.query, "span_name") {
			t.Errorf("last-week query: %s", c.query)
		}
		if strings.HasSuffix(c.path, "/query_range") && (c.end > to.Add(-weekOffset).Unix() || c.start < from.Add(-weekOffset).Unix() || c.step != 60) {
			t.Errorf("range %d..%d step %d, want last week's hour", c.start, c.end, c.step)
		}
	}
}

func TestLastWeekCoverageAndGaps(t *testing.T) {
	a := testApp()
	from := time.Unix(1_800_000_000, 0).Truncate(time.Hour)
	plan := planSteps(from.Add(-weekOffset), from.Add(-weekOffset).Add(10*time.Minute), time.Minute)
	minute := func(i int, v float64) smPoint {
		// Minute i (from 1) is bucket i-1, which starts a step before plan.first.
		s := plan.first.Add(time.Duration(i-2) * time.Minute).UnixMilli()
		return smPoint{startMs: s, endMs: s + 60_000, value: v}
	}
	// Span metrics start at the 4th minute; the 6th has no requests.
	calls := smSeries{labels: map[string]string{"status_code": "STATUS_CODE_UNSET"}}
	for _, i := range []int{4, 5, 7, 8, 9, 10} {
		calls.points = append(calls.points, minute(i, 60))
	}
	lw := a.assembleLastWeek(spanMetricsData{"smCalls": {calls}}, plan, "s")
	if len(lw.Times) != 10 || lw.Times[0] != plan.first.Add(-time.Minute+weekOffset).UnixMilli() {
		t.Fatalf("times = %v", lw.Times)
	}
	if lw.Requests[2] != nil || lw.Requests[3] == nil || *lw.Requests[3] != 1 || lw.Requests[5] == nil || *lw.Requests[5] != 0 {
		t.Errorf("requests = %v", lw.Requests)
	}
	if !near(lw.Coverage, 0.6, 1e-9) {
		t.Errorf("coverage = %v", lw.Coverage)
	}
}

func TestLastWeekSharesTheChangeFlagsAnswerOnLongWindows(t *testing.T) {
	to := time.Now().Truncate(time.Hour).Add(-17*time.Minute - 23*time.Second)
	from := to.Add(-7 * 24 * time.Hour)
	srv, recorded := fakeSpanMetricsStore(t, serviceModel(from.Add(-30*24*time.Hour).Unix()), nil, 0)
	a, src := anchoredApp(t, srv.URL)
	overview := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)
	a.serviceChanges(context.Background(), changeSources{prom: srcProm(src), caps: anchoredCaps()}, "", "api", "", from, to)
	before := len(recorded())
	step := time.Duration(overview.MetricsStepMs) * time.Millisecond
	lw := a.lastWeekTimeline(context.Background(), src.prom, anchoredCaps(), detailTarget{service: "api"}, true, from, timelineEnd(overview.Timeline), step, log.DefaultLogger)
	if lw.Failed || len(lw.Times) != len(overview.Timeline.Times) {
		t.Fatalf("last week = %+v", lw)
	}
	if n := len(recorded()) - before; n != 0 {
		t.Errorf("%d new requests: the change flags already read last week's requests batch", n)
	}
}

func TestLastWeekHandlerRefusesOddSteps(t *testing.T) {
	a := newTestApp(t, "http://127.0.0.1:1", anchoredCaps())
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	for _, q := range []string{"from=0&to=3600&step=90", "from=3600&to=0&step=60", "from=0&to=864000&step=60"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/services/shop/api/last-week?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
}
