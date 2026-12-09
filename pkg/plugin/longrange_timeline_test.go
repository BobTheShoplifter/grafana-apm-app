package plugin

import (
	"context"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func TestSpanMetricsTimeline(t *testing.T) {
	to := time.Now().Truncate(time.Hour).Add(-17*time.Minute - 23*time.Second)
	from := to.Add(-12 * time.Hour)
	labelsSince := from.Add(5*time.Hour + 30*time.Minute).Unix()
	srv, _ := fakeSpanMetricsStore(t, serviceModel(labelsSince), nil, 0)
	a, src := longRangeApp(t, srv.URL)
	resp := a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)

	tl := resp.Timeline
	if tl == nil {
		t.Fatal("no timeline")
	}
	// A head part, 11 whole hours and a tail part.
	if len(tl.Times) != 13 || tl.Times[0] != from.UnixMilli() || tl.Times[1] != from.Truncate(time.Hour).Add(time.Hour).UnixMilli() {
		t.Fatalf("times = %v", tl.Times)
	}
	approx(t, "head seconds", tl.Seconds[0], float64(17*60+23))
	approx(t, "hour seconds", tl.Seconds[5], 3600)
	for i := range tl.Times {
		// Rates, so the short parts at the ends read like the whole hours.
		approx(t, "requests/s", tl.Requests[i], 2.9)
		approx(t, "errors/s", tl.Errors[i], 0.1)
	}
	// Per hour, a third of the requests in each of (2,4], (4,8] and (8,16].
	n := 3 * 3600.0
	p50 := 4 * math.Pow(2, (math.Ceil(50*n/100)-3600)/3600)
	if tl.Latency[0].Name != "0.5" || !near(*tl.Latency[0].Values[5], p50, 1e-9) || len(tl.Latency) != 5 {
		t.Errorf("latency = %+v", tl.Latency)
	}

	// The status code chart starts when span metrics carry it, like the table.
	if len(tl.ErrorsByStatus) != 1 || tl.ErrorsByStatus[0].Name != "500" {
		t.Fatalf("errors by status = %+v", tl.ErrorsByStatus)
	}
	if v := tl.ErrorsByStatus[0].Values; *v[1] != 0 || !near(*v[len(v)-2], 0.1, 1e-9) {
		t.Errorf("500s per second = %v", deref(v))
	}
	if len(tl.VersionRequests) != 1 || tl.VersionRequests[0].Name != "2.0.0" || *tl.VersionRequests[0].Values[1] != 0 ||
		!near(*tl.VersionRequests[0].Values[len(tl.Times)-2], 3, 1e-9) {
		t.Errorf("version requests = %+v", tl.VersionRequests)
	}
	if len(tl.VersionP95) != 1 || tl.VersionP95[0].Values[1] != nil || tl.VersionP95[0].Values[len(tl.Times)-2] == nil {
		t.Errorf("version p95 = %+v", tl.VersionP95)
	}

	// Call time in seconds per bucket, by peer, busiest first.
	if len(tl.CallTime) != 2 || tl.CallTime[0].Name != "mysql · db1" || !near(*tl.CallTime[0].Values[5], 0.004*3600, 1e-9) {
		t.Errorf("call time = %+v", tl.CallTime)
	}
	// The endpoints the table ranks first.
	if len(tl.TopRequests) != 2 || tl.TopRequests[0].Name != "GET /a" || tl.TopRequests[1].Name != "consume q (consumer)" {
		t.Errorf("top requests = %+v", tl.TopRequests)
	}
	if len(tl.TopP95) != 2 || len(tl.TopErrors) != 1 || tl.TopErrors[0].Name != "GET /a" {
		t.Errorf("top p95 %+v, top errors %+v", tl.TopP95, tl.TopErrors)
	}

	// The window's latency distribution, every request in a bucket.
	d := resp.Latency
	secs := to.Sub(from).Seconds()
	if d == nil || len(d.Buckets) != 3 || d.Buckets[0].LeMs != 4 || d.Buckets[2].LeMs != 16 || d.Overflow != 0 {
		t.Fatalf("distribution = %+v", d)
	}
	approx(t, "distribution total", d.Total, 3*secs)
	approx(t, "distribution p50", d.P50Ms, resp.Summary.P50Ms)
}

