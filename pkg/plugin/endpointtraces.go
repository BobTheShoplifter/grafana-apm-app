package plugin

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// The endpoint page's traces: a sample of request durations spread over the window for the
// scatter plot, and the newest requests with how each one split its time between the service
// itself and the calls it made (the latency breakdown bar).

// EndpointTracePoint is one sampled request on the scatter plot.
type EndpointTracePoint struct {
	TimeMs     int64   `json:"t"`
	DurationMs float64 `json:"d"`
	Error      bool    `json:"e"`
	TraceID    string  `json:"traceId"`
	SpanID     string  `json:"spanId"`
}

// EndpointBreakdownPart is one slice of a request's latency breakdown.
type EndpointBreakdownPart struct {
	Label string  `json:"label"`
	Type  string  `json:"type"` // self | database | http | messaging | other
	Ms    float64 `json:"ms"`
}

// EndpointTraceRow is one recent request.
type EndpointTraceRow struct {
	TraceID string `json:"traceId"`
	SpanID  string `json:"spanId"`
	// Name is the request's span name (the endpoint), for lists that mix endpoints.
	Name       string                  `json:"name"`
	StartMs    int64                   `json:"startMs"`
	DurationMs float64                 `json:"durationMs"`
	Method     string                  `json:"method,omitempty"`
	StatusCode string                  `json:"statusCode,omitempty"`
	Error      bool                    `json:"error"`
	Message    string                  `json:"message,omitempty"`
	ClientIP   string                  `json:"clientIp,omitempty"`
	Version    string                  `json:"version,omitempty"`
	Calls      int                     `json:"calls"`
	Breakdown  []EndpointBreakdownPart `json:"breakdown"`
}

// EndpointTracesResponse is the /endpoint/traces payload.
type EndpointTracesResponse struct {
	Mode   string               `json:"mode"`
	Note   string               `json:"note,omitempty"`
	Points []EndpointTracePoint `json:"points"`
	Traces []EndpointTraceRow   `json:"traces"`
	// From and To (unix ms) are set when the sample covers only part of a long window (see
	// traceOnlyWindow).
	From int64 `json:"from,omitempty"`
	To   int64 `json:"to,omitempty"`
	// Slowest is set for a slowest-first list (order=slowest): how its rows were found.
	Slowest *SlowestSearch `json:"slowest,omitempty"`
}

const (
	scatterSlices       = 30
	scatterPerSlice     = 20
	endpointTraceRows   = 25
	endpointTraceSpans  = 100 // Tempo's default max_spans_per_span_set; more is refused
	scatterConcurrency  = 6
	endpointTracesLimit = 3 * time.Minute
)

// handleEndpointTraces serves GET /services/{namespace}/{service}/endpoint/traces?name=&kind=&from=&to=&tracesUid=&status=&order=&minMs=
func (a *App) handleEndpointTraces(w http.ResponseWriter, req *http.Request) {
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
		writeJSON(w, EndpointTracesResponse{Mode: "unavailable", Note: "traces datasource not configured", Points: []EndpointTracePoint{}, Traces: []EndpointTraceRow{}})
		return
	}
	status := req.URL.Query().Get("status")
	if status != "error" && status != "ok" {
		status = ""
	}
	order := parseTraceOrder(req.URL.Query())
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("endpointtraces", orgID, roundedUnix(from), roundedUnix(to), namespace, service, name, kind, tracesUID, status, order.key())
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying endpoint traces failed", func(ctx context.Context) (any, error) {
		return a.queryEndpointTraces(ctx, headers, tracesUID, namespace, service, name, kind, status, order, from, to), nil
	})
}

func (a *App) queryEndpointTraces(ctx context.Context, headers http.Header, tracesUID, namespace, service, name, kind, status string, order traceOrder, from, to time.Time) EndpointTracesResponse {
	logger := log.DefaultLogger.With("handler", "endpoint-traces", "service", service)
	resp := EndpointTracesResponse{Mode: "traceql", Points: []EndpointTracePoint{}, Traces: []EndpointTraceRow{}}
	api := a.newTempoAPI(ctx, headers, tracesUID)
	if api == nil {
		resp.Mode, resp.Note = "unavailable", "traces datasource not configured"
		return resp
	}
	ctx, cancel := context.WithTimeout(ctx, endpointTracesLimit)
	defer cancel()

	return a.traceList(ctx, api, a.endpointSelectors(namespace, service, name, kind), status, order, from, to, logger)
}

