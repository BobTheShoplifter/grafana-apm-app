package plugin

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The traffic shape of a service, or of one endpoint: how its requests spread over pods (to
// spot one bad pod), how their durations are distributed, and how the window compares with the
// same window a week earlier.
//
// Pods and the distribution count every request span in the window (TraceQL metrics), so their
// totals and p50/p95/p99 are the same numbers the summary shows: Tempo's quantile_over_time is
// computed from the same power-of-two histogram (log2Quantile), and both are instant queries
// over exactly the window (trafficQueries). The week comparison reads span metrics
// for BOTH weeks: TraceQL metrics reach back at most 7 days, and span metrics percentiles come
// from coarser buckets, so a mix of the two would show a difference that is only the method.

const (
	podAttr     = "resource.k8s.pod.name"
	versionAttr = "resource.service.version"
	// statusAttr splits the pods' histogram by span status: its "error" part are the errors.
	statusAttr = "status"

	maxTrafficPods = 100

	// A pod is judged only with this many requests, and against others that have as many:
	// below it, a p95 rests on a handful of spans.
	outlierMinRequests = 100
	// Slow: p95 at least this many times the other pods' median p95, and this much more.
	outlierLatencyRatio     = 2.0
	outlierLatencyMinDiffMs = 10.0
	// Erroring: at least this many errors, an error rate at least this many times the other
	// pods' and this many percentage points above it, and unlikely to be chance (two-proportion
	// z-score).
	outlierMinErrors       = 5
	outlierErrorRatio      = 2.0
	outlierErrorMinDiffPct = 1.0
	outlierErrorZ          = 3.0

	// weekLabel tells this week's series from last week's in one PromQL answer.
	weekLabel = "apm_week"
	// weekSlices is how many slices the request counts come in, to see how much of each
	// week's window has data; weekCoverageGap is how much less of last week's may be covered
	// when this week's is at least weekCoverageJudged.
	weekSlices         = 12
	weekCoverageGap    = 0.2
	weekCoverageJudged = 0.75
)

// TrafficPod is one pod's requests in the window.
type TrafficPod struct {
	Pod     string `json:"pod"`
	Version string `json:"version,omitempty"`
	// Requests and Errors count every request span of the pod in the window.
	Requests float64 `json:"requests"`
	Errors   float64 `json:"errors"`
	// Rate is requests per second while the pod served requests (its first to last bucket),
	// so a pod that started or stopped inside the window is not shown as idle.
	Rate      float64 `json:"rate"`
	ErrorRate float64 `json:"errorRate"`
	P50Ms     float64 `json:"p50Ms"`
	P95Ms     float64 `json:"p95Ms"`
	P99Ms     float64 `json:"p99Ms"`
	FirstSeen int64   `json:"firstSeen,omitempty"`
	LastSeen  int64   `json:"lastSeen,omitempty"`
	// Active is true for pods that served requests at the end of the window.
	Active bool `json:"active"`
	// Buckets are the pod's requests per bucket over the window, for a sparkline.
	Buckets []float64 `json:"buckets,omitempty"`
	// Outliers names how the pod stands out from the others ("latency", "errors"); Why says
	// it in words, one entry per outlier.
	Outliers []string `json:"outliers,omitempty"`
	Why      []string `json:"why,omitempty"`
}

// LatencyBucket is one bar of the latency distribution: the requests that took more than the
// previous bucket's LeMs and at most this one's. Tempo's buckets are powers of two.
type LatencyBucket struct {
	LeMs  float64 `json:"leMs"`
	Count float64 `json:"count"`
}

// LatencyDistribution is how long every request in the window took.
type LatencyDistribution struct {
	Buckets []LatencyBucket `json:"buckets"`
	Total   float64         `json:"total"`
	P50Ms   float64         `json:"p50Ms"`
	P95Ms   float64         `json:"p95Ms"`
	P99Ms   float64         `json:"p99Ms"`
	// Overflow counts the requests slower than OverflowMs, the highest bucket of a span-metric
	// histogram.
	Overflow   float64 `json:"overflow,omitempty"`
	OverflowMs float64 `json:"overflowMs,omitempty"`
}

// WeekNumbers are one week's requests over the window, from span metrics.
type WeekNumbers struct {
	// Coverage is the share (0..1) of the window's slices that have span metrics at all.
	Coverage  float64 `json:"coverage"`
	Requests  float64 `json:"requests"`
	Errors    float64 `json:"errors"`
	Rate      float64 `json:"rate"`
	ErrorRate float64 `json:"errorRate"`
	P50Ms     float64 `json:"p50Ms"`
	P95Ms     float64 `json:"p95Ms"`
	P99Ms     float64 `json:"p99Ms"`
}

// WeekOverWeek compares the window with the same window 7 days earlier. Both sides come from
// span metrics, so they are measured the same way (the summary's exact numbers come from Tempo,
// which has no week-old data of that kind).
type WeekOverWeek struct {
	Source   string      `json:"source"`
	ThisWeek WeekNumbers `json:"thisWeek"`
	LastWeek WeekNumbers `json:"lastWeek"`
	// Partial is true when span metrics cover clearly less of last week's window than of this
	// one (they started, or stopped, inside it): the totals do not compare.
	Partial bool `json:"partial,omitempty"`
	// Failed is true when the metrics store did not answer; the numbers are then unknown.
	Failed bool   `json:"failed,omitempty"`
	Note   string `json:"note,omitempty"`
}

// TrafficShapeResponse is the /traffic-shape payload.
type TrafficShapeResponse struct {
	// Mode is "traceql" when Tempo answered, else "unavailable".
	Mode string `json:"mode"`
	Note string `json:"note,omitempty"`
	// PodAttribute is the resource attribute the pods are told apart by.
	PodAttribute string              `json:"podAttribute"`
	Pods         []TrafficPod        `json:"pods"`
	Latency      LatencyDistribution `json:"latency"`
	// Week is absent when span metrics are not available.
	Week *WeekOverWeek `json:"week,omitempty"`
	// Incomplete names the parts whose queries did not answer.
	Incomplete []string `json:"incomplete,omitempty"`
	BucketMs   int64    `json:"bucketMs"`
	// PodsFrom and PodsTo (unix ms) are set when the pods cover only part of a long window
	// (its last 24 hours of traces). The latency distribution of a long window is then left
	// out: the service overview has it from span metrics.
	PodsFrom int64 `json:"podsFrom,omitempty"`
	PodsTo   int64 `json:"podsTo,omitempty"`
}

// uncacheable keeps a partial answer out of the response cache.
func (r TrafficShapeResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

func emptyTrafficShape(note string) TrafficShapeResponse {
	return TrafficShapeResponse{
		Mode: "unavailable", Note: note, PodAttribute: podAttr, Pods: []TrafficPod{},
		Latency: LatencyDistribution{Buckets: []LatencyBucket{}},
	}
}

// trafficScope is what the traffic shape is about: every request of a service (endpoint empty)
// or one endpoint.
type trafficScope struct {
	namespace, service string
	endpoint, kind     string
	env                string
}

func (a *App) trafficSelectors(s trafficScope) endpointSelectors {
	if s.endpoint == "" {
		return a.serviceSelectors(s.namespace, s.service)
	}
	return a.endpointSelectors(s.namespace, s.service, s.endpoint, s.kind)
}

// handleTrafficShape serves
// GET /services/{namespace}/{service}/traffic-shape?from=&to=&tracesUid=[&name=&kind=][&environment=]
// Without name it covers every request of the service, with name one endpoint.
func (a *App) handleTrafficShape(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	scope := trafficScope{namespace: namespace, service: service, env: parseEnvironment(req)}
	if req.URL.Query().Get("name") != "" {
		name, kind, ok := parseEndpointParams(req)
		if !ok {
			http.Error(w, `{"error":"name is too long"}`, http.StatusBadRequest)
			return
		}
		scope.endpoint, scope.kind = name, kind
	}
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, emptyTrafficShape("traces datasource not configured"))
		return
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("trafficshape", orgID, roundedUnix(from), roundedUnix(to), namespace, service, scope.endpoint, scope.kind, scope.env, tracesUID)
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying traffic shape failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "traffic-shape", "service", service)
		api := a.newTempoAPI(ctx, headers, tracesUID)
		if api == nil {
			return emptyTrafficShape("traces datasource not configured"), nil
		}
		// The overview's response cap: the week comparison shares its span-metric answers.
		var prom promQuerier
		if c := a.prom(ctx); c != nil {
			prom = c.WithMaxResponseBytes(spanMetricsMaxResponse)
		}
		return a.queryTrafficShape(ctx, api, prom, a.cachedOrDetectCapabilities(ctx), scope, from, to, logger), nil
	})
}