func deref(v []*float64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		if x != nil {
			out[i] = *x
		} else {
			out[i] = math.NaN()
		}
	}
	return out
}

func TestLatencyDistributionOverflow(t *testing.T) {
	h := histogram{}
	for le, c := range map[string]float64{"0.002": 0, "0.004": 0, "0.008": 6, "2.05": 6, "4.1": 8, "+Inf": 10} {
		h.add(le, c)
	}
	d := h.distribution("s")
	if len(d.Buckets) == 0 || d.Buckets[0].LeMs != 8 || d.Buckets[len(d.Buckets)-1].LeMs != 4100 {
		t.Errorf("buckets = %+v", d.Buckets)
	}
	if d.Total != 10 || d.Overflow != 2 || d.OverflowMs != 4100 {
		t.Errorf("total %v overflow %v over %v", d.Total, d.Overflow, d.OverflowMs)
	}
}

func TestSpanMetricAnswersAreSharedAcrossHandlers(t *testing.T) {
	to := time.Now().Truncate(time.Hour).Add(-17*time.Minute - 23*time.Second)
	from := to.Add(-7 * 24 * time.Hour)
	srv, recorded := fakeSpanMetricsStore(t, serviceModel(from.Unix()), nil, 0)
	a, src := longRangeApp(t, srv.URL)
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.detail(context.Background(), src, detailTarget{service: "api"}, detailScope{service: true}, from, to, log.DefaultLogger)
		}()
	}
	wg.Wait()
	if n := len(recorded()); n != 8 {
		t.Errorf("%d requests for three identical overviews, want the one overview's 8", n)
	}

	// The change flags of the same page read this week's requests from the same answers: only
	// last week's are new.
	before := len(recorded())
	changes := a.serviceChanges(context.Background(), changeSources{prom: srcProm(src), caps: longRangeCaps()}, "", "api", "", from, to)
	if n := len(recorded()) - before; n != 2 {
		t.Errorf("change flags sent %d requests, want 2 (last week's range and parts)", n)
	}
	if !changes.LastWeekChecked || changes.LastWeekPartial {
		t.Errorf("changes = %+v", changes)
	}
}

func TestLongWindowChangeFlagsNeedLastWeekCovered(t *testing.T) {
	to := time.Now().Truncate(time.Hour).Add(-20 * time.Minute)
	from := to.Add(-7 * 24 * time.Hour)
	// Span metrics start near the end of last week's window: 951k requests this week against a
	// sliver of last week would read as a 17x spike.
	since := to.Add(-weekOffset).Add(-12 * time.Hour).Unix()
	model := map[string][]fakeSeries{
		fakeCalls + "|span_name, span_kind, status_code": {
			{fakeLabels("span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"), steady(2, since, 0)},
		},
	}
	srv, _ := fakeSpanMetricsStore(t, model, nil, 0)
	a, src := longRangeApp(t, srv.URL)
	resp := a.serviceChanges(context.Background(), changeSources{prom: srcProm(src), caps: longRangeCaps()}, "", "api", "", from, to)
	if !resp.LastWeekPartial || resp.LastWeekCoverage > 0.2 || resp.LastWeekChecked {
		t.Fatalf("partial %v coverage %v checked %v", resp.LastWeekPartial, resp.LastWeekCoverage, resp.LastWeekChecked)
	}
	for _, f := range resp.Flags {
		if f.Baseline == "last_week" {
			t.Errorf("flag against a partly covered week: %+v", f)
		}
	}
	if len(resp.Incomplete) != 0 {
		t.Errorf("incomplete = %v", resp.Incomplete)
	}

	// Covered in both weeks, the same jump is flagged.
	model[fakeCalls+"|span_name, span_kind, status_code"] = []fakeSeries{
		{fakeLabels("span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"), steady(0.1, 0, from.Unix())},
		{fakeLabels("span_name", "GET /a", "span_kind", "SPAN_KIND_SERVER", "status_code", "STATUS_CODE_UNSET"), steady(2, from.Unix(), 0)},
	}
	srv2, _ := fakeSpanMetricsStore(t, model, nil, 0)
	a2, src2 := longRangeApp(t, srv2.URL)
	resp = a2.serviceChanges(context.Background(), changeSources{prom: srcProm(src2), caps: longRangeCaps()}, "", "api", "", from, to)
	if resp.LastWeekPartial || !resp.LastWeekChecked || len(resp.Flags) == 0 || !strings.HasPrefix(resp.Flags[0].Title, "Requests up 20") {
		t.Errorf("covered weeks: partial %v checked %v flags %+v", resp.LastWeekPartial, resp.LastWeekChecked, flagTitles(resp.Flags))
	}
}

