package plugin

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// The dependency page's trace-based half: per-operation numbers, error types with their
// newest message, and the trace scatter and list for one dependency (an external host, a
// database or a queue), from TraceQL metrics over every client and producer span that
// calls it. The metrics-based half (RED charts from span metrics and service graphs,
// upstream services) stays in depdetail.go.

// DependencyOperationRow is one operation (client span name) called on the dependency.
type DependencyOperationRow struct {
	Operation string  `json:"operation"`
	Service   string  `json:"service"`
	Calls     float64 `json:"calls"`
	Rate      float64 `json:"rate"`
	ErrorRate float64 `json:"errorRate"`
	P95Ms     float64 `json:"p95Ms"`
	// TotalSec is the time spent in these calls over the window, all callers together.
	TotalSec float64 `json:"totalSec"`
}

// DependencyAnalysisResponse is the /dependencies/{name}/analysis payload.
type DependencyAnalysisResponse struct {
	Mode       string                   `json:"mode"`
	Note       string                   `json:"note,omitempty"`
	Calls      float64                  `json:"calls"`
	Errors     float64                  `json:"errors"`
	TotalSec   float64                  `json:"totalSec"`
	P50Ms      float64                  `json:"p50Ms"`
	P95Ms      float64                  `json:"p95Ms"`
	P99Ms      float64                  `json:"p99Ms"`
	Operations []DependencyOperationRow `json:"operations"`
	// ErrorGroups reuses the endpoint shape; Where is the calling service.
	ErrorGroups []EndpointErrorGroup `json:"errorGroups"`
	BucketMs    int64                `json:"bucketMs"`
	// Partial is true when some of Tempo's queries failed: Note says which numbers are missing.
	Partial bool `json:"partial,omitempty"`
	// Selector is the TraceQL span selector the charts use, so the UI queries exactly the
	// spans these numbers count.
	Selector string `json:"selector"`
}

// DependencyTraceRow is one recent call to the dependency.
type DependencyTraceRow struct {
	TraceID    string  `json:"traceId"`
	SpanID     string  `json:"spanId"`
	StartMs    int64   `json:"startMs"`
	DurationMs float64 `json:"durationMs"`
	Service    string  `json:"service"`
	Operation  string  `json:"operation"`
	Method     string  `json:"method,omitempty"`
	StatusCode string  `json:"statusCode,omitempty"`
	Error      bool    `json:"error"`
	Message    string  `json:"message,omitempty"`
}

// DependencyTracesResponse is the /dependencies/{name}/traces payload.
type DependencyTracesResponse struct {
	Mode   string               `json:"mode"`
	Note   string               `json:"note,omitempty"`
	Points []EndpointTracePoint `json:"points"`
	Traces []DependencyTraceRow `json:"traces"`
}

// dependencySelector matches the client and producer spans that call a dependency named
// as the dependency list names it: a host (with or without its default port), a database
// name, or a peer.service. Returns the selector without braces.
func dependencySelector(name string) string {
	host := regexp.QuoteMeta(name)
	re := traceQLQuote("^" + host + "(:(443|80))?$")
	if strings.Contains(name, ":") {
		re = traceQLQuote("^" + host + "$")
	}
	q := traceQLQuote(name)
	return fmt.Sprintf(
		`(span:kind=client || span:kind=producer) && (span.server.address=~%s || span.http.host=~%s || span.net.peer.name=~%s || span.db.name=%s || span.peer.service=%s)`,
		re, re, re, q, q,
	)
}

func parseDependencyName(req *http.Request) (string, bool) {
	name := strings.TrimSpace(req.PathValue("name"))
	if name == "" || len(name) > 512 {
		return "", false
	}
	return name, true
}