// traceList is requestTraces over the part of the window traces cover: a long window's sample
// covers only its end (traceOnlyWindow), and says which part.
func (a *App) traceList(ctx context.Context, api *tempoAPI, s endpointSelectors, status string, order traceOrder, from, to time.Time, logger log.Logger) EndpointTracesResponse {
	tFrom, tTo, narrowed, ok := narrowTraceList(from, to, time.Now())
	if !ok {
		return EndpointTracesResponse{Mode: "unavailable", Note: "No traces are kept this far back.", Points: []EndpointTracePoint{}, Traces: []EndpointTraceRow{}}
	}
	resp := a.requestTraces(ctx, api, s, status, order, tFrom, tTo, logger)
	if narrowed {
		resp.From, resp.To = tFrom.UnixMilli(), tTo.UnixMilli()
	}
	return resp
}

// requestTraces samples and lists the requests `s.ep` matches (one endpoint, or every request
// of a service): the newest, or with order.slowest the slowest in the window.
func (a *App) requestTraces(ctx context.Context, api *tempoAPI, s endpointSelectors, status string, order traceOrder, from, to time.Time, logger log.Logger) EndpointTracesResponse {
	resp := EndpointTracesResponse{Mode: "traceql", Points: []EndpointTracePoint{}, Traces: []EndpointTraceRow{}}
	ep := s.ep
	switch status {
	case "error":
		ep += " && status=error"
	case "ok":
		ep += " && status!=error"
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		resp.Points = a.sampleEndpointPoints(ctx, api, ep, from, to, logger)
	}()
	var rows []EndpointTraceRow
	var rowsErr error
	go func() {
		defer wg.Done()
		if !order.slowest {
			rows, rowsErr = recentEndpointTraces(ctx, api, s, ep, from, to)
			return
		}
		var info SlowestSearch
		rows, info, rowsErr = slowestEndpointTraces(ctx, api, s, ep, from, to, order.p99)
		if rowsErr == nil {
			resp.Slowest = &info
		}
	}()
	wg.Wait()
	if rowsErr != nil {
		logger.Warn("endpoint trace list failed", "error", rowsErr)
		if len(resp.Points) == 0 {
			resp.Mode, resp.Note = "unavailable", "Tempo search failed"
		}
	}
	if rows != nil {
		resp.Traces = rows
	}
	return resp
}

// sampleEndpointPoints searches each of scatterSlices slices of the window separately, so
// the sample covers the whole range instead of bunching at one end.
func (a *App) sampleEndpointPoints(ctx context.Context, api *tempoAPI, ep string, from, to time.Time, logger log.Logger) []EndpointTracePoint {
	query := "{" + ep + "} | select(span:status)"
	slice := to.Sub(from) / scatterSlices
	if slice < time.Second {
		slice = to.Sub(from)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, scatterConcurrency)
	points := []EndpointTracePoint{}
	for start := from; start.Before(to); start = start.Add(slice) {
		end := start.Add(slice)
		if end.After(to) {
			end = to
		}
		wg.Add(1)
		go func(start, end time.Time) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			traces, err := api.search(ctx, query, start, end, scatterPerSlice, 3)
			if err != nil {
				logger.Debug("scatter slice search failed", "error", err)
				return
			}
			var local []EndpointTracePoint
			for _, tr := range traces {
				for _, sp := range tr.Spans {
					local = append(local, EndpointTracePoint{
						TimeMs:     int64(sp.StartMs),
						DurationMs: float64(sp.Duration) / float64(time.Millisecond),
						Error:      sp.Attrs["status"] == "error",
						TraceID:    tr.TraceID,
						SpanID:     sp.SpanID,
					})
				}
			}
			mu.Lock()
			points = append(points, local...)
			mu.Unlock()
		}(start, end)
	}
	wg.Wait()
	sort.Slice(points, func(i, j int) bool { return points[i].TimeMs < points[j].TimeMs })
	return points
}

const traceRowSelect = `span:name, span:kind, span:status, statusMessage, span.http.request.method, span.http.response.status_code, span.client.address, resource.service.version, span.db.system, span.server.address, span.messaging.system`

