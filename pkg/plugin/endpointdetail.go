package plugin

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// The endpoint page: everything about one operation of one service (a server span name such
// as "GET /v1/users/:id", or a consumer span name), computed from TraceQL metrics over EVERY
// span in the window rather than from a sample of traces. Only the trace scatter and the
// trace list (endpointtraces.go) are samples, as in other APM tools.
//
// It needs Tempo's local-blocks processor to keep all spans (filter_server_spans: false) and
// to flush to storage for windows older than query_backend_after; without that, client spans
// (database, cache, HTTP calls) are missing and only the last minutes have data.

// EndpointSummary holds the endpoint's own RED numbers over the window.
type EndpointSummary struct {
	Requests  float64 `json:"requests"`
	Errors    float64 `json:"errors"`
	Rate      float64 `json:"rate"`
	ErrorRate float64 `json:"errorRate"`
	P50Ms     float64 `json:"p50Ms"`
	P95Ms     float64 `json:"p95Ms"`
	P99Ms     float64 `json:"p99Ms"`
	// UntracedRate is the rate of requests whose caller is not in the trace (a browser or
	// client without tracing, a load balancer health check, ...).
	UntracedRate float64 `json:"untracedRate"`
}

// EndpointPeer is one node next to the endpoint on its dependency map: a caller upstream,
// or a database, cache, HTTP host or queue it calls downstream.
type EndpointPeer struct {
	Key      string  `json:"key"`
	Name     string  `json:"name"`
	Type     string  `json:"type"` // service | database | http | messaging | other
	Service  string  `json:"service,omitempty"`
	DBSystem string  `json:"dbSystem,omitempty"`
	Address  string  `json:"address,omitempty"`
	Calls    float64 `json:"calls"`
	Rate     float64 `json:"rate"`
	// ErrorRate is a percentage of Calls.
	ErrorRate float64 `json:"errorRate"`
	P95Ms     float64 `json:"p95Ms"`
	// PerRequest is the average number of calls per request of the endpoint (downstream).
	PerRequest float64 `json:"perRequest"`
	// TimeShare is the fraction (0..1) of the endpoint's total time spent in these calls.
	TimeShare float64 `json:"timeShare"`
}

// EndpointVersion is one deployed version (resource service.version) seen serving the endpoint.
type EndpointVersion struct {
	Version   string  `json:"version"`
	FirstSeen int64   `json:"firstSeen"`
	LastSeen  int64   `json:"lastSeen"`
	Requests  float64 `json:"requests"`
	Rate      float64 `json:"rate"`
	ErrorRate float64 `json:"errorRate"`
	P95Ms     float64 `json:"p95Ms"`
	// Active is true for versions that served requests in the last bucket of the window.
	Active bool `json:"active"`
}

// EndpointSpanRow is one span name inside (downstream) or around (upstream) the endpoint's
// requests, for the span summary.
type EndpointSpanRow struct {
	Service string `json:"service"`
	Span    string `json:"span"`
	Kind    string `json:"kind"`
	// PerRequest is how many of these spans one request has on average.
	PerRequest float64 `json:"perRequest"`
	AvgMs      float64 `json:"avgMs"`
	ErrorRate  float64 `json:"errorRate"`
	// TimeShare is the fraction (0..1) of the endpoint's total time these spans take.
	TimeShare float64 `json:"timeShare"`
}

// EndpointErrorGroup is one kind of error seen in the endpoint's requests: on the endpoint
// span itself (Where = "") or on a span inside it.
type EndpointErrorGroup struct {
	Where      string    `json:"where"`
	Type       string    `json:"type"`
	StatusCode string    `json:"statusCode,omitempty"`
	Count      float64   `json:"count"`
	LastSeen   int64     `json:"lastSeen"`
	FirstSeen  int64     `json:"firstSeen"`
	Buckets    []float64 `json:"buckets"`
	Message    string    `json:"message,omitempty"`
	TraceID    string    `json:"traceId,omitempty"`
	SpanID     string    `json:"spanId,omitempty"`
}

// EndpointStatusErrors is the failed requests with one status code, HTTP or gRPC (span metrics
// only).
type EndpointStatusErrors struct {
	// StatusCode is "" for failed requests that carry no status code.
	StatusCode string `json:"statusCode"`
	// Protocol is "http" or "grpc" (a gRPC request without a code too); "" when the requests
	// carry no status code at all.
	Protocol string  `json:"protocol,omitempty"`
	Count    float64 `json:"count"`
	// Buckets are the counts per whole span-metric step (MetricsStepMs) from the first step the
	// status code is known in.
	Buckets []float64 `json:"buckets"`
}