// handleDependencyAnalysis serves GET /dependencies/{name}/analysis?from=&to=&tracesUid=
func (a *App) handleDependencyAnalysis(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	name, ok := parseDependencyName(req)
	if !ok {
		http.Error(w, `{"error":"name is required"}`, http.StatusBadRequest)
		return
	}
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, DependencyAnalysisResponse{Mode: "unavailable", Note: "traces datasource not configured",
			Operations: []DependencyOperationRow{}, ErrorGroups: []EndpointErrorGroup{}})
		return
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("depanalysis", orgID, roundedUnix(from), roundedUnix(to), name, tracesUID)
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying dependency analysis failed", func(ctx context.Context) (any, error) {
		return a.queryDependencyAnalysis(ctx, headers, tracesUID, name, from, to), nil
	})
}

func (a *App) queryDependencyAnalysis(ctx context.Context, headers http.Header, tracesUID, name string, from, to time.Time) DependencyAnalysisResponse {
	logger := log.DefaultLogger.With("handler", "dependency-analysis", "dep", name)
	api := a.newTempoAPI(ctx, headers, tracesUID)
	if api == nil {
		return DependencyAnalysisResponse{Mode: "unavailable", Note: "traces datasource not configured",
			Operations: []DependencyOperationRow{}, ErrorGroups: []EndpointErrorGroup{}}
	}
	return a.dependencyAnalysis(ctx, api, name, from, to, logger)
}

// dependencyAnalysis computes the payload with a ready Tempo client (the page and the
// investigation's dependency_detail tool).
func (a *App) dependencyAnalysis(ctx context.Context, api *tempoAPI, name string, from, to time.Time, logger log.Logger) DependencyAnalysisResponse {
	sel := dependencySelector(name)
	resp := DependencyAnalysisResponse{Mode: "traceql", Selector: sel, Operations: []DependencyOperationRow{}, ErrorGroups: []EndpointErrorGroup{}}
	d := "{" + sel + "}"
	dErr := "{" + sel + " && status=error}"
	by := ` by (resource.service.name, span:name)`
	qs := []endpointQuery{
		{key: "count", query: d + ` | count_over_time()`, instant: true},
		{key: "errors", query: dErr + ` | count_over_time()`, instant: true},
		{key: "time", query: d + ` | sum_over_time(span:duration)`, instant: true},
		{key: "quantiles", query: d + ` | quantile_over_time(span:duration, .5, .95, .99)`, instant: true},
		{key: "opCount", query: d + ` | count_over_time()` + by, instant: true},
		{key: "opErrors", query: dErr + ` | count_over_time()` + by, instant: true},
		{key: "opP95", query: d + ` | quantile_over_time(span:duration, .95)` + by, instant: true},
		{key: "opTime", query: d + ` | sum_over_time(span:duration)` + by, instant: true},
		{key: "errGroups", query: dErr + ` | count_over_time() by (resource.service.name, event.exception.type, span.error.type, span.http.response.status_code)`},
	}
	step := metricsStep(from, to)
	res := runEndpointQueries(ctx, api, qs, from, to, step, logger)
	if len(res.failed) == len(qs) {
		resp.Mode, resp.Note = "unavailable", "Tempo did not answer the TraceQL metrics queries"
		return resp
	}
	assembleDependencyAnalysis(&resp, res.series, from, to, step)
	if len(res.failed) > 0 {
		sort.Strings(res.failed)
		resp.Partial = true
		resp.Note = "Tempo did not answer these queries, so their numbers read 0: " + strings.Join(res.failed, ", ")
	}
	a.attachDependencyErrorExamples(ctx, api, sel, &resp, from, to, logger)
	return resp
}

// uncacheable keeps a partial answer out of the response cache (see EndpointDetailResponse).
func (r DependencyAnalysisResponse) uncacheable() bool { return r.Partial }