// promQuerier is the part of the metrics store client the week comparison uses.
type promQuerier interface {
	InstantQuery(ctx context.Context, query string, t time.Time) ([]queries.PromResult, error)
	RangeQuery(ctx context.Context, query string, start, end time.Time, step time.Duration) ([]queries.PromResult, error)
}

// queryTrafficShape runs the pod and distribution queries on Tempo and, next to them, the week
// comparison on span metrics (when there is a metrics store, prom non-nil).
//
// Over a long window (longrange.go) the pods cover its last 24 hours of traces only (span
// metrics do not know the pod), the latency distribution is left to the overview, and the week
// comparison reads the overview's shared span-metric answers.
func (a *App) queryTrafficShape(ctx context.Context, api *tempoAPI, prom promQuerier, caps queries.Capabilities, scope trafficScope, from, to time.Time, logger log.Logger) TrafficShapeResponse {
	t := detailTarget{namespace: scope.namespace, service: scope.service, env: scope.env, endpoint: scope.endpoint, kind: scope.kind}
	long := isLongRange(from, to) && prom != nil && spanMetricsDetected(caps) && spanMetricTarget(t)
	// The week comparison reads the overview's span-metric plan whenever the page does (its
	// answers are shared with the overview and the change flags), not only over long windows.
	weeksFromPlan := long || (prom != nil && spanMetricTarget(t) && spanMetricsWindow(caps, from, to))
	var week *WeekOverWeek
	var wg sync.WaitGroup
	if prom != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if weeksFromPlan {
				week = a.longWeekOverWeek(ctx, prom, caps, scope, from, to, logger)
				return
			}
			week = a.weekOverWeek(ctx, prom, caps, scope, from, to, logger)
		}()
	}
	podsFrom, podsTo, narrowed, ok := narrowTraceList(from, to, time.Now())
	var resp TrafficShapeResponse
	if ok {
		step := metricsStep(podsFrom, podsTo)
		qs := trafficQueries(a.trafficSelectors(scope))
		res := runEndpointQueries(ctx, api, qs, podsFrom, podsTo, step, logger)
		if len(res.failed) == len(qs) {
			resp = emptyTrafficShape("Tempo did not answer the TraceQL metrics queries")
			// Named, so the failure is not kept in the response cache.
			for _, key := range res.failed {
				resp.Incomplete = append(resp.Incomplete, trafficSections[key])
			}
		} else {
			resp = assembleTrafficShape(res.series, res.failed, podsFrom, podsTo, step)
		}
	} else {
		resp = emptyTrafficShape("No traces are kept this far back.")
	}
	wg.Wait()
	if narrowed {
		resp.PodsFrom, resp.PodsTo = podsFrom.UnixMilli(), podsTo.UnixMilli()
		if long {
			// The pods' 24 hours are not the window's latency: the overview has that.
			resp.Latency = LatencyDistribution{Buckets: []LatencyBucket{}}
		}
	}
	resp.Week = week
	if week != nil && week.Failed {
		resp.Incomplete = append(resp.Incomplete, "last week")
	}
	return resp
}