// EndpointDetailResponse is the /endpoint payload.
type EndpointDetailResponse struct {
	// Mode is "traceql" when the numbers are there (Source says where from), else
	// "unavailable".
	Mode            string               `json:"mode"`
	Note            string               `json:"note,omitempty"`
	Endpoint        string               `json:"endpoint"`
	Kind            string               `json:"kind"`
	Summary         EndpointSummary      `json:"summary"`
	Upstreams       []EndpointPeer       `json:"upstreams"`
	Downstreams     []EndpointPeer       `json:"downstreams"`
	Versions        []EndpointVersion    `json:"versions"`
	SpansDownstream []EndpointSpanRow    `json:"spansDownstream"`
	SpansUpstream   []EndpointSpanRow    `json:"spansUpstream"`
	Errors          []EndpointErrorGroup `json:"errors"`
	// Endpoints lists every endpoint of the service (service overview only; empty, not
	// absent, there).
	Endpoints []ServiceEndpointRow `json:"endpoints,omitempty"`
	// Incomplete names the sections whose queries Tempo did not answer: their numbers read
	// 0 but are unknown. Empty when everything answered.
	Incomplete []string `json:"incomplete,omitempty"`
	// BucketMs is the width of the error sparkline buckets.
	BucketMs int64 `json:"bucketMs"`

	// Source is "traceql" (TraceQL metrics over every span in the window) or "spanmetrics"
	// (span metrics, for the windows spanMetricsWindow allows; see longrange.go).
	Source string `json:"source,omitempty"`
	// MetricsStepMs is the span-metric bucket width: a minute up to an hour's window, up to a
	// day over 30 days (spanMetricsStep).
	MetricsStepMs int64 `json:"metricsStepMs,omitempty"`
	// TraceFrom and TraceTo (unix ms) are the part of a span-metric answer's window the traces
	// cover: its end, within trace retention (traceOnlyWindow). TraceSections, which still come
	// from the traces, and the trace lists cover only that part. Both 0 when the traces cover
	// none of the window.
	TraceSections []string `json:"traceSections,omitempty"`
	TraceFrom     int64    `json:"traceFrom,omitempty"`
	TraceTo       int64    `json:"traceTo,omitempty"`
	// VersionsFrom (unix ms) is set when the versions cover only the window from then on: span
	// metrics carry the version only from that time.
	VersionsFrom int64 `json:"versionsFrom,omitempty"`
	// ErrorsByStatus are the failed requests by HTTP or gRPC status code (span metrics only),
	// from StatusCodesFrom (unix ms) on when that is set.
	ErrorsByStatus  []EndpointStatusErrors `json:"errorsByStatus,omitempty"`
	StatusCodesFrom int64                  `json:"statusCodesFrom,omitempty"`
	// LatencyCapMs is the span-metric histogram's highest finite bucket: a percentile at this
	// value is at least this much.
	LatencyCapMs float64 `json:"latencyCapMs,omitempty"`
	// CallShares is set when each downstream's timeShare is its share of all the time the
	// service spends in calls out (background jobs included), and perRequest is unknown: span
	// metrics cannot tell which calls happen inside requests.
	CallShares bool `json:"callShares,omitempty"`
	// Latency is the window's latency distribution and Timeline its charts (span metrics only).
	Latency  *LatencyDistribution `json:"latency,omitempty"`
	Timeline *SpanMetricsTimeline `json:"timeline,omitempty"`
}

// ServiceEndpointRow is one endpoint (server or consumer span name) of a service, over the
// window, for the service overview's endpoints table.
type ServiceEndpointRow struct {
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Requests  float64 `json:"requests"`
	Rate      float64 `json:"rate"`
	Errors    float64 `json:"errors"`
	ErrorRate float64 `json:"errorRate"`
	P50Ms     float64 `json:"p50Ms"`
	P95Ms     float64 `json:"p95Ms"`
	P99Ms     float64 `json:"p99Ms"`
	// TotalSec is the time all its requests took together.
	TotalSec float64 `json:"totalSec"`
}

const (
	endpointSpanRows    = 40
	endpointErrorGroups = 25
	endpointConcurrency = 6
)

// endpointKinds are the span kinds an endpoint can be: what a service answers.
var endpointKinds = map[string]bool{"server": true, "consumer": true}

// endpointSelectors holds the TraceQL pieces shared by every endpoint query.
type endpointSelectors struct {
	// svc matches any span of the service (no braces).
	svc string
	// ep matches the endpoint's own spans (no braces).
	ep string
}

func (a *App) endpointSelectors(namespace, service, endpoint, kind string) endpointSelectors {
	svc := fmt.Sprintf(`%s=%s`, a.otelCfg.TraceQL.ServiceName, traceQLQuote(service))
	if namespace != "" && a.otelCfg.TraceQL.ServiceNamespace != "" {
		svc += fmt.Sprintf(` && %s=%s`, a.otelCfg.TraceQL.ServiceNamespace, traceQLQuote(namespace))
	}
	return endpointSelectors{
		svc: svc,
		ep:  fmt.Sprintf(`%s && span:name=%s && span:kind=%s`, svc, traceQLQuote(endpoint), kind),
	}
}

// serviceSelectors treats every request a service answers (its server and consumer spans) as
// one "endpoint", for the service overview.
func (a *App) serviceSelectors(namespace, service string) endpointSelectors {
	s := a.endpointSelectors(namespace, service, "", "server")
	s.ep = s.svc + ` && (span:kind=server || span:kind=consumer)`
	return s
}

// outbound matches the service's own calls out: client and producer spans.
func (s endpointSelectors) outbound(extra string) string {
	sel := s.svc + ` && (span:kind=client || span:kind=producer)`
	if extra != "" {
		sel += " && " + extra
	}
	return "{" + sel + "}"
}

const peerBy = `by (span.db.system, span.server.address, span.messaging.system)`