func TestDeploysFromSpanMetricVersions(t *testing.T) {
	a := testApp()
	h := time.Hour.Milliseconds()
	pts := func(from, to int64) []smPoint {
		var out []smPoint
		for s := from; s < to; s += h {
			out = append(out, smPoint{startMs: s, endMs: s + h, value: 100})
		}
		return out
	}
	// No version until hour 10 (span metrics did not carry it), 1.0 from then, 2.0 from hour 20.
	series := []smSeries{
		{labels: map[string]string{"status_code": "STATUS_CODE_UNSET"}, points: pts(0, 10*h)},
		{labels: map[string]string{"service_version": "1.0", "status_code": "STATUS_CODE_UNSET"}, points: pts(10*h, 21*h)},
		{labels: map[string]string{"service_version": "2.0", "status_code": "STATUS_CODE_UNSET"}, points: pts(20*h, 30*h)},
	}
	deploys := deploysFromPresences(a.presencesFromSeries(series), time.Hour)
	// The version appearing with the label is not a deploy; 2.0 is.
	if len(deploys) != 1 || deploys[0].Version != "2.0" || deploys[0].At != 20*h || deploys[0].Previous != "1.0" {
		t.Errorf("deploys = %+v", deploys)
	}
}

func TestLongWindowTrafficShape(t *testing.T) {
	// A minute ago: span metrics stop spanMetricsLag before now (TestSpanMetricsEnd).
	to := time.Now().Add(-time.Minute).Truncate(time.Second)
	from := to.Add(-7 * 24 * time.Hour)
	srv, _ := fakeSpanMetricsStore(t, serviceModel(from.Unix()), nil, 0)
	a, src := longRangeApp(t, srv.URL)
	var mu sync.Mutex
	var windows [][2]time.Time
	tempo, _ := fakeTempo(t, func(_ string, start, end time.Time, _ time.Duration) []tmSeries {
		mu.Lock()
		windows = append(windows, [2]time.Time{start, end})
		mu.Unlock()
		return nil
	})
	resp := a.queryTrafficShape(context.Background(), tempo, src.prom, longRangeCaps(), trafficScope{service: "api"}, from, to, log.DefaultLogger)
	if resp.PodsFrom != to.Add(-24*time.Hour).UnixMilli() || resp.PodsTo != to.UnixMilli() {
		t.Errorf("pods over %d..%d", resp.PodsFrom, resp.PodsTo)
	}
	for _, w := range windows {
		if !w[0].Equal(to.Add(-24*time.Hour)) || !w[1].Equal(to) {
			t.Errorf("Tempo asked for %v..%v, want the last day", w[0], w[1])
		}
	}
	if resp.Latency.Total != 0 {
		t.Error("the pods' day is not the window's latency distribution")
	}
	w := resp.Week
	if w == nil || w.Source != "span metrics" || w.Failed {
		t.Fatalf("week = %+v", w)
	}
	approx(t, "this week's requests", w.ThisWeek.Requests, 3*to.Sub(from).Seconds())
	if w.ThisWeek.Coverage != 1 || w.LastWeek.Coverage != 1 || w.Partial {
		t.Errorf("week = %+v", w)
	}
	if !weekCoveragePartial(1, 0.08) || weekCoveragePartial(0.5, 0) || weekCoveragePartial(1, 0.9) {
		t.Error("partial rule")
	}
}