// trafficQueries reads every request span of the window twice. An instant histogram per pod,
// version and status gives each pod's histogram (the buckets Tempo's own quantiles use), its
// requests and errors (status error), and summed over the pods the distribution: the window's
// own counts, like the summary's. A range count per pod and version gives each pod's requests
// per step (its version, first and last request and sparkline). A pod runs one version, so the
// version adds no series.
//
// The counts are not summed from the range answer: Tempo answers it in whole steps on its own
// grid, from the step at or before the window's start to the first one at or after its end,
// and the sample at T counts (T-step, T]. Summed, it counts the step before the window and the
// rest of the window's last step too (808 requests against the summary's 792 over a 49-minute
// window).
func trafficQueries(s endpointSelectors) []endpointQuery {
	r := "{" + s.ep + "}"
	return []endpointQuery{
		{key: "podHist", query: r + " | histogram_over_time(span:duration) by (" + podAttr + ", " + versionAttr + ", " + statusAttr + ")", instant: true},
		{key: "podSteps", query: r + " | count_over_time() by (" + podAttr + ", " + versionAttr + ")"},
	}
}

// trafficSections names the part of the answer each query feeds.
var trafficSections = map[string]string{
	"podHist":  "pods and latency distribution",
	"podSteps": "pods over time",
}

// assembleTrafficShape turns the query results into the payload. Pure, for tests.
func assembleTrafficShape(r map[string][]tmSeries, failed []string, from, to time.Time, step time.Duration) TrafficShapeResponse {
	resp := emptyTrafficShape("")
	resp.Mode = "traceql"
	resp.BucketMs = step.Milliseconds()
	for _, key := range failed {
		if section, ok := trafficSections[key]; ok {
			resp.Incomplete = append(resp.Incomplete, section)
		}
	}
	sort.Strings(resp.Incomplete)
	if len(resp.Incomplete) > 0 {
		resp.Note = "Tempo did not answer for: " + strings.Join(resp.Incomplete, ", ")
	}

	// Histogram buckets per pod and for all pods together and errors per pod, from the window's
	// histogram; requests per pod and version per step from the range count.
	hists, errsBy := podHistograms(r["podHist"])
	perPod := map[string][]LatencyBucket{}
	all := map[float64]float64{}
	for pod, h := range hists {
		for ms, v := range h {
			perPod[pod] = append(perPod[pod], LatencyBucket{LeMs: ms, Count: v})
			all[ms] += v
		}
	}
	resp.Latency = latencyDistribution(all)
	seen := podLifetimes(windowPoints(r["podSteps"], from, to, step))
	secs := to.Sub(from).Seconds()
	if secs <= 0 {
		secs = 1
	}

	pods := make([]TrafficPod, 0, len(perPod))
	for pod, buckets := range perPod {
		sortBuckets(buckets)
		p := TrafficPod{Pod: pod, Requests: sumBuckets(buckets), Errors: errsBy[pod]}
		if p.Requests <= 0 {
			continue
		}
		p.ErrorRate = pct(p.Errors, p.Requests)
		p.P50Ms = log2Quantile(0.5, buckets)
		p.P95Ms = log2Quantile(0.95, buckets)
		p.P99Ms = log2Quantile(0.99, buckets)
		active := secs
		if life, ok := seen.pods[pod]; ok && life.total > 0 {
			p.Version, p.FirstSeen, p.LastSeen, p.Buckets = life.version, life.first, life.last, life.buckets
			p.Active = life.last >= seen.lastBucket-step.Milliseconds()
			// From the start of its first bucket to the end of its last, within the window.
			active = math.Min(secs, float64(life.last-life.first)/1000+step.Seconds())
		}
		p.Rate = p.Requests / math.Max(active, 1)
		pods = append(pods, p)
	}
	markPodOutliers(pods)
	sort.Slice(pods, func(i, j int) bool {
		if (len(pods[i].Outliers) > 0) != (len(pods[j].Outliers) > 0) {
			return len(pods[i].Outliers) > 0
		}
		if pods[i].Requests != pods[j].Requests {
			return pods[i].Requests > pods[j].Requests
		}
		return pods[i].Pod < pods[j].Pod
	})
	if len(pods) > maxTrafficPods {
		pods = pods[:maxTrafficPods]
	}
	resp.Pods = pods
	return resp
}