// parseEndpointParams reads the endpoint name and kind; ok is false when the name is missing.
func parseEndpointParams(req *http.Request) (name, kind string, ok bool) {
	q := req.URL.Query()
	name = strings.TrimSpace(q.Get("name"))
	if name == "" || len(name) > 512 {
		return "", "", false
	}
	kind = strings.ToLower(strings.TrimSpace(q.Get("kind")))
	if !endpointKinds[kind] {
		kind = "server"
	}
	return name, kind, true
}

// handleEndpointDetail serves GET /services/{namespace}/{service}/endpoint?name=&kind=&from=&to=&tracesUid=
func (a *App) handleEndpointDetail(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	name, kind, ok := parseEndpointParams(req)
	if !ok {
		http.Error(w, `{"error":"name is required"}`, http.StatusBadRequest)
		return
	}
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, emptyEndpointDetail(name, kind, "traces datasource not configured"))
		return
	}
	env := parseEnvironment(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("endpointdetail", orgID, roundedUnix(from), roundedUnix(to), namespace, service, name, kind, tracesUID, env)
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying endpoint detail failed", func(ctx context.Context) (any, error) {
		t := detailTarget{namespace: namespace, service: service, env: env, endpoint: name, kind: kind}
		return a.queryEndpointDetail(ctx, headers, tracesUID, t, from, to), nil
	})
}

func emptyEndpointDetail(name, kind, note string) EndpointDetailResponse {
	return EndpointDetailResponse{
		Mode: "unavailable", Note: note, Endpoint: name, Kind: kind,
		Upstreams: []EndpointPeer{}, Downstreams: []EndpointPeer{}, Versions: []EndpointVersion{},
		SpansDownstream: []EndpointSpanRow{}, SpansUpstream: []EndpointSpanRow{}, Errors: []EndpointErrorGroup{},
	}
}

// endpointQuery is one TraceQL metrics query of the page; range queries fill Series with
// buckets, instant ones with one Value per series.
type endpointQuery struct {
	key     string
	query   string
	instant bool
}

func (a *App) queryEndpointDetail(ctx context.Context, headers http.Header, tracesUID string, t detailTarget, from, to time.Time) EndpointDetailResponse {
	logger := log.DefaultLogger.With("handler", "endpoint-detail", "service", t.service)
	src, ok := a.detailSourcesFor(ctx, headers, tracesUID)
	if !ok {
		return emptyEndpointDetail(t.endpoint, t.kind, "traces datasource not configured")
	}
	return a.detail(ctx, src, t, detailScope{errorGroups: true}, from, to, logger)
}

// detailSources are what a detail reads: Tempo, and the metrics store for long windows (nil
// prom: TraceQL only).
type detailSources struct {
	tempo *tempoAPI
	prom  promQuerier
}

// detailSourcesFor builds the sources for a request; ok is false without a traces datasource.
func (a *App) detailSourcesFor(ctx context.Context, headers http.Header, tracesUID string) (detailSources, bool) {
	api := a.newTempoAPI(ctx, headers, tracesUID)
	if api == nil {
		return detailSources{}, false
	}
	src := detailSources{tempo: api}
	if c := a.prom(ctx); c != nil {
		src.prom = c.WithMaxResponseBytes(spanMetricsMaxResponse)
	}
	return src, true
}

// detailTarget names what a detail covers: one endpoint (name and kind), or with no endpoint
// every request of the service. env narrows the span metrics to environments.
type detailTarget struct {
	namespace, service, env string
	endpoint, kind          string
}

// detail computes the service overview (scope.service) or the endpoint page: from span metrics
// (spanMetricsDetail) when the metrics store has them for the window (spanMetricsWindow) and
// the names fit into PromQL, else from TraceQL metrics over the window.
func (a *App) detail(ctx context.Context, src detailSources, t detailTarget, scope detailScope, from, to time.Time, logger log.Logger) EndpointDetailResponse {
	name, kind := t.endpoint, t.kind
	sel := a.endpointSelectors(t.namespace, t.service, t.endpoint, t.kind)
	if scope.service {
		name, kind = t.service, "service"
		sel = a.serviceSelectors(t.namespace, t.service)
	}
	if src.prom != nil && spanMetricTarget(t) {
		if caps := a.cachedOrDetectCapabilities(ctx); spanMetricsWindow(caps, from, to) {
			return a.spanMetricsDetail(ctx, src, caps, t, sel, name, kind, scope, from, to, logger)
		}
	}
	return a.requestDetail(ctx, src.tempo, sel, name, kind, scope, from, to, logger)
}

// detailScope says what requestDetail covers.
type detailScope struct {
	// service covers every request of the service: it adds the endpoints table and leaves
	// out the span summary.
	service bool
	// errorGroups adds the error groups with an example each (two metrics queries and two
	// searches). The service page's Backend tab leaves them out: its errors section
	// (errortracking.go) has its own.
	errorGroups bool
}

// errorGroupQueries are the query keys only the error groups read.
var errorGroupQueries = map[string]bool{"errSelf": true, "errInner": true, "errSelfTotal": true, "errInnerTotal": true}