func srcProm(s detailSources) *queries.PrometheusClient {
	return s.prom.(*queries.PrometheusClient)
}

func TestClampTempoRange(t *testing.T) {
	to := time.Date(2026, 12, 8, 10, 17, 23, 0, time.UTC)
	for _, step := range []time.Duration{time.Minute, 30 * time.Minute, 35 * time.Minute, time.Hour} {
		from := clampTempoRange(to.Add(-tracesReach), to, step)
		// Tempo widens the range to whole steps (start down, end up) and then checks it.
		s := int64(step)
		start, end := from.UnixNano()/s*s, (to.UnixNano()+s-1)/s*s
		if time.Duration(end-start) > tempoMaxRange || from.UnixNano()%s != 0 {
			t.Errorf("step %v: from %v gives %v of range", step, from, time.Duration(end-start))
		}
	}
	if from := to.Add(-24 * time.Hour); !clampTempoRange(from, to, 30*time.Minute).Equal(from) {
		t.Error("a range inside the limit is left alone")
	}

	// What reaches Tempo: seven days of versions in 30-minute buckets, as the deployment
	// comparison asks for them.
	var got [][2]time.Time
	api, _ := fakeTempo(t, func(_ string, start, end time.Time, _ time.Duration) []tmSeries {
		got = append(got, [2]time.Time{start, end})
		return nil
	})
	if _, err := versionTimeline(context.Background(), api, testApp().serviceSelectors("", "api"), to.Add(-tracesReach), to, 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0][1].Sub(got[0][0]) >= tempoMaxRange-time.Hour+time.Minute {
		t.Errorf("Tempo was asked for %v", got)
	}
}

func TestDeployFirstSeenFromSpanMetrics(t *testing.T) {
	now := time.Now().Truncate(time.Hour).Add(-10 * time.Minute)
	labelStart := now.Add(-5 * 24 * time.Hour).Unix()
	deploy := now.Add(-30*time.Hour - 20*time.Minute).Unix()
	model := map[string][]fakeSeries{
		fakeCalls + "|service_version, status_code": {
			{fakeLabels("service_version", "1.0.0", "status_code", "STATUS_CODE_UNSET"), steady(1, labelStart, deploy)},
			{fakeLabels("service_version", "1.1.0", "status_code", "STATUS_CODE_UNSET"), steady(1, deploy, 0)},
		},
	}
	srv, _ := fakeSpanMetricsStore(t, model, nil, 0)
	_, dsrc := longRangeApp(t, srv.URL)
	var tempoAsked int
	tempo, _ := fakeTempo(t, func(string, time.Time, time.Time, time.Duration) []tmSeries {
		tempoAsked++
		return nil
	})
	a := testApp()
	src := changeSources{prom: srcProm(dsrc), caps: longRangeCaps(), tempo: tempo}

	ps, step, err := a.versionFirstSeen(context.Background(), src, "", "api", "", "1.1.0", now)
	if err != nil || step != time.Hour || tempoAsked != 0 {
		t.Fatalf("step %v, Tempo asked %d times, err %v", step, tempoAsked, err)
	}
	var first int64
	for _, p := range ps {
		if p.Version == "1.1.0" {
			first = p.FirstMs
		}
	}
	if want := time.Unix(deploy, 0).Truncate(time.Hour).UnixMilli(); first != want {
		t.Errorf("first seen %d, want the hour %d", first, want)
	}

	// 1.0.0 was running when span metrics started carrying the version: the traces decide.
	if _, step, _ = a.versionFirstSeen(context.Background(), src, "", "api", "", "1.0.0", now); step != compareCoarseStep || tempoAsked != 1 {
		t.Errorf("older version: step %v, Tempo asked %d times", step, tempoAsked)
	}
}