// podHistograms reads the pods' instant histogram: each pod's bucket counts over the window
// (bucket bound in ms) and its errors. Pure.
func podHistograms(series []tmSeries) (hists map[string]map[float64]float64, errs map[string]float64) {
	hists, errs = map[string]map[float64]float64{}, map[string]float64{}
	for _, s := range series {
		le, err := strconv.ParseFloat(s.Labels["__bucket"], 64)
		v := finite(s.Value)
		if err != nil || le <= 0 || v <= 0 {
			continue
		}
		pod := s.Labels[podAttr]
		if hists[pod] == nil {
			hists[pod] = map[float64]float64{}
		}
		hists[pod][le*1000] += v
		if s.Labels[statusAttr] == "error" {
			errs[pod] += v
		}
	}
	return hists, errs
}

// windowPoints drops the points of a Tempo range answer over [from, to] that count only time
// before the window: the sample at T counts (T-step, T], so the one at or before from does
// (windowSlots). Pure.
func windowPoints(series []tmSeries, from, to time.Time, step time.Duration) []tmSeries {
	first, n := windowSlots(from, to, step)
	last := first + int64(n-1)*step.Milliseconds()
	out := make([]tmSeries, 0, len(series))
	for _, s := range series {
		kept := s
		kept.Points = nil
		for _, p := range s.Points {
			if p.TimeMs >= first && p.TimeMs <= last {
				kept.Points = append(kept.Points, p)
			}
		}
		out = append(out, kept)
	}
	return out
}

type podLife struct {
	version     string
	first, last int64
	buckets     []float64
	total       float64
}

type podLifeSet struct {
	pods       map[string]podLife
	lastBucket int64
}