// requestDetail computes the detail payload for the requests `s.ep` matches: one endpoint, or
// every request of the service (scope.service).
func (a *App) requestDetail(ctx context.Context, api *tempoAPI, s endpointSelectors, name, kind string, scope detailScope, from, to time.Time, logger log.Logger) EndpointDetailResponse {
	serviceScope := scope.service
	step := metricsStep(from, to)
	// Tempo answers at most tempoMaxRange: the queries cover the clamped window, so the rates
	// divide by it too (a 30-day window read about 4.3 times too low).
	from = clampTempoRange(from, to, step)
	qs := buildEndpointQueries(s, serviceScope)
	if !scope.errorGroups {
		qs = withoutErrorGroups(qs)
	}
	results := runEndpointQueries(ctx, api, qs, from, to, step, logger)
	if len(results.failed) == len(qs) {
		// A failure, not an answer: Incomplete keeps it out of the response cache.
		resp := emptyEndpointDetail(name, kind, "Tempo did not answer the TraceQL metrics queries")
		resp.Incomplete = incompleteSections(results.failed)
		return resp
	}

	resp := assembleEndpointDetail(name, kind, results.series, from, to, step)
	resp.Source = "traceql"
	if serviceScope {
		resp.Endpoints = buildServiceEndpoints(results.series, to.Sub(from).Seconds())
	}
	resp.Incomplete = incompleteSections(results.failed)
	if len(resp.Incomplete) > 0 {
		resp.Note = "Tempo did not answer for: " + strings.Join(resp.Incomplete, ", ")
	}

	// The newest message and trace of each error group, from a small search (the metrics
	// above count every error but cannot carry a free-text message).
	if scope.errorGroups {
		a.attachErrorExamples(ctx, api, s, &resp, serviceScope, from, to, logger)
	}
	return resp
}

// withoutErrorGroups drops the queries only the error groups read. Pure, for tests.
func withoutErrorGroups(qs []endpointQuery) []endpointQuery {
	out := make([]endpointQuery, 0, len(qs))
	for _, q := range qs {
		if !errorGroupQueries[q.key] {
			out = append(out, q)
		}
	}
	return out
}

func buildEndpointQueries(s endpointSelectors, serviceScope bool) []endpointQuery {
	r := "{" + s.ep + "}"
	rErr := "{" + s.ep + " && status=error}"
	if serviceScope {
		by := ` by (span:name, span:kind)`
		return append(commonRequestQueries(s, r, rErr, true),
			endpointQuery{key: "epCount", query: r + ` | count_over_time()` + by, instant: true},
			endpointQuery{key: "epErrors", query: rErr + ` | count_over_time()` + by, instant: true},
			endpointQuery{key: "epQuantiles", query: r + ` | quantile_over_time(span:duration, .5, .95, .99)` + by, instant: true},
			endpointQuery{key: "epTime", query: r + ` | sum_over_time(span:duration)` + by, instant: true},
			// Errors per endpoint, so each group names where it happened; the instant twin
			// counts exactly the window (buildErrorGroups).
			endpointQuery{key: "errSelf", query: rErr + ` | count_over_time() by (span:name, event.exception.type, span.http.response.status_code)`},
			endpointQuery{key: "errSelfTotal", query: rErr + ` | count_over_time() by (span:name, event.exception.type, span.http.response.status_code)`, instant: true},
		)
	}
	return append(commonRequestQueries(s, r, rErr, false),
		// Span summary.
		endpointQuery{key: "spDownCount", query: r + ` >> {} | count_over_time() by (resource.service.name, span:name, span:kind)`, instant: true},
		endpointQuery{key: "spDownTime", query: r + ` >> {} | sum_over_time(span:duration) by (resource.service.name, span:name, span:kind)`, instant: true},
		endpointQuery{key: "spDownErrors", query: r + ` >> {status=error} | count_over_time() by (resource.service.name, span:name, span:kind)`, instant: true},
		endpointQuery{key: "spUpCount", query: r + ` << {} | count_over_time() by (resource.service.name, span:name, span:kind)`, instant: true},
		endpointQuery{key: "spUpTime", query: r + ` << {} | sum_over_time(span:duration) by (resource.service.name, span:name, span:kind)`, instant: true},
		endpointQuery{key: "spUpErrors", query: r + ` << {status=error} | count_over_time() by (resource.service.name, span:name, span:kind)`, instant: true},
		endpointQuery{key: "errSelf", query: rErr + ` | count_over_time() by (event.exception.type, span.http.response.status_code)`},
		endpointQuery{key: "errSelfTotal", query: rErr + ` | count_over_time() by (event.exception.type, span.http.response.status_code)`, instant: true},
	)
}

