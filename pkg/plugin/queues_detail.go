package plugin

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// A queue's page: the list's numbers for one queue per bucket of the window (publish against
// process rate, the broker's backlog and consumers, the consumers' durations, the time in queue
// from sampled traces), its producers and consumers, and its slowest and failed consumer
// traces. It reads the same span-metric and broker answers as the list (spanMetricsAnswers), so
// opening a queue from the list costs only the trace search.

// QueueTimeline is a queue's numbers per bucket, for the charts.
type QueueTimeline struct {
	// Times are the buckets' starts (unix ms), Seconds their lengths.
	Times   []int64   `json:"times"`
	Seconds []float64 `json:"seconds"`
	// Publish is messages published per second (null where no producer is known), Process
	// messages processed per second and ProcessErrors the failed ones.
	Publish       []*float64 `json:"publish"`
	Process       []float64  `json:"process"`
	ProcessErrors []float64  `json:"processErrors"`
	// Latency is the consumers' processing time p50 and p95 in ms, named "0.5" and "0.95".
	Latency []ChartSeries `json:"latency"`
	// Ready, Unacked and Consumers are the broker's at each bucket's end (null where unknown).
	Ready     []*float64 `json:"ready"`
	Unacked   []*float64 `json:"unacked"`
	Consumers []*float64 `json:"consumers"`
	// TimeInQueue is p50 and p95 in ms of the sampled messages published in each bucket,
	// TimeInQueueSamples how many there were.
	TimeInQueue        []ChartSeries `json:"timeInQueue"`
	TimeInQueueSamples []int         `json:"timeInQueueSamples"`
}

// QueueTraceSample says what the trace search behind the sampled numbers covered.
type QueueTraceSample struct {
	Mode string `json:"mode"`
	Note string `json:"note,omitempty"`
	// From and To (unix ms) are the part of the window searched.
	From   int64 `json:"from,omitempty"`
	To     int64 `json:"to,omitempty"`
	Traces int   `json:"traces"`
	// Pairs are the producer/consumer pairs of this queue found.
	Pairs int `json:"pairs"`
}

// QueueDetailResponse is the /queues/{system}/{name} payload.
type QueueDetailResponse struct {
	// Found is false when nothing in the window names the queue.
	Found       bool             `json:"found"`
	Queue       QueueRow         `json:"queue"`
	Timeline    QueueTimeline    `json:"timeline"`
	StepMs      int64            `json:"stepMs"`
	BrokerScope string           `json:"brokerScope"`
	Traces      QueueTraceSample `json:"traces"`
	// RoutingKeys are the routing keys the sampled messages carried; RoutesTo the queues an
	// exchange was seen routing to.
	RoutingKeys []string `json:"routingKeys,omitempty"`
	RoutesTo    []string `json:"routesTo,omitempty"`
	// Related are the queues this one is tied to by name: its dead-letter and retry queues, or
	// for one of those the queue it serves and its other helpers.
	Related    []QueueRelated `json:"related,omitempty"`
	Note       string         `json:"note,omitempty"`
	Incomplete []string       `json:"incomplete,omitempty"`
}