// podLifetimes reads each pod's version, first and last request and per-bucket counts from
// the bucketed count. A pod with two versions (it should not happen) keeps the busier one.
func podLifetimes(series []tmSeries) podLifeSet {
	set := podLifeSet{pods: map[string]podLife{}}
	stamps := map[int64]bool{}
	for _, s := range series {
		for _, p := range s.Points {
			stamps[p.TimeMs] = true
			if p.TimeMs > set.lastBucket {
				set.lastBucket = p.TimeMs
			}
		}
	}
	times := make([]int64, 0, len(stamps))
	for t := range stamps {
		times = append(times, t)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	index := make(map[int64]int, len(times))
	for i, t := range times {
		index[t] = i
	}
	busiest := map[string]float64{}
	for _, s := range series {
		pod := s.Labels[podAttr]
		life, ok := set.pods[pod]
		if !ok {
			life.buckets = make([]float64, len(times))
		}
		var total float64
		for _, p := range s.Points {
			v := finite(p.Value)
			if v <= 0 {
				continue
			}
			if life.total == 0 || p.TimeMs < life.first {
				life.first = p.TimeMs
			}
			total += v
			life.total += v
			life.buckets[index[p.TimeMs]] += v
			if p.TimeMs > life.last {
				life.last = p.TimeMs
			}
		}
		if total > busiest[pod] {
			busiest[pod] = total
			life.version = s.Labels[versionAttr]
		}
		set.pods[pod] = life
	}
	return set
}

func sortBuckets(b []LatencyBucket) {
	sort.Slice(b, func(i, j int) bool { return b[i].LeMs < b[j].LeMs })
}

func sumBuckets(b []LatencyBucket) float64 {
	var n float64
	for _, x := range b {
		n += x.Count
	}
	return n
}

// latencyDistribution builds the bars and their percentiles. The percentiles use the buckets
// Tempo returned (as Tempo does); the bars then get the empty powers of two in between, so the
// axis has no holes.
func latencyDistribution(counts map[float64]float64) LatencyDistribution {
	d := LatencyDistribution{Buckets: []LatencyBucket{}}
	present := make([]LatencyBucket, 0, len(counts))
	for le, n := range counts {
		present = append(present, LatencyBucket{LeMs: le, Count: n})
	}
	if len(present) == 0 {
		return d
	}
	sortBuckets(present)
	d.Total = sumBuckets(present)
	d.P50Ms = log2Quantile(0.5, present)
	d.P95Ms = log2Quantile(0.95, present)
	d.P99Ms = log2Quantile(0.99, present)
	d.Buckets = fillLog2Gaps(present)
	return d
}

// fillLog2Gaps adds a zero bucket for every power of two missing between the first and last.
func fillLog2Gaps(b []LatencyBucket) []LatencyBucket {
	out := make([]LatencyBucket, 0, len(b))
	for i, x := range b {
		if i > 0 {
			prev := out[len(out)-1].LeMs
			for next := prev * 2; next < x.LeMs*0.99 && len(out) < 128; next *= 2 {
				out = append(out, LatencyBucket{LeMs: next})
			}
		}
		out = append(out, x)
	}
	return out
}

// log2Quantile is Tempo's quantile over power-of-two buckets (Log2Quantile in Tempo's TraceQL
// engine): find the bucket holding the p-th sample, then interpolate exponentially between the
// previous bucket's bound and this one's. Buckets must be sorted and non-empty.
func log2Quantile(p float64, buckets []LatencyBucket) float64 {
	if len(buckets) == 0 || p < 0 || p > 1 || math.IsNaN(p) {
		return 0
	}
	total := sumBuckets(buckets)
	if total <= 0 {
		return 0
	}
	maxSamples := math.Ceil(p * total)
	if maxSamples == 0 {
		maxSamples = 1
	}
	return log2QuantileAt(maxSamples, buckets)
}

// log2QuantileAt is log2Quantile's search for the sample of rank maxSamples (from 1, at most
// the buckets' total).
func log2QuantileAt(maxSamples float64, buckets []LatencyBucket) float64 {
	var seen float64
	bucket := 0
	for i, b := range buckets {
		bucket = i
		if seen+b.Count > maxSamples {
			break
		}
		seen += b.Count
		if seen == maxSamples {
			return b.LeMs
		}
	}
	interp := (maxSamples - seen) / buckets[bucket].Count
	hi := math.Log2(buckets[bucket].LeMs)
	lo := hi - 1
	if bucket > 0 {
		lo = math.Log2(buckets[bucket-1].LeMs)
	}
	return math.Pow(2, lo+(hi-lo)*interp)
}

// markPodOutliers flags pods that stand out from the others: a p95 far above the other pods'
// median, or an error rate far above theirs that is unlikely to be chance. Only pods with
// outlierMinRequests requests are judged or compared with, so a pod that served a few slow
// requests is not called out.
func markPodOutliers(pods []TrafficPod) {
	var judged []int
	for i := range pods {
		if pods[i].Requests >= outlierMinRequests {
			judged = append(judged, i)
		}
	}
	if len(judged) < 2 {
		return
	}
	for _, i := range judged {
		p := &pods[i]
		var others []float64
		var oReq, oErr float64
		for _, j := range judged {
			if j == i {
				continue
			}
			others = append(others, pods[j].P95Ms)
			oReq += pods[j].Requests
			oErr += pods[j].Errors
		}
		who, whose := "the other pods", "the other pods'"
		if len(others) == 1 {
			who, whose = "the other pod", "the other pod's"
		}
		base := median(others)
		if base > 0 && p.P95Ms >= outlierLatencyRatio*base && p.P95Ms-base >= outlierLatencyMinDiffMs {
			p.Outliers = append(p.Outliers, "latency")
			p.Why = append(p.Why, fmt.Sprintf("p95 %s is %.1f× %s %s", fmtMs(p.P95Ms), p.P95Ms/base, whose, fmtMs(base)))
		}
		rate, oRate := p.Errors/p.Requests, oErr/oReq
		if p.Errors >= outlierMinErrors && rate >= outlierErrorRatio*oRate && (rate-oRate)*100 >= outlierErrorMinDiffPct &&
			twoProportionZ(p.Errors, p.Requests, oErr, oReq) >= outlierErrorZ {
			p.Outliers = append(p.Outliers, "errors")
			p.Why = append(p.Why, fmt.Sprintf("%.2f%% errors against %.2f%% on %s", rate*100, oRate*100, who))
		}
	}
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	m := len(s) / 2
	if len(s)%2 == 1 {
		return s[m]
	}
	return (s[m-1] + s[m]) / 2
}

// twoProportionZ is the z-score of the difference between two error rates (x1/n1 vs x2/n2)
// under the pooled rate: about 3 or more means the difference is very unlikely to be chance.
func twoProportionZ(x1, n1, x2, n2 float64) float64 {
	if n1 <= 0 || n2 <= 0 {
		return 0
	}
	pool := (x1 + x2) / (n1 + n2)
	se := math.Sqrt(pool * (1 - pool) * (1/n1 + 1/n2))
	if se == 0 {
		return 0
	}
	return (x1/n1 - x2/n2) / se
}

// spanMetricsFilter is the PromQL matcher for the scope's requests in span metrics: the
// service's server and consumer spans, or one endpoint's. ok is false when a name cannot go
// into a matcher safely.
func (a *App) spanMetricsFilter(s trafficScope) (string, bool) {
	l, kinds := a.otelCfg.Labels, a.otelCfg.SpanKinds
	if _, err := queries.SanitizeLabel(s.service); err != nil || s.service == "" {
		return "", false
	}
	if _, err := queries.SanitizeLabel(s.namespace); err != nil {
		return "", false
	}
	f := a.otelCfg.ServiceFilter(s.service, s.namespace)
	if s.endpoint == "" {
		f += fmt.Sprintf(`, %s=~"%s|%s"`, l.SpanKind, kinds.Server, kinds.Consumer)
	} else {
		kind := kinds.Server
		if s.kind == "consumer" {
			kind = kinds.Consumer
		}
		// PromQL string literals take Go's escapes.
		f += fmt.Sprintf(`, %s=%s, %s="%s"`, l.SpanName, strconv.Quote(s.endpoint), l.SpanKind, kind)
	}
	if m := envMatcher(l.DeploymentEnv, s.env); m != "" {
		f += ", " + m
	}
	return f, true
}

// weekSlicing cuts the window into weekSlices slices of whole minutes (at least one minute).
func weekSlicing(window time.Duration) (step time.Duration, n int) {
	step = window / weekSlices
	if step < time.Minute {
		step = time.Minute
	}
	step = step.Truncate(time.Minute)
	n = int(window / step)
	if n < 1 {
		n = 1
	}
	return step, n
}

// weekQueries returns two PromQL queries that each answer for both weeks at once (the series
// carry weekLabel "this" or "last"): request counts by status per slice of the window (a range
// query, so the slices without data show), and latency buckets over the whole window.
func weekQueries(callsMetric, durationMetric, filter, statusLabel, leLabel string, window, step time.Duration) (calls, latency string) {
	both := func(by, metric, rng string) string {
		sel := metric + "{" + filter + "}" + rng
		return fmt.Sprintf(`label_replace(sum by (%s) (increase(%s)), "%s", "this", "", "") or label_replace(sum by (%s) (increase(%s offset 7d)), "%s", "last", "", "")`,
			by, sel, weekLabel, by, sel, weekLabel)
	}
	return both(statusLabel, callsMetric, fmt.Sprintf("[%ds]", int(step.Seconds()))),
		both(leLabel, durationMetric, fmt.Sprintf("[%ds]", int(math.Max(60, window.Seconds()))))
}

func (a *App) weekOverWeek(ctx context.Context, prom promQuerier, caps queries.Capabilities, scope trafficScope, from, to time.Time, logger log.Logger) *WeekOverWeek {
	sm := caps.SpanMetrics
	if !sm.Detected || sm.CallsMetric == "" || sm.DurationMetric == "" {
		return nil
	}
	filter, ok := a.spanMetricsFilter(scope)
	if !ok {
		return nil
	}
	l := a.otelCfg.Labels
	step, n := weekSlicing(to.Sub(from))
	callsQ, latencyQ := weekQueries(sm.CallsMetric, sm.DurationMetric, filter, l.StatusCode, l.Le, to.Sub(from), step)
	var calls, latency []queries.PromResult
	var callsErr, latencyErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		calls, callsErr = weekCallsQuery(ctx, prom, callsQ, to, step, n)
	}()
	go func() { defer wg.Done(); latency, latencyErr = prom.InstantQuery(ctx, latencyQ, to) }()
	wg.Wait()
	if callsErr != nil || latencyErr != nil {
		logger.Warn("week comparison query failed", "calls", callsErr, "latency", latencyErr)
		return &WeekOverWeek{Source: "span metrics", Failed: true, Note: "The metrics store did not answer."}
	}
	toMs := 1000.0
	if sm.DurationUnit == "ms" {
		toMs = 1
	}
	week := parseWeekOverWeek(calls, latency, l.StatusCode, a.otelCfg.StatusCodes.Error, l.Le, toMs, to.Sub(from).Seconds(), n)
	return &week
}