// commonRequestQueries are the queries both scopes share.
func commonRequestQueries(s endpointSelectors, r, rErr string, serviceScope bool) []endpointQuery {
	// Errors inside the requests. In the service scope a request span nested in another
	// request of the same service is itself a request, already counted by errSelf.
	inner := s.svc + ` && status=error`
	if serviceScope {
		inner += ` && span:kind!=server && span:kind!=consumer`
	}
	return []endpointQuery{
		{key: "count", query: r + ` | count_over_time()`, instant: true},
		{key: "errors", query: rErr + ` | count_over_time()`, instant: true},
		{key: "quantiles", query: r + ` | quantile_over_time(span:duration, .5, .95, .99)`, instant: true},
		{key: "totalTime", query: r + ` | sum_over_time(span:duration)`, instant: true},

		// Callers: the parent span of each request (the caller's client or producer span).
		{key: "upCount", query: r + ` < {} | count_over_time() by (resource.service.name, span:kind)`, instant: true},
		{key: "upErrors", query: rErr + ` < {} | count_over_time() by (resource.service.name, span:kind)`, instant: true},
		{key: "upP95", query: r + ` < {} | quantile_over_time(span:duration, .95) by (resource.service.name, span:kind)`, instant: true},

		// What the endpoint calls: its own client and producer spans, anywhere below it.
		{key: "downCount", query: r + " >> " + s.outbound("") + ` | count_over_time() ` + peerBy, instant: true},
		{key: "downErrors", query: r + " >> " + s.outbound("status=error") + ` | count_over_time() ` + peerBy, instant: true},
		{key: "downP95", query: r + " >> " + s.outbound("") + ` | quantile_over_time(span:duration, .95) ` + peerBy, instant: true},
		{key: "downTime", query: r + " >> " + s.outbound("") + ` | sum_over_time(span:duration) ` + peerBy, instant: true},

		// Deployed versions, bucketed so first and last seen fall out of the series, and their
		// requests over exactly the window (buildVersions).
		{key: "verCount", query: r + ` | count_over_time() by (resource.service.version)`},
		{key: "verTotal", query: r + ` | count_over_time() by (resource.service.version)`, instant: true},
		{key: "verErrors", query: rErr + ` | count_over_time() by (resource.service.version)`, instant: true},
		{key: "verP95", query: r + ` | quantile_over_time(span:duration, .95) by (resource.service.version)`, instant: true},

		// Errors on the service's own spans inside the requests (errors on the request span
		// itself are scope-specific: errSelf).
		{key: "errInner", query: r + ` >> {` + inner + `} | count_over_time() by (span:name, event.exception.type)`},
		{key: "errInnerTotal", query: r + ` >> {` + inner + `} | count_over_time() by (span:name, event.exception.type)`, instant: true},
	}
}

type endpointResults struct {
	series map[string][]tmSeries
	// failed holds the keys of the queries that failed.
	failed []string
}

// querySections names the page section each query key feeds, in page order.
var querySections = []struct{ prefix, section string }{
	{"count", "summary"}, {"errors", "summary"}, {"quantiles", "summary"}, {"totalTime", "summary"},
	{"ep", "endpoints"},
	{"up", "callers"},
	{"down", "calls out"},
	{"ver", "versions"},
	{"err", "error groups"},
	{"sp", "span summary"},
}

// incompleteSections turns failed query keys into the sections they leave incomplete, once
// each and in page order. A key belongs to the first entry it starts with ("errors" is the
// summary's, "errSelf" the error groups'). Pure, for tests.
func incompleteSections(failed []string) []string {
	hit := map[string]bool{}
	for _, key := range failed {
		for _, qs := range querySections {
			if strings.HasPrefix(key, qs.prefix) {
				hit[qs.section] = true
				break
			}
		}
	}
	var out []string
	for _, qs := range querySections {
		if hit[qs.section] {
			out = append(out, qs.section)
			delete(hit, qs.section)
		}
	}
	return out
}

// uncacheable keeps a response with failed queries out of the response cache, so a reload
// asks Tempo again instead of serving the gaps for the cache's lifetime.
func (r EndpointDetailResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

func runEndpointQueries(ctx context.Context, api *tempoAPI, qs []endpointQuery, from, to time.Time, step time.Duration, logger log.Logger) endpointResults {
	res := endpointResults{series: make(map[string][]tmSeries, len(qs))}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, endpointConcurrency)
	for _, q := range qs {
		wg.Add(1)
		go func(q endpointQuery) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var out []tmSeries
			var err error
			if q.instant {
				out, err = api.metricsInstant(ctx, q.query, from, to)
			} else {
				out, err = api.metricsRange(ctx, q.query, from, to, step)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				logger.Warn("endpoint query failed", "key", q.key, "error", err)
				res.failed = append(res.failed, q.key)
				return
			}
			res.series[q.key] = out
		}(q)
	}
	wg.Wait()
	return res
}

// firstValue is the instant value of the only (or first) series, 0 when there is none.
func firstValue(series []tmSeries) float64 {
	if len(series) == 0 {
		return 0
	}
	return finite(series[0].Value)
}