// recentEndpointTraces lists the newest requests. One search returns each request's span and
// its outbound calls together (&>> keeps both sides); a second, plain search covers requests
// that made no calls. Both are newest-first, so a request missing from the first one made no
// calls rather than being cut off. The two run at once: the list waits for the slower one, not
// for both in turn.
func recentEndpointTraces(ctx context.Context, api *tempoAPI, s endpointSelectors, ep string, from, to time.Time) ([]EndpointTraceRow, error) {
	var plain, withCalls []tempoTrace
	var err error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		plain, err = api.search(ctx, "{"+ep+"} | select("+traceRowSelect+") with (most_recent=true)", from, to, endpointTraceRows, 3)
	}()
	go func() {
		defer wg.Done()
		// Without it the rows have no breakdown, so its failure is not the list's.
		withCalls, _ = api.search(ctx, "{"+ep+"} &>> "+s.outbound("")+" | select("+traceRowSelect+") with (most_recent=true)", from, to, endpointTraceRows, endpointTraceSpans)
	}()
	wg.Wait()
	if err != nil {
		return nil, err
	}
	roots := make([]traceRoot, 0, len(plain))
	for _, tr := range plain {
		if root := endpointSpanOf(tr); root != nil {
			roots = append(roots, traceRoot{traceID: tr.TraceID, span: *root})
		}
	}
	rows := traceRows(roots, withCalls)
	sort.Slice(rows, func(i, j int) bool { return rows[i].StartMs > rows[j].StartMs })
	return rows, nil
}

// within reports whether span sp started during root. The calls search returns the calls of
// every matching request in the trace (a service can answer several requests of one trace);
// a call that started outside root's time belongs to another of them. Search results carry
// no parent ids, so time is what tells them apart; 1ms of slack covers rounding.
func within(root, sp tempoSpan) bool {
	const slack = 1.0
	end := root.StartMs + float64(root.Duration)/float64(time.Millisecond)
	return sp.StartMs >= root.StartMs-slack && sp.StartMs <= end+slack
}

// endpointSpanOf picks the request span of a search result: the server or consumer span.
func endpointSpanOf(tr tempoTrace) *tempoSpan {
	for i := range tr.Spans {
		if k := tr.Spans[i].Attrs["kind"]; k == "server" || k == "consumer" {
			return &tr.Spans[i]
		}
	}
	if len(tr.Spans) > 0 {
		return &tr.Spans[0]
	}
	return nil
}

// buildTraceRow splits one request's duration into the time spent in each kind of call and
// the rest ("self"). Calls made in parallel can add up to more than the request; then they
// are scaled down to fit and self is 0. Pure, for tests.
func buildTraceRow(traceID string, root tempoSpan, outbound []tempoSpan) EndpointTraceRow {
	total := float64(root.Duration) / float64(time.Millisecond)
	row := EndpointTraceRow{
		TraceID:    traceID,
		SpanID:     root.SpanID,
		Name:       root.Name,
		StartMs:    int64(root.StartMs),
		DurationMs: total,
		Method:     root.Attrs["http.request.method"],
		StatusCode: root.Attrs["http.response.status_code"],
		Error:      root.Attrs["status"] == "error",
		Message:    truncateRunes(root.Attrs["statusMessage"], 200),
		ClientIP:   root.Attrs["client.address"],
		Version:    root.Attrs["service.version"],
		Calls:      len(outbound),
		Breakdown:  []EndpointBreakdownPart{},
	}
	byLabel := map[string]*EndpointBreakdownPart{}
	var order []string
	var callsMs float64
	for _, sp := range outbound {
		_, name, typ := peerIdentity(map[string]string{
			"span.db.system":        sp.Attrs["db.system"],
			"span.server.address":   sp.Attrs["server.address"],
			"span.messaging.system": sp.Attrs["messaging.system"],
		})
		if typ == "database" {
			name = sp.Attrs["db.system"]
		}
		ms := float64(sp.Duration) / float64(time.Millisecond)
		callsMs += ms
		if p, ok := byLabel[name]; ok {
			p.Ms += ms
			continue
		}
		byLabel[name] = &EndpointBreakdownPart{Label: name, Type: typ, Ms: ms}
		order = append(order, name)
	}
	scale := 1.0
	self := total - callsMs
	if self < 0 {
		if callsMs > 0 {
			scale = total / callsMs
		}
		self = 0
	}
	row.Breakdown = append(row.Breakdown, EndpointBreakdownPart{Label: "self", Type: "self", Ms: self})
	sort.SliceStable(order, func(i, j int) bool { return byLabel[order[i]].Ms > byLabel[order[j]].Ms })
	for _, name := range order {
		p := *byLabel[name]
		p.Ms *= scale
		row.Breakdown = append(row.Breakdown, p)
	}
	return row
}