// parseWeekOverWeek reads the two weekQueries answers: calls as a range result of `slices`
// slices, latency as an instant one. toMs converts the histogram's unit to milliseconds.
// Pure, for tests.
func parseWeekOverWeek(calls, latency []queries.PromResult, statusLabel, errorValue, leLabel string, toMs, secs float64, slices int) WeekOverWeek {
	w := WeekOverWeek{Source: "span metrics"}
	side := func(r queries.PromResult) *WeekNumbers {
		if r.Metric[weekLabel] == "last" {
			return &w.LastWeek
		}
		return &w.ThisWeek
	}
	withData := map[*WeekNumbers]map[int64]bool{&w.ThisWeek: {}, &w.LastWeek: {}}
	for _, r := range calls {
		n := side(r)
		for _, p := range r.Values {
			v := p.Float()
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			withData[n][p.Timestamp()] = true
			n.Requests += v
			if r.Metric[statusLabel] == errorValue {
				n.Errors += v
			}
		}
	}
	buckets := map[string][]promBucket{}
	for _, r := range latency {
		le, err := strconv.ParseFloat(r.Metric[leLabel], 64)
		if err != nil {
			continue
		}
		wk := r.Metric[weekLabel]
		buckets[wk] = append(buckets[wk], promBucket{le: le, count: finite(r.Value.Float())})
	}
	if secs <= 0 {
		secs = 1
	}
	if slices < 1 {
		slices = 1
	}
	for _, wk := range []string{"this", "last"} {
		n := &w.ThisWeek
		if wk == "last" {
			n = &w.LastWeek
		}
		n.Coverage = math.Min(1, float64(len(withData[n]))/float64(slices))
		n.Rate = n.Requests / secs
		n.ErrorRate = pct(n.Errors, n.Requests)
		b := buckets[wk]
		n.P50Ms = promHistogramQuantile(0.5, b) * toMs
		n.P95Ms = promHistogramQuantile(0.95, b) * toMs
		n.P99Ms = promHistogramQuantile(0.99, b) * toMs
	}
	// Judged only when this week is well covered: a quiet endpoint has gaps in both weeks.
	markPartialWeek(&w)
	return w
}