func finite(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func pct(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return part / whole * 100
}

// assembleEndpointDetail turns the query results into the page payload. Pure, for tests.
func assembleEndpointDetail(name, kind string, r map[string][]tmSeries, from, to time.Time, step time.Duration) EndpointDetailResponse {
	resp := emptyEndpointDetail(name, kind, "")
	resp.Mode = "traceql"
	resp.BucketMs = step.Milliseconds()
	secs := to.Sub(from).Seconds()
	if secs <= 0 {
		secs = 1
	}

	count := firstValue(r["count"])
	errs := firstValue(r["errors"])
	totalTime := firstValue(r["totalTime"])
	resp.Summary = EndpointSummary{
		Requests:  count,
		Errors:    errs,
		Rate:      count / secs,
		ErrorRate: pct(errs, count),
	}
	for _, s := range r["quantiles"] {
		ms := finite(s.Value) * 1000
		switch s.Labels["p"] {
		case "0.5":
			resp.Summary.P50Ms = ms
		case "0.95":
			resp.Summary.P95Ms = ms
		case "0.99":
			resp.Summary.P99Ms = ms
		}
	}

	resp.Upstreams = buildUpstreams(r, secs)
	var traced float64
	for _, u := range resp.Upstreams {
		traced += u.Calls
	}
	if count > traced {
		resp.Summary.UntracedRate = (count - traced) / secs
	}
	resp.Downstreams = buildDownstreams(r, count, totalTime, secs)
	resp.Versions = buildVersions(r, from, to, step)
	resp.SpansDownstream = buildSpanRows(r["spDownCount"], r["spDownTime"], r["spDownErrors"], count, totalTime, false)
	resp.SpansUpstream = buildSpanRows(r["spUpCount"], r["spUpTime"], r["spUpErrors"], count, totalTime, true)
	resp.Errors = buildErrorGroups(
		windowPoints(r["errSelf"], from, to, step), windowPoints(r["errInner"], from, to, step),
		exactTotals(r, "errSelfTotal"), exactTotals(r, "errInnerTotal"), to)
	return resp
}

func upstreamKey(l map[string]string) string {
	return l["resource.service.name"] + "|" + l["kind"]
}

func buildUpstreams(r map[string][]tmSeries, secs float64) []EndpointPeer {
	errsBy := map[string]float64{}
	for _, s := range r["upErrors"] {
		errsBy[upstreamKey(s.Labels)] += finite(s.Value)
	}
	p95By := map[string]float64{}
	for _, s := range r["upP95"] {
		p95By[upstreamKey(s.Labels)] = finite(s.Value) * 1000
	}
	out := []EndpointPeer{}
	for _, s := range r["upCount"] {
		calls := finite(s.Value)
		if calls <= 0 {
			continue
		}
		k := upstreamKey(s.Labels)
		svc := s.Labels["resource.service.name"]
		out = append(out, EndpointPeer{
			Key:       "up:" + k,
			Name:      svc,
			Type:      "service",
			Service:   svc,
			Calls:     calls,
			Rate:      calls / secs,
			ErrorRate: pct(errsBy[k], calls),
			P95Ms:     p95By[k],
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Calls > out[j].Calls })
	return out
}

// peerIdentity names one downstream group: a database by engine and host, a queue by
// system, an HTTP call by host.
func peerIdentity(l map[string]string) (key, name, typ string) {
	db, addr, msg := l["span.db.system"], l["span.server.address"], l["span.messaging.system"]
	key = db + "|" + addr + "|" + msg
	switch {
	case db != "":
		typ = "database"
		name = db
		if addr != "" {
			name = db + " · " + addr
		}
	case msg != "":
		typ = "messaging"
		name = msg
		if addr != "" {
			name = msg + " · " + addr
		}
	case addr != "":
		typ = "http"
		name = addr
	default:
		typ = "other"
		name = "unknown host"
	}
	return key, name, typ
}

func buildDownstreams(r map[string][]tmSeries, requests, totalTime, secs float64) []EndpointPeer {
	type acc struct {
		peer EndpointPeer
		errs float64
		time float64
	}
	by := map[string]*acc{}
	get := func(l map[string]string) *acc {
		key, name, typ := peerIdentity(l)
		a, ok := by[key]
		if !ok {
			a = &acc{peer: EndpointPeer{
				Key: "down:" + key, Name: name, Type: typ,
				DBSystem: l["span.db.system"], Address: l["span.server.address"],
			}}
			by[key] = a
		}
		return a
	}
	for _, s := range r["downCount"] {
		get(s.Labels).peer.Calls += finite(s.Value)
	}
	for _, s := range r["downErrors"] {
		get(s.Labels).errs += finite(s.Value)
	}
	for _, s := range r["downP95"] {
		get(s.Labels).peer.P95Ms = finite(s.Value) * 1000
	}
	for _, s := range r["downTime"] {
		get(s.Labels).time += finite(s.Value)
	}
	out := []EndpointPeer{}
	for _, a := range by {
		if a.peer.Calls <= 0 {
			continue
		}
		p := a.peer
		p.Rate = p.Calls / secs
		p.ErrorRate = pct(a.errs, p.Calls)
		if requests > 0 {
			p.PerRequest = p.Calls / requests
		}
		if totalTime > 0 {
			p.TimeShare = math.Min(1, a.time/totalTime)
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TimeShare != out[j].TimeShare {
			return out[i].TimeShare > out[j].TimeShare
		}
		return out[i].Calls > out[j].Calls
	})
	return out
}

// buildVersions lists the versions that served requests in the window. Their requests are the
// instant count's, exactly the window's like the summary's: summed, the bucketed count would
// also count its first and last steps' time outside the window. First and last seen come from
// the bucketed count, whose sample at T counts (T-step, T] (windowPoints drops the one before
// the window).
func buildVersions(r map[string][]tmSeries, from, to time.Time, step time.Duration) []EndpointVersion {
	secs := math.Max(to.Sub(from).Seconds(), 1)
	stepMs := step.Milliseconds()
	errsBy := map[string]float64{}
	for _, s := range r["verErrors"] {
		errsBy[s.Labels["resource.service.version"]] += finite(s.Value)
	}
	p95By := map[string]float64{}
	for _, s := range r["verP95"] {
		p95By[s.Labels["resource.service.version"]] = finite(s.Value) * 1000
	}
	requestsBy := map[string]float64{}
	for _, s := range r["verTotal"] {
		requestsBy[s.Labels["resource.service.version"]] += finite(s.Value)
	}
	counts := windowPoints(r["verCount"], from, to, step)
	var lastBucket int64
	for _, s := range counts {
		for _, p := range s.Points {
			if p.TimeMs > lastBucket {
				lastBucket = p.TimeMs
			}
		}
	}
	out := []EndpointVersion{}
	for _, s := range counts {
		key := s.Labels["resource.service.version"]
		v := EndpointVersion{Version: key, Requests: requestsBy[key]}
		if v.Version == "" {
			v.Version = "unknown"
		}
		var firstEnd, lastEnd int64
		for _, p := range s.Points {
			if finite(p.Value) <= 0 {
				continue
			}
			if firstEnd == 0 || p.TimeMs < firstEnd {
				firstEnd = p.TimeMs
			}
			lastEnd = max(lastEnd, p.TimeMs)
		}
		if v.Requests <= 0 || lastEnd == 0 {
			continue
		}
		v.FirstSeen = max(firstEnd-stepMs, from.UnixMilli())
		v.LastSeen = min(lastEnd, to.UnixMilli())
		v.Active = lastEnd >= lastBucket
		v.Rate = v.Requests / secs
		v.ErrorRate = pct(errsBy[key], v.Requests)
		v.P95Ms = p95By[key]
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen > out[j].LastSeen })
	return out
}

func spanKey(l map[string]string) string {
	return l["resource.service.name"] + "\x00" + l["name"] + "\x00" + l["kind"]
}

// buildSpanRows joins count, time and error series per (service, span name, kind). Upstream
// rows are spans that contain the request (ancestors), so their time is not part of the
// endpoint's and TimeShare is left at 0.
func buildSpanRows(counts, times, errs []tmSeries, requests, totalTime float64, upstream bool) []EndpointSpanRow {
	timeBy := map[string]float64{}
	for _, s := range times {
		timeBy[spanKey(s.Labels)] += finite(s.Value)
	}
	errBy := map[string]float64{}
	for _, s := range errs {
		errBy[spanKey(s.Labels)] += finite(s.Value)
	}
	out := []EndpointSpanRow{}
	for _, s := range counts {
		n := finite(s.Value)
		if n <= 0 {
			continue
		}
		k := spanKey(s.Labels)
		row := EndpointSpanRow{
			Service:   s.Labels["resource.service.name"],
			Span:      s.Labels["name"],
			Kind:      s.Labels["kind"],
			AvgMs:     timeBy[k] / n * 1000,
			ErrorRate: pct(errBy[k], n),
		}
		if requests > 0 {
			row.PerRequest = n / requests
		}
		if !upstream && totalTime > 0 {
			row.TimeShare = math.Min(1, timeBy[k]/totalTime)
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := out[i].AvgMs*out[i].PerRequest, out[j].AvgMs*out[j].PerRequest
		if ti != tj {
			return ti > tj
		}
		return out[i].Span < out[j].Span
	})
	if len(out) > endpointSpanRows {
		out = out[:endpointSpanRows]
	}
	return out
}

func errorGroupKey(where, typ, code string) string {
	return where + "\x00" + typ + "\x00" + code
}

// exactTotals indexes an instant query's answer by label set (labelsKey). nil when the query
// failed (its key is missing), so the counts fall back to the range answer.
func exactTotals(r map[string][]tmSeries, key string) map[string]float64 {
	series, ok := r[key]
	if !ok {
		return nil
	}
	out := make(map[string]float64, len(series))
	for _, s := range series {
		out[labelsKey(s.Labels)] += finite(s.Value)
	}
	return out
}

// buildErrorGroups folds the error queries into groups: the trend, first and last seen from
// the range answers (self, inner; already without the sample wholly before the window), the
// counts from their instant twins over exactly the window (selfTotals, innerTotals, matched by
// labels). A range answer's last slot reaches past the window's end, so its sum alone would
// also count errors after it; it is the count only when the instant query failed (nil totals).
// Last seen is capped at the window's end.
func buildErrorGroups(self, inner []tmSeries, selfTotals, innerTotals map[string]float64, to time.Time) []EndpointErrorGroup {
	out := []EndpointErrorGroup{}
	end := to.UnixMilli()
	// Series with the same where, type and code (e.g. a "nil" and a missing attribute) make
	// one group, so each group is listed once.
	index := map[string]int{}
	add := func(where, typ, code string, s tmSeries, totals map[string]float64) {
		g := EndpointErrorGroup{Where: where, Type: typ, StatusCode: code, Buckets: make([]float64, 0, len(s.Points))}
		for _, p := range s.Points {
			v := finite(p.Value)
			g.Buckets = append(g.Buckets, v)
			if v <= 0 {
				continue
			}
			if g.Count == 0 || p.TimeMs < g.FirstSeen {
				g.FirstSeen = p.TimeMs
			}
			g.Count += v
			if p.TimeMs > g.LastSeen {
				g.LastSeen = min(p.TimeMs, end)
			}
		}
		if totals != nil {
			g.Count = totals[labelsKey(s.Labels)] // 0: only outside the window
		}
		if g.Count <= 0 {
			return
		}
		k := errorGroupKey(where, typ, code)
		i, ok := index[k]
		if !ok {
			index[k] = len(out)
			out = append(out, g)
			return
		}
		m := &out[i]
		for j := range m.Buckets {
			if j < len(g.Buckets) {
				m.Buckets[j] += g.Buckets[j]
			}
		}
		if g.FirstSeen < m.FirstSeen {
			m.FirstSeen = g.FirstSeen
		}
		if g.LastSeen > m.LastSeen {
			m.LastSeen = g.LastSeen
		}
		m.Count += g.Count
	}
	for _, s := range self {
		// The service overview groups by endpoint (name); one endpoint's own errors have none.
		add(s.Labels["name"], s.Labels["event.exception.type"], s.Labels["span.http.response.status_code"], s, selfTotals)
	}
	for _, s := range inner {
		add(s.Labels["name"], s.Labels["event.exception.type"], "", s, innerTotals)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].Count > out[j].Count
	})
	if len(out) > endpointErrorGroups {
		out = out[:endpointErrorGroups]
	}
	return out
}