// assembleDependencyAnalysis fills the response from the query results. Pure, for tests.
func assembleDependencyAnalysis(resp *DependencyAnalysisResponse, r map[string][]tmSeries, from, to time.Time, step time.Duration) {
	secs := to.Sub(from).Seconds()
	if secs <= 0 {
		secs = 1
	}
	resp.BucketMs = step.Milliseconds()
	resp.Calls = firstValue(r["count"])
	resp.Errors = firstValue(r["errors"])
	resp.TotalSec = firstValue(r["time"])
	for _, s := range r["quantiles"] {
		ms := finite(s.Value) * 1000
		switch s.Labels["p"] {
		case "0.5":
			resp.P50Ms = ms
		case "0.95":
			resp.P95Ms = ms
		case "0.99":
			resp.P99Ms = ms
		}
	}
	opKey := func(l map[string]string) string { return l["resource.service.name"] + "\x00" + l["name"] }
	errBy, p95By, timeBy := map[string]float64{}, map[string]float64{}, map[string]float64{}
	for _, s := range r["opErrors"] {
		errBy[opKey(s.Labels)] += finite(s.Value)
	}
	for _, s := range r["opP95"] {
		p95By[opKey(s.Labels)] = finite(s.Value) * 1000
	}
	for _, s := range r["opTime"] {
		timeBy[opKey(s.Labels)] += finite(s.Value)
	}
	for _, s := range r["opCount"] {
		n := finite(s.Value)
		if n <= 0 {
			continue
		}
		k := opKey(s.Labels)
		resp.Operations = append(resp.Operations, DependencyOperationRow{
			Operation: s.Labels["name"],
			Service:   s.Labels["resource.service.name"],
			Calls:     n,
			Rate:      n / secs,
			ErrorRate: pct(errBy[k], n),
			P95Ms:     p95By[k],
			TotalSec:  timeBy[k],
		})
	}
	sort.Slice(resp.Operations, func(i, j int) bool { return resp.Operations[i].TotalSec > resp.Operations[j].TotalSec })
	if len(resp.Operations) > endpointSpanRows {
		resp.Operations = resp.Operations[:endpointSpanRows]
	}

	groups := []EndpointErrorGroup{}
	for _, s := range r["errGroups"] {
		typ := s.Labels["event.exception.type"]
		if typ == "" {
			typ = s.Labels["span.error.type"]
		}
		g := EndpointErrorGroup{
			Where:      s.Labels["resource.service.name"],
			Type:       typ,
			StatusCode: s.Labels["span.http.response.status_code"],
			Buckets:    make([]float64, 0, len(s.Points)),
		}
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
				g.LastSeen = p.TimeMs
			}
		}
		if g.Count > 0 {
			groups = append(groups, g)
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Count != groups[j].Count {
			return groups[i].Count > groups[j].Count
		}
		return groups[i].LastSeen > groups[j].LastSeen
	})
	if len(groups) > endpointErrorGroups {
		groups = groups[:endpointErrorGroups]
	}
	resp.ErrorGroups = groups
}

const depErrorSelect = ` | select(span:name, resource.service.name, statusMessage, event.exception.type, event.exception.message, span.error.type, span.http.response.status_code) with (most_recent=true)`

func depErrorKey(service, typ, code string) string {
	return service + "\x00" + typ + "\x00" + code
}