// spanCoverageNote says why two weeks do not compare.
func spanCoverageNote(this, last float64) string {
	return fmt.Sprintf("Span metrics have data for %.0f%% of that window last week (%.0f%% of this one), so the two do not compare.",
		last*100, this*100)
}

// weekCallsQuery runs the week comparison's request counts, shared with the change flags of the
// same page (spanMetricsAnswers). Slices end at `to`: the first covers (to-n*step, to-(n-1)*step].
func weekCallsQuery(ctx context.Context, prom promQuerier, query string, to time.Time, step time.Duration, n int) ([]queries.PromResult, error) {
	start := to.Add(-time.Duration(n-1) * step)
	key := spanMetricsMemoKey(ctx, prom)
	if key != "" {
		key += "|week|" + query + "|" + start.Format(time.RFC3339) + "|" + to.Format(time.RFC3339) + "|" + step.String()
	}
	return spanMetricsAnswers.do(ctx, key, func(ctx context.Context) ([]queries.PromResult, error) {
		return prom.RangeQuery(ctx, query, start, to, step)
	})
}

// weekCoverage is how much of [from, to] and of the same window last week span metrics cover
// (0..1), from the week comparison's request counts. ok is false without an answer.
func (a *App) weekCoverage(ctx context.Context, prom promQuerier, caps queries.Capabilities, scope trafficScope, from, to time.Time) (this, last float64, ok bool) {
	sm := caps.SpanMetrics
	if prom == nil || !spanMetricsDetected(caps) {
		return 0, 0, false
	}
	filter, ok := a.spanMetricsFilter(scope)
	if !ok {
		return 0, 0, false
	}
	l := a.otelCfg.Labels
	step, n := weekSlicing(to.Sub(from))
	callsQ, _ := weekQueries(sm.CallsMetric, sm.DurationMetric, filter, l.StatusCode, l.Le, to.Sub(from), step)
	calls, err := weekCallsQuery(ctx, prom, callsQ, to, step, n)
	if err != nil {
		return 0, 0, false
	}
	w := parseWeekOverWeek(calls, nil, l.StatusCode, a.otelCfg.StatusCodes.Error, l.Le, 1, to.Sub(from).Seconds(), n)
	return w.ThisWeek.Coverage, w.LastWeek.Coverage, true
}

type promBucket struct {
	le    float64
	count float64
}

// promHistogramQuantile is PromQL's histogram_quantile over cumulative buckets: linear
// interpolation inside the bucket that holds the rank; a rank in the +Inf bucket answers the
// highest finite bound. Counts made non-monotonic by increase() extrapolation are evened out
// as Prometheus does.
func promHistogramQuantile(q float64, buckets []promBucket) float64 {
	if len(buckets) < 2 || q < 0 || q > 1 || math.IsNaN(q) {
		return 0
	}
	b := append([]promBucket(nil), buckets...)
	sort.Slice(b, func(i, j int) bool { return b[i].le < b[j].le })
	if !math.IsInf(b[len(b)-1].le, 1) {
		return 0
	}
	for i := 1; i < len(b); i++ {
		if b[i].count < b[i-1].count {
			b[i].count = b[i-1].count
		}
	}
	total := b[len(b)-1].count
	if total <= 0 {
		return 0
	}
	rank := q * total
	i := sort.Search(len(b)-1, func(i int) bool { return b[i].count >= rank })
	if i == len(b)-1 {
		return b[len(b)-2].le
	}
	if i == 0 && b[0].le <= 0 {
		return b[0].le
	}
	start, prev := 0.0, 0.0
	if i > 0 {
		start, prev = b[i-1].le, b[i-1].count
	}
	inBucket := b[i].count - prev
	if inBucket <= 0 {
		return b[i].le
	}
	return start + (b[i].le-start)*((rank-prev)/inBucket)
}

// ---------------------------------------------------------------------------
// For the AI investigation
// ---------------------------------------------------------------------------

const maxTrafficShapeChars = 3000

// trafficShapeToolNote ends the descriptions of the tools whose answers include the traffic
// shape.
const trafficShapeToolNote = " Also: requests, error rate and p50/p95/p99 per pod (k8s.pod.name) with the pods that stand " +
	"out called out, the latency distribution, and the same window a week earlier (span metrics)."

// startTrafficShape runs the traffic-shape queries for an investigation tool in the
// background, next to the tool's own queries; the returned func waits for them and renders the
// result as text ("" when there is nothing to add).
func (inv *investigation) startTrafficShape(ctx context.Context, api *tempoAPI, scope trafficScope, start, end time.Time) func() string {
	scope.env = inv.env
	var prom promQuerier
	if base := inv.app.proxyURL(inv.app.settings.MetricsDataSource.Resolve(inv.env).UID); base != "" {
		prom = queries.NewPrometheusClient(base, inv.token).WithAuthHeaders(inv.headers)
	}
	done := make(chan string, 1)
	go func() {
		caps := inv.app.cachedOrDetectCapabilities(ctx)
		resp := inv.app.queryTrafficShape(ctx, api, prom, caps, scope, start, end, log.DefaultLogger)
		done <- formatTrafficShape(resp)
	}()
	return func() string { return <-done }
}