// attachErrorExamples fills each error group's newest message and trace from two small
// searches (errors on the endpoint span, errors on spans inside it). Best effort.
func (a *App) attachErrorExamples(ctx context.Context, api *tempoAPI, s endpointSelectors, resp *EndpointDetailResponse, serviceScope bool, from, to time.Time, logger log.Logger) {
	if len(resp.Errors) == 0 {
		return
	}
	sel := ` | select(span:name, statusMessage, event.exception.type, event.exception.message, span.http.response.status_code) with (most_recent=true)`
	searches := []struct {
		query string
		inner bool
	}{
		{"{" + s.ep + " && status=error}" + sel, false},
		{"{" + s.ep + "} >> {" + s.svc + " && status=error}" + sel, true},
	}
	type example struct {
		msg, traceID, spanID string
		at                   float64
	}
	examples := map[string]example{}
	for _, sr := range searches {
		traces, err := api.search(ctx, sr.query, from, to, 40, 5)
		if err != nil {
			logger.Warn("endpoint error examples search failed", "error", err)
			continue
		}
		for _, tr := range traces {
			for _, sp := range tr.Spans {
				if sp.Attrs["status"] != "error" {
					continue
				}
				where := ""
				if serviceScope {
					where = sp.Name
				}
				code := sp.Attrs["http.response.status_code"]
				if sr.inner {
					where = sp.Name
					code = ""
				}
				k := errorGroupKey(where, spanAttr(sp, "exception.type"), code)
				msg := spanAttr(sp, "exception.message")
				if msg == "" {
					msg = sp.Attrs["statusMessage"]
				}
				if cur, ok := examples[k]; ok && cur.at >= sp.StartMs {
					continue
				}
				examples[k] = example{msg: msg, traceID: tr.TraceID, spanID: sp.SpanID, at: sp.StartMs}
			}
		}
	}
	for i := range resp.Errors {
		g := &resp.Errors[i]
		if ex, ok := examples[errorGroupKey(g.Where, g.Type, g.StatusCode)]; ok {
			g.Message = truncateRunes(ex.msg, 300)
			g.TraceID = ex.traceID
			g.SpanID = ex.spanID
		}
	}
}