// attachDependencyErrorExamples fills each error group's newest message and trace. Best effort.
func (a *App) attachDependencyErrorExamples(ctx context.Context, api *tempoAPI, sel string, resp *DependencyAnalysisResponse, from, to time.Time, logger log.Logger) {
	if len(resp.ErrorGroups) == 0 {
		return
	}
	traces, err := api.search(ctx, "{"+sel+" && status=error}"+depErrorSelect, from, to, 50, 5)
	if err != nil {
		logger.Warn("dependency error examples search failed", "error", err)
		return
	}
	type example struct {
		msg, traceID, spanID string
		at                   float64
	}
	examples := map[string]example{}
	for _, tr := range traces {
		for _, sp := range tr.Spans {
			if sp.Attrs["status"] != "error" {
				continue
			}
			typ := spanAttr(sp, "exception.type")
			if typ == "" {
				typ = spanAttr(sp, "error.type")
			}
			k := depErrorKey(spanAttr(sp, "service.name"), typ, spanAttr(sp, "http.response.status_code"))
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
	for i := range resp.ErrorGroups {
		g := &resp.ErrorGroups[i]
		if ex, ok := examples[depErrorKey(g.Where, g.Type, g.StatusCode)]; ok {
			g.Message = truncateRunes(ex.msg, 300)
			g.TraceID = ex.traceID
			g.SpanID = ex.spanID
		}
	}
}

// handleDependencyTraces serves GET /dependencies/{name}/traces?from=&to=&tracesUid=&status=
func (a *App) handleDependencyTraces(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	name, ok := parseDependencyName(req)
	if !ok {
		http.Error(w, `{"error":"name is required"}`, http.StatusBadRequest)
		return
	}
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, DependencyTracesResponse{Mode: "unavailable", Note: "traces datasource not configured", Points: []EndpointTracePoint{}, Traces: []DependencyTraceRow{}})
		return
	}
	status := req.URL.Query().Get("status")
	if status != "error" {
		status = ""
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("deptraces", orgID, roundedUnix(from), roundedUnix(to), name, tracesUID, status)
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying dependency traces failed", func(ctx context.Context) (any, error) {
		return a.queryDependencyTraces(ctx, headers, tracesUID, name, status, from, to), nil
	})
}

func (a *App) queryDependencyTraces(ctx context.Context, headers http.Header, tracesUID, name, status string, from, to time.Time) DependencyTracesResponse {
	logger := log.DefaultLogger.With("handler", "dependency-traces", "dep", name)
	resp := DependencyTracesResponse{Mode: "traceql", Points: []EndpointTracePoint{}, Traces: []DependencyTraceRow{}}
	api := a.newTempoAPI(ctx, headers, tracesUID)
	if api == nil {
		resp.Mode, resp.Note = "unavailable", "traces datasource not configured"
		return resp
	}
	ctx, cancel := context.WithTimeout(ctx, endpointTracesLimit)
	defer cancel()
	sel := dependencySelector(name)
	if status == "error" {
		sel += " && status=error"
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		resp.Points = a.sampleEndpointPoints(ctx, api, sel, from, to, logger)
	}()
	var rows []DependencyTraceRow
	go func() {
		defer wg.Done()
		q := "{" + sel + "} | select(span:name, span:status, statusMessage, resource.service.name, span.http.request.method, span.http.response.status_code, event.exception.message) with (most_recent=true)"
		traces, err := api.search(ctx, q, from, to, endpointTraceRows, 1)
		if err != nil {
			logger.Warn("dependency trace list failed", "error", err)
			return
		}
		rows = dependencyTraceRows(traces)
	}()
	wg.Wait()
	if rows != nil {
		resp.Traces = rows
	}
	return resp
}

// dependencyTraceRows turns search results into the newest-calls table. Pure, for tests.
func dependencyTraceRows(traces []tempoTrace) []DependencyTraceRow {
	rows := []DependencyTraceRow{}
	for _, tr := range traces {
		for _, sp := range tr.Spans {
			msg := spanAttr(sp, "exception.message")
			if msg == "" {
				msg = sp.Attrs["statusMessage"]
			}
			rows = append(rows, DependencyTraceRow{
				TraceID:    tr.TraceID,
				SpanID:     sp.SpanID,
				StartMs:    int64(sp.StartMs),
				DurationMs: float64(sp.Duration) / float64(time.Millisecond),
				Service:    spanAttr(sp, "service.name"),
				Operation:  sp.Name,
				Method:     spanAttr(sp, "http.request.method"),
				StatusCode: spanAttr(sp, "http.response.status_code"),
				Error:      sp.Attrs["status"] == "error",
				Message:    truncateRunes(msg, 200),
			})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].StartMs > rows[j].StartMs })
	return rows
}