// withTrafficShape puts the traffic-shape text after the first paragraph (the headline
// numbers) of a tool's answer, so the answer's cap cuts its tail rather than this.
func withTrafficShape(detail, shape string) string {
	if shape == "" {
		return detail
	}
	if i := strings.Index(detail, "\n\n"); i >= 0 {
		detail = detail[:i+1] + "\n" + shape + detail[i+1:]
	} else {
		detail += "\n" + shape
	}
	return truncate(detail, maxToolResultChars+maxTrafficShapeChars)
}

// formatTrafficShape renders the pods, the latency distribution and the week comparison as
// compact text for the model.
func formatTrafficShape(r TrafficShapeResponse) string {
	var b strings.Builder
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer for %s; do not read those parts as zero.\n", strings.Join(r.Incomplete, ", "))
	}
	if r.Mode == "traceql" {
		if r.PodsFrom > 0 {
			fmt.Fprintf(&b, "Pods over the window's last 24 hours of traces only (%s to %s):\n", fmtTime(r.PodsFrom), fmtTime(r.PodsTo))
		}
		writeTrafficPods(&b, r.Pods)
		writeLatencyDistribution(&b, r.Latency)
	}
	if w := r.Week; w != nil && !w.Failed {
		t, l := w.ThisWeek, w.LastWeek
		switch {
		case w.Partial:
			fmt.Fprintf(&b, "Same window a week earlier: not compared. %s\n", w.Note)
		case l.Requests <= 0:
			b.WriteString("Same window a week earlier: no requests in span metrics.\n")
		default:
			fmt.Fprintf(&b, "Same window a week earlier (span metrics for both weeks, so p50/p95/p99 are bucket estimates): requests %s vs %s (%s), error rate %.2f%% vs %.2f%%, p50 %s vs %s (%s), p95 %s vs %s (%s), p99 %s vs %s (%s).\n",
				fmtNum(math.Round(t.Requests)), fmtNum(math.Round(l.Requests)), change(t.Requests, l.Requests), t.ErrorRate, l.ErrorRate,
				fmtMs(t.P50Ms), fmtMs(l.P50Ms), change(t.P50Ms, l.P50Ms),
				fmtMs(t.P95Ms), fmtMs(l.P95Ms), change(t.P95Ms, l.P95Ms),
				fmtMs(t.P99Ms), fmtMs(l.P99Ms), change(t.P99Ms, l.P99Ms))
		}
	}
	return truncate(b.String(), maxTrafficShapeChars)
}

func writeTrafficPods(b *strings.Builder, pods []TrafficPod) {
	named := 0
	for _, p := range pods {
		if p.Pod != "" {
			named++
		}
	}
	if named == 0 {
		b.WriteString("Pods: the spans carry no pod name (resource attribute k8s.pod.name).\n")
		return
	}
	var outliers []string
	for _, p := range pods {
		if len(p.Why) > 0 {
			outliers = append(outliers, fmt.Sprintf("%s (%s)", p.Pod, strings.Join(p.Why, "; ")))
		}
	}
	judged := 0
	for _, p := range pods {
		if p.Requests >= outlierMinRequests {
			judged++
		}
	}
	switch {
	case len(outliers) > 0:
		fmt.Fprintf(b, "PODS THAT STAND OUT: %s. On a whole service a pod's mix of endpoints can differ; check the endpoints with endpoint_detail.\n", strings.Join(outliers, "; "))
	case judged >= 2:
		fmt.Fprintf(b, "No pod stands out (the %d pods with at least %d requests compared on p95 and error rate).\n", judged, outlierMinRequests)
	case len(pods) > 1:
		fmt.Fprintf(b, "Pods not compared: fewer than two have %d requests in the window.\n", outlierMinRequests)
	}
	b.WriteString("Pods (every request span, outliers first; endpoint_detail shows them per endpoint):\n")
	for i, p := range pods {
		if i == 10 {
			fmt.Fprintf(b, "… %d more\n", len(pods)-10)
			break
		}
		state := "gone, last request " + fmtTime(p.LastSeen)
		if p.Active || p.LastSeen == 0 {
			state = "active"
		}
		fmt.Fprintf(b, "- %s", orDefault(p.Pod, "(no pod name)"))
		if p.Version != "" {
			fmt.Fprintf(b, " version %s", p.Version)
		}
		fmt.Fprintf(b, " [%s]: %s requests (%.3f/s), %.2f%% errors, p50 %s, p95 %s, p99 %s\n",
			state, fmtNum(p.Requests), p.Rate, p.ErrorRate, fmtMs(p.P50Ms), fmtMs(p.P95Ms), fmtMs(p.P99Ms))
	}
}

func writeLatencyDistribution(b *strings.Builder, d LatencyDistribution) {
	if d.Total <= 0 {
		return
	}
	b.WriteString("Latency distribution (requests per duration bucket, upper bound):")
	for _, x := range d.Buckets {
		if x.Count > 0 {
			fmt.Fprintf(b, " ≤%s %s;", fmtMs(x.LeMs), fmtNum(x.Count))
		}
	}
	b.WriteString("\n")
}

// change is the relative change from before to now, as "+12%".
func change(now, before float64) string {
	if before <= 0 {
		if now <= 0 {
			return "no change"
		}
		return "none before"
	}
	return fmt.Sprintf("%+.0f%%", (now-before)/before*100)
}