func (r QueueDetailResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// QueueRelated is a queue tied to another by name, with what the detail page shows of it.
type QueueRelated struct {
	Name string `json:"name"`
	// Role is "" for the queue the others serve, else "dead-letter" or "retry".
	Role    string       `json:"role,omitempty"`
	Backlog *float64     `json:"backlog,omitempty"`
	States  []QueueState `json:"states"`
}

// relatedQueues are the queues of the same system tied to row by name: the queue it serves and
// that queue's dead-letter and retry queues, row itself left out. The served queue comes first.
// Pure, for tests.
func relatedQueues(rows []QueueRow, row QueueRow) []QueueRelated {
	if row.Kind != queueKindQueue {
		return nil
	}
	base := row.Name
	if row.Source != "" {
		base = row.Source
	}
	var out []QueueRelated
	for _, r := range rows {
		if r.Kind != queueKindQueue || r.System != row.System || r.Name == row.Name {
			continue
		}
		if r.Name != base && r.Source != base {
			continue
		}
		rel := QueueRelated{Name: r.Name, Role: r.Role, States: r.States}
		if r.Broker != nil {
			backlog := r.Broker.Backlog
			rel.Backlog = &backlog
		}
		out = append(out, rel)
	}
	rank := map[string]int{"": 0, queueRoleDeadLetter: 1, queueRoleRetry: 2}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Role] != rank[out[j].Role] {
			return rank[out[i].Role] < rank[out[j].Role]
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// unescapeQueueSegment reverses the frontend's queueSegment: Grafana decodes %2F before it routes
// a resource request, so a "/" in a queue name travels as "~2F", and "~" itself as "~7E".
func unescapeQueueSegment(s string) string {
	if !strings.Contains(s, "~") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '~' && i+2 < len(s) {
			switch strings.ToUpper(s[i+1 : i+3]) {
			case "2F":
				b.WriteByte('/')
				i += 2
				continue
			case "7E":
				b.WriteByte('~')
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// parseQueueRef reads a queue's path: its messaging system ("_" for none) and name, and the
// kind from ?kind= (exchange, else queue). ok is false for a missing or odd name.
func parseQueueRef(req *http.Request) (queueKey, bool) {
	system := strings.TrimSpace(req.PathValue("system"))
	if system == "_" {
		system = ""
	}
	system = unescapeQueueSegment(system)
	name := unescapeQueueSegment(strings.TrimSpace(req.PathValue("name")))
	if name == "" || len(name) > 512 || len(system) > 128 {
		return queueKey{}, false
	}
	for _, r := range name + system {
		if unicode.IsControl(r) {
			return queueKey{}, false
		}
	}
	kind := queueKindQueue
	if req.URL.Query().Get("kind") == queueKindExchange {
		kind = queueKindExchange
	}
	return queueKey{system: system, name: name, kind: kind}, true
}

// applyQueuePatch puts what the traces found into a row (folded or not). Pure.
func applyQueuePatch(r QueueRow, p QueueLinkPatch) QueueRow {
	if p.TimeInQueue != nil {
		r.TimeInQueue = p.TimeInQueue
	}
	if p.PublishRate != nil {
		r.Producers = p.Producers
		r.PublishRate = *p.PublishRate
		r.PublishEstimated = p.PublishEstimated
	}
	return r
}

// queueDetail computes a queue's page. api may be nil: no trace-based numbers then.
func (a *App) queueDetail(ctx context.Context, prom promQuerier, api *tempoAPI, caps queries.Capabilities, env string, key queueKey, from, to time.Time, logger log.Logger) QueueDetailResponse {
	snap := a.queueSnapshot(ctx, prom, caps, env, from, to, logger)
	as := a.assembleQueues(snap, env)
	resp := QueueDetailResponse{StepMs: snap.plan.step.Milliseconds(), BrokerScope: as.scope, Incomplete: snap.incomplete,
		Traces: QueueTraceSample{Mode: "unavailable", Note: "traces datasource not configured"}}
	acc, ok := as.accs[key.String()]
	if !ok {
		resp.Queue = QueueRow{System: key.system, Name: key.name, Kind: key.kind, Producers: []QueueService{}, Consumers: []QueueService{},
			PublishSeries: []float64{}, ProcessSeries: []float64{}, States: []QueueState{}}
		resp.Timeline = emptyQueueTimeline(as.buckets)
		resp.Note = "Nothing names this queue in the window: no producer or consumer spans, and no broker metrics."
		return resp
	}
	resp.Found = true
	row, _ := as.row(key)
	var patch *QueueLinkPatch
	var pairs []queuePair
	if api != nil {
		targeted := make([]string, 0, len(row.Consumers))
		for _, c := range row.Consumers {
			targeted = append(targeted, c.Operation)
		}
		data := a.queueLinks(ctx, api, as, from, to, targeted, logger)
		if data.failed || data.partial {
			resp.Incomplete = append(resp.Incomplete, "traces")
		}
		lr := linksResponse(data, as.rows)
		pairs = queuePairsOf(data.pairs, key)
		resp.Traces = QueueTraceSample{Mode: lr.Mode, Note: lr.Note, From: lr.From, To: lr.To, Traces: lr.Traces, Pairs: len(pairs)}
		for i := range lr.Patches {
			p := lr.Patches[i]
			if (queueKey{p.System, p.Name, p.Kind}) == key {
				patch = &p
				break
			}
		}
		if patch != nil {
			row = applyQueuePatch(row, *patch)
			resp.RoutingKeys, resp.RoutesTo = patch.RoutingKeys, patch.RoutesTo
		}
	}
	resp.Queue = row
	resp.Related = relatedQueues(as.rows, row)
	resp.Timeline = queueTimeline(as, acc, row, patch, pairs, snap.unit)
	return resp
}

// queuePairsOf are the pairs into a queue, or out of an exchange. Pure.
func queuePairsOf(pairs []queuePair, key queueKey) []queuePair {
	var out []queuePair
	for _, p := range pairs {
		if (key.kind == queueKindQueue && p.queue == key) || (key.kind == queueKindExchange && p.exchange == key) {
			out = append(out, p)
		}
	}
	return out
}

func emptyQueueTimeline(buckets []smBucket) QueueTimeline {
	n := len(buckets)
	t := QueueTimeline{Times: make([]int64, n), Seconds: make([]float64, n), Publish: make([]*float64, n),
		Process: make([]float64, n), ProcessErrors: make([]float64, n), Ready: make([]*float64, n),
		Unacked: make([]*float64, n), Consumers: make([]*float64, n), TimeInQueueSamples: make([]int, n),
		Latency: []ChartSeries{}, TimeInQueue: []ChartSeries{}}
	for i, b := range buckets {
		t.Times[i] = b.startMs
		t.Seconds[i] = float64(b.endMs-b.startMs) / 1000
	}
	return t
}

// queueTimeline builds the charts' series of one row. Pure, for tests.
func queueTimeline(as queueAssembly, acc *queueAcc, row QueueRow, patch *QueueLinkPatch, pairs []queuePair, unit string) QueueTimeline {
	t := emptyQueueTimeline(as.buckets)
	n := len(as.buckets)
	t.Process = perSecond(acc.process, as.buckets)
	t.ProcessErrors = perSecond(acc.errors, as.buckets)

	// Published: the row's own producers, else the producers the traces tie to it, each at its
	// share of its messages.
	addPublish := func(i int, v float64) {
		if t.Publish[i] == nil {
			t.Publish[i] = floatPtr(0)
		}
		*t.Publish[i] += v
	}
	if row.Published > 0 {
		for i, v := range perSecond(acc.publish, as.buckets) {
			addPublish(i, v)
		}
	} else if patch != nil && len(patch.Producers) > 0 {
		for _, s := range patch.Producers {
			ex, ok := as.accs[queueKey{row.System, s.Via, queueKindOf(row.System, queueRoleProducer)}.String()]
			if !ok {
				continue
			}
			counts := ex.prodBuckets[serviceKey(s.Service, s.Namespace, s.Operation)]
			for i, v := range perSecond(counts, as.buckets) {
				addPublish(i, v*s.Share)
			}
		}
	}

	p50, p95 := make([]*float64, n), make([]*float64, n)
	for i, h := range acc.bucketH {
		if len(h) == 0 {
			continue
		}
		a, b, _ := h.quantiles(unit)
		p50[i], p95[i] = floatPtr(roundTo(a, 3)), floatPtr(roundTo(b, 3))
	}
	if row.Processed > 0 {
		t.Latency = []ChartSeries{{Name: "0.5", Values: p50}, {Name: "0.95", Values: p95}}
	}

	sum := func(dst []*float64, src []*float64) {
		for i := 0; i < n && i < len(src); i++ {
			if src[i] == nil {
				continue
			}
			if dst[i] == nil {
				dst[i] = floatPtr(0)
			}
			*dst[i] += *src[i]
		}
	}
	for _, in := range acc.brokerIns {
		sum(t.Ready, in.readySeries)
		sum(t.Unacked, in.unackedSeries)
		sum(t.Consumers, in.consumersSeries)
	}

	grid := timelineGrid(as.buckets)
	delays := make([][]float64, n)
	for _, p := range pairs {
		if i := grid.at(smPoint{startMs: p.atMs}); i >= 0 {
			delays[i] = append(delays[i], p.delayMs)
		}
	}
	tq50, tq95 := make([]*float64, n), make([]*float64, n)
	sampled := false
	for i, d := range delays {
		if tq := timeInQueue(d); tq != nil {
			tq50[i], tq95[i] = floatPtr(tq.P50Ms), floatPtr(tq.P95Ms)
			t.TimeInQueueSamples[i] = tq.Samples
			sampled = true
		}
	}
	if sampled {
		t.TimeInQueue = []ChartSeries{{Name: "0.5", Values: tq50}, {Name: "0.95", Values: tq95}}
	}
	return t
}

// handleQueueDetail serves GET /queues/{system}/{name}?kind=&from=&to=&environment=&tracesUid=
func (a *App) handleQueueDetail(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	key, ok := parseQueueRef(req)
	if !ok {
		http.Error(w, `{"error":"missing or invalid queue name"}`, http.StatusBadRequest)
		return
	}
	ctx := a.requestContext(req)
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if !a.settings.TracesDataSource.Allows(tracesUID) {
		tracesUID = ""
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("queuedetail", orgID, roundedUnix(from), roundedUnix(to), env, tracesUID, key.String())
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying the queue failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "queue-detail", "queue", key.name)
		var api *tempoAPI
		if tracesUID != "" {
			api = a.newTempoAPI(ctx, headers, tracesUID)
		}
		return a.queueDetail(ctx, a.queueProm(ctx), api, a.cachedOrDetectCapabilities(ctx), env, key, from, to, logger), nil
	})
}

// queueTraceSelectors match a queue's consumer spans (an exchange's producer spans, or a
// queue's producers when it has no consumer), by service, namespace and span name. ok is false
// when no span names the queue.
func (a *App) queueTraceSelectors(row QueueRow) (endpointSelectors, bool) {
	set, kind := row.Consumers, queueRoleConsumer
	if len(set) == 0 {
		set, kind = row.Producers, queueRoleProducer
	}
	if len(set) == 0 {
		return endpointSelectors{}, false
	}
	svcOf := func(s QueueService) string {
		m := fmt.Sprintf(`%s=%s`, a.otelCfg.TraceQL.ServiceName, traceQLQuote(s.Service))
		if s.Namespace != "" && a.otelCfg.TraceQL.ServiceNamespace != "" {
			m += fmt.Sprintf(` && %s=%s`, a.otelCfg.TraceQL.ServiceNamespace, traceQLQuote(s.Namespace))
		}
		return m
	}
	seenSvc := map[string]bool{}
	var svcs, eps []string
	for _, s := range set {
		sm := svcOf(s)
		if !seenSvc[sm] {
			seenSvc[sm] = true
			svcs = append(svcs, "("+sm+")")
		}
		eps = append(eps, fmt.Sprintf(`(%s && span:name=%s)`, sm, traceQLQuote(s.Operation)))
	}
	sort.Strings(svcs)
	sort.Strings(eps)
	return endpointSelectors{
		svc: "(" + strings.Join(svcs, " || ") + ")",
		ep:  "span:kind=" + kind + " && (" + strings.Join(eps, " || ") + ")",
	}, true
}

// handleQueueTraces serves GET /queues/{system}/{name}/traces?kind=&from=&to=&environment=&tracesUid=&status=&order=&minMs=
// The newest or slowest consumer spans of the queue (producer spans for an exchange), as the
// endpoint page lists requests.
func (a *App) handleQueueTraces(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	key, ok := parseQueueRef(req)
	if !ok {
		http.Error(w, `{"error":"missing or invalid queue name"}`, http.StatusBadRequest)
		return
	}
	ctx := a.requestContext(req)
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	unavailable := func(note string) EndpointTracesResponse {
		return EndpointTracesResponse{Mode: "unavailable", Note: note, Points: []EndpointTracePoint{}, Traces: []EndpointTraceRow{}}
	}
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, unavailable("traces datasource not configured"))
		return
	}
	status := req.URL.Query().Get("status")
	if status != "error" && status != "ok" {
		status = ""
	}
	order := parseTraceOrder(req.URL.Query())
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("queuetraces", orgID, roundedUnix(from), roundedUnix(to), env, tracesUID, key.String(), status, order.key())
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying the queue's traces failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "queue-traces", "queue", key.name)
		api := a.newTempoAPI(ctx, headers, tracesUID)
		if api == nil {
			return unavailable("traces datasource not configured"), nil
		}
		snap := a.queueSnapshot(ctx, a.queueProm(ctx), a.cachedOrDetectCapabilities(ctx), env, from, to, logger)
		as := a.assembleQueues(snap, env)
		row, found := as.row(key)
		if !found {
			return unavailable("No span names this queue in the window."), nil
		}
		sel, ok := a.queueTraceSelectors(row)
		if !ok {
			return unavailable("No producer or consumer span names this queue in the window, so there are no traces to show."), nil
		}
		tctx, cancel := context.WithTimeout(ctx, endpointTracesLimit)
		defer cancel()
		return a.traceList(tctx, api, sel, status, order, from, to, logger), nil
	})
}