// buildServiceEndpoints joins the per-endpoint series into the endpoints table, busiest by
// total time first. Pure, for tests.
func buildServiceEndpoints(r map[string][]tmSeries, secs float64) []ServiceEndpointRow {
	if secs <= 0 {
		secs = 1
	}
	key := func(l map[string]string) string { return l["name"] + "\x00" + l["kind"] }
	rows := map[string]*ServiceEndpointRow{}
	for _, s := range r["epCount"] {
		n := finite(s.Value)
		if n <= 0 {
			continue
		}
		rows[key(s.Labels)] = &ServiceEndpointRow{Name: s.Labels["name"], Kind: s.Labels["kind"], Requests: n, Rate: n / secs}
	}
	for _, s := range r["epErrors"] {
		if row, ok := rows[key(s.Labels)]; ok {
			row.Errors += finite(s.Value)
		}
	}
	for _, s := range r["epQuantiles"] {
		row, ok := rows[key(s.Labels)]
		if !ok {
			continue
		}
		ms := finite(s.Value) * 1000
		switch s.Labels["p"] {
		case "0.5":
			row.P50Ms = ms
		case "0.95":
			row.P95Ms = ms
		case "0.99":
			row.P99Ms = ms
		}
	}
	for _, s := range r["epTime"] {
		if row, ok := rows[key(s.Labels)]; ok {
			row.TotalSec += finite(s.Value)
		}
	}
	out := make([]ServiceEndpointRow, 0, len(rows))
	for _, row := range rows {
		row.ErrorRate = pct(row.Errors, row.Requests)
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalSec != out[j].TotalSec {
			return out[i].TotalSec > out[j].TotalSec
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// spanAttr reads a selected attribute whether Tempo kept its scope prefix or not
// ("event.exception.type" vs "exception.type").
func spanAttr(sp tempoSpan, key string) string {
	if v, ok := sp.Attrs[key]; ok {
		return v
	}
	for _, scope := range []string{"event.", "span.", "resource."} {
		if v, ok := sp.Attrs[scope+key]; ok {
			return v
		}
	}
	return ""
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
