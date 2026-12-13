package plugin

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// Queue links: which producer reached which queue, and how long messages waited in it. When
// the trace context travels with the message (OpenTelemetry's messaging instrumentations put it
// in the message headers), the consumer span is a child of the producer span, in the same
// trace. One TraceQL search with the union operator returns both spans of such pairs:
//
//	{span:kind=producer && span.messaging.system != nil} &> {span:kind=consumer && span.messaging.system != nil}
//
// A consumer's start minus its producer's start is the message's time in the queue (both
// start times come from the services' clocks, so skew between hosts shows up; a negative gap
// counts as 0). Search returns a sample of the traces, so everything here is labelled as from
// sampled traces: the time in queue, and for a RabbitMQ queue its producers (their exact
// publish rates come from span metrics; the part of each producer's messages that went to
// this queue is the sampled share).

const (
	queueLinkSlices   = 6
	queueLinkPerSlice = 50
	// queueLinkSpans caps the spans per trace: a fan-out publishes to many queues at once.
	queueLinkSpans = 20
	// queueLinkQuietNames caps the consumers of quiet queues searched for on their own, so a
	// queue with a few messages a day still gets its producers.
	queueLinkQuietNames = 30
	queueLinkQuietLimit = 50
	// queueLinkQuietCount: a queue with fewer processed messages than this in the window is
	// quiet (the sliced searches may not meet it).
	queueLinkQuietCount = 1000
	queueLinksTimeout   = 20 * time.Second
	// queueRoutingKeys caps the routing keys a queue lists.
	queueRoutingKeys = 5
)

var queuePairSelect = strings.Join([]string{
	"span:name", "span:kind", "span:parentID", "resource.service.name", "resource.service.namespace",
	"span.messaging.system", "span.messaging.destination.name",
	"span.messaging.rabbitmq.routing_key", "span.messaging.rabbitmq.destination.routing_key",
}, ", ")

// queuePairQuery finds producer spans with a consumer child, both spans returned. consumerExtra
// narrows the consumers (a selector without braces). Pure.
func queuePairQuery(consumerExtra string) string {
	c := "span:kind=consumer && span.messaging.system != nil"
	if consumerExtra != "" {
		c += " && (" + consumerExtra + ")"
	}
	return "{span:kind=producer && span.messaging.system != nil} &> {" + c + "} | select(" + queuePairSelect + ")"
}

// consumerNamesSelector matches consumer spans by name. Pure.
func consumerNamesSelector(names []string) string {
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, "span:name="+traceQLQuote(n))
	}
	return strings.Join(parts, " || ")
}

// queuePair is one delivery: its producer span and the consumer span that processed it. A
// message routed to several queues (a fanout or topic exchange) is one producer span with a
// consumer child in each.
type queuePair struct {
	traceID    string
	consSpanID string
	prodSpanID string
	atMs       int64
	delayMs    float64
	// The producer's service, namespace and span name, and the destination it named.
	prodSvc, prodNs, prodOp string
	exchange                queueKey
	// The consumer's, and the queue it read.
	consSvc, consNs, consOp string
	queue                   queueKey
	routingKey              string
	// sliced is set for pairs from the searches spread over the window: an unbiased sample,
	// which the producers' shares are counted from.
	sliced bool
}

func trimSpanID(id string) string { return strings.TrimLeft(strings.ToLower(id), "0") }

// queuePairs finds the producer/consumer pairs in search results: a consumer whose parent is
// a producer of the same span set. Pure.
func queuePairs(traces []tempoTrace) []queuePair {
	var out []queuePair
	for _, tr := range traces {
		producers := map[string]tempoSpan{}
		for _, sp := range tr.Spans {
			if sp.Attrs["kind"] == queueRoleProducer {
				producers[trimSpanID(sp.SpanID)] = sp
			}
		}
		for _, c := range tr.Spans {
			if c.Attrs["kind"] != queueRoleConsumer {
				continue
			}
			parent := c.Attrs["span:parentID"]
			if parent == "" {
				parent = c.Attrs["parentID"]
			}
			p, ok := producers[trimSpanID(parent)]
			if !ok {
				continue
			}
			system := spanAttr(c, "messaging.system")
			if system == "" {
				system = spanAttr(p, "messaging.system")
			}
			rk := spanAttr(c, "messaging.rabbitmq.routing_key")
			if rk == "" {
				rk = spanAttr(c, "messaging.rabbitmq.destination.routing_key")
			}
			pSystem := spanAttr(p, "messaging.system")
			if pSystem == "" {
				pSystem = system
			}
			out = append(out, queuePair{
				traceID: tr.TraceID, consSpanID: c.SpanID, prodSpanID: p.SpanID,
				atMs:    int64(p.StartMs),
				delayMs: math.Max(0, c.StartMs-p.StartMs),
				prodSvc: spanAttr(p, "service.name"), prodNs: spanAttr(p, "service.namespace"), prodOp: p.Name,
				exchange: queueKey{system: pSystem, kind: queueKindOf(pSystem, queueRoleProducer),
					name: queueDestination(pSystem, queueRoleProducer, spanAttr(p, "messaging.destination.name"), p.Name)},
				consSvc: spanAttr(c, "service.name"), consNs: spanAttr(c, "service.namespace"), consOp: c.Name,
				queue: queueKey{system: system, kind: queueKindQueue,
					name: queueDestination(system, queueRoleConsumer, spanAttr(c, "messaging.destination.name"), c.Name)},
				routingKey: rk,
			})
		}
	}
	return out
}

// queueLinkData is what the trace search found.
type queueLinkData struct {
	from, to time.Time
	traces   int
	pairs    []queuePair
	// failed: no search answered; partial: some did not, so the sample misses their part.
	failed, partial bool
}

// quietConsumers are the consumer span names of the quiet queues, at most queueLinkQuietNames.
func quietConsumers(rows []QueueRow) []string {
	seen := map[string]bool{}
	var names []string
	for _, r := range rows {
		if r.Kind != queueKindQueue || r.Processed <= 0 || r.Processed >= queueLinkQuietCount {
			continue
		}
		for _, c := range r.Consumers {
			if !seen[c.Operation] && len(names) < queueLinkQuietNames {
				seen[c.Operation] = true
				names = append(names, c.Operation)
			}
		}
	}
	sort.Strings(names)
	return names
}

// queueLinks searches the traces of [from, to] (its last day for a long window) for pairs: the
// window in queueLinkSlices slices at once, so the sample covers all of it, plus one search for
// the consumers of the quiet queues and of targeted (one queue's page), which the slices may not
// meet. Pairs are kept when their consumer or producer is one of the rows', so they belong to
// the environment the rows were read for.
func (a *App) queueLinks(ctx context.Context, api *tempoAPI, as queueAssembly, from, to time.Time, targeted []string, logger log.Logger) queueLinkData {
	tFrom, tTo, _, ok := narrowTraceList(from, to, time.Now())
	if !ok {
		return queueLinkData{}
	}
	data := queueLinkData{from: tFrom, to: tTo}
	ctx, cancel := context.WithTimeout(ctx, queueLinksTimeout)
	defer cancel()
	type search struct {
		query    string
		from, to time.Time
		limit    int
		sliced   bool
	}
	var searches []search
	slice := tTo.Sub(tFrom) / queueLinkSlices
	if slice < time.Second {
		slice = tTo.Sub(tFrom)
	}
	for start := tFrom; start.Before(tTo); start = start.Add(slice) {
		end := start.Add(slice)
		if end.After(tTo) {
			end = tTo
		}
		searches = append(searches, search{queuePairQuery(""), start, end, queueLinkPerSlice, true})
	}
	names := quietConsumers(as.rows)
	for _, n := range targeted {
		if !containsString(names, n) && len(names) < 2*queueLinkQuietNames {
			names = append(names, n)
		}
	}
	if len(names) > 0 {
		searches = append(searches, search{queuePairQuery(consumerNamesSelector(names)), tFrom, tTo, queueLinkQuietLimit, false})
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var pairs []queuePair
	seenSpan := map[string]bool{}
	failures := 0
	traces := map[string]bool{}
	for _, s := range searches {
		wg.Add(1)
		go func(s search) {
			defer wg.Done()
			found, err := api.search(ctx, s.query, s.from, s.to, s.limit, queueLinkSpans)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				logger.Warn("queue link search failed", "error", err)
				failures++
				return
			}
			for _, p := range queuePairs(found) {
				traces[p.traceID] = true
				k := p.traceID + "/" + p.consSpanID
				if seenSpan[k] {
					continue
				}
				seenSpan[k] = true
				p.sliced = s.sliced
				pairs = append(pairs, p)
			}
		}(s)
	}
	wg.Wait()
	data.failed = failures == len(searches)
	data.partial = failures > 0 && !data.failed
	data.traces = len(traces)
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].atMs != pairs[j].atMs {
			return pairs[i].atMs < pairs[j].atMs
		}
		return pairs[i].traceID+pairs[i].consSpanID < pairs[j].traceID+pairs[j].consSpanID
	})
	data.pairs = keepRowPairs(pairs, as.rows)
	return data
}

// keepRowPairs keeps the pairs whose consumer or producer appears in the rows (all of them when
// there are no rows to go by). Pure.
func keepRowPairs(pairs []queuePair, rows []QueueRow) []queuePair {
	known := map[string]bool{}
	for _, r := range rows {
		for _, s := range r.Consumers {
			known["c"+serviceKey(s.Service, s.Namespace, s.Operation)] = true
		}
		for _, s := range r.Producers {
			known["p"+serviceKey(s.Service, s.Namespace, s.Operation)] = true
		}
	}
	if len(known) == 0 {
		return pairs
	}
	out := pairs[:0:0]
	for _, p := range pairs {
		if known["c"+serviceKey(p.consSvc, p.consNs, p.consOp)] || known["p"+serviceKey(p.prodSvc, p.prodNs, p.prodOp)] {
			out = append(out, p)
		}
	}
	return out
}

// timeInQueue sums up delays. Nil without any. Pure.
func timeInQueue(delays []float64) *QueueTimeInQueue {
	if len(delays) == 0 {
		return nil
	}
	v := append([]float64(nil), delays...)
	sort.Float64s(v)
	rank := func(q float64) float64 {
		i := int(math.Ceil(q*float64(len(v)))) - 1
		if i < 0 {
			i = 0
		}
		return roundTo(v[i], 2)
	}
	return &QueueTimeInQueue{P50Ms: rank(0.5), P95Ms: rank(0.95), MaxMs: roundTo(v[len(v)-1], 2), Samples: len(v)}
}

// QueueLinkPatch is what the traces add to one row of the list.
type QueueLinkPatch struct {
	System string `json:"system"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	// TimeInQueue is from the sampled pairs that reached this queue.
	TimeInQueue *QueueTimeInQueue `json:"timeInQueue,omitempty"`
	// Producers and PublishRate replace the row's for a queue no producer span names (RabbitMQ):
	// the producers the traces tie to it, their exact rate times their sampled share.
	Producers        []QueueService `json:"producers,omitempty"`
	PublishRate      *float64       `json:"publishRate,omitempty"`
	PublishEstimated bool           `json:"publishEstimated,omitempty"`
	RoutingKeys      []string       `json:"routingKeys,omitempty"`
	// RoutesTo are the queues an exchange was seen routing to. Folded is set when every
	// producer of the exchange was seen reaching a queue: the queue rows then show it.
	RoutesTo []string `json:"routesTo,omitempty"`
	Folded   bool     `json:"folded,omitempty"`
}

// QueueLinksResponse is the /queues/links payload.
type QueueLinksResponse struct {
	// Mode is "traces", or "unavailable" without a traces datasource or an answer.
	Mode string `json:"mode"`
	Note string `json:"note,omitempty"`
	// From and To (unix ms) are the part of the window the search covered.
	From    int64            `json:"from"`
	To      int64            `json:"to"`
	Traces  int              `json:"traces"`
	Pairs   int              `json:"pairs"`
	Patches []QueueLinkPatch `json:"patches"`
	// Partial is set when some of the searches did not answer: the sample misses their part.
	Partial bool `json:"partial,omitempty"`
}

func (r QueueLinksResponse) uncacheable() bool { return r.Mode != "traces" || r.Partial }

// queueLinkPatches works out what the pairs add to the rows. A producer's share of a queue is
// the part of its messages (producer spans) that reached the queue: a message a fanout or
// topic exchange routes to several queues counts whole in each. Pure.
func queueLinkPatches(rows []QueueRow, pairs []queuePair) []QueueLinkPatch {
	byKey := map[string]QueueRow{}
	for _, r := range rows {
		byKey[queueKey{r.System, r.Name, r.Kind}.String()] = r
	}
	type prodAgg struct {
		svc, ns, op string
		exchange    queueKey
		// msgs are the producer's messages that reached the queue; sliced those of them from the
		// sliced searches.
		msgs, sliced map[string]bool
	}
	type queueAgg struct {
		delays []float64
		prods  map[string]*prodAgg
		keys   map[string]int
	}
	queues := map[string]*queueAgg{}
	// A producer's messages, from the sliced searches when it has any there (the unbiased
	// sample), else from every search.
	prodTotal, prodSliced := map[string]map[string]bool{}, map[string]map[string]bool{}
	mark := func(m map[string]map[string]bool, k, msg string) {
		if m[k] == nil {
			m[k] = map[string]bool{}
		}
		m[k][msg] = true
	}
	routes := map[string]map[string]bool{}
	reached := map[string]bool{}
	for _, p := range pairs {
		qk := p.queue.String()
		q, ok := queues[qk]
		if !ok {
			q = &queueAgg{prods: map[string]*prodAgg{}, keys: map[string]int{}}
			queues[qk] = q
		}
		q.delays = append(q.delays, p.delayMs)
		pk := serviceKey(p.prodSvc, p.prodNs, p.prodOp)
		pa, ok := q.prods[pk]
		if !ok {
			pa = &prodAgg{svc: p.prodSvc, ns: p.prodNs, op: p.prodOp, exchange: p.exchange, msgs: map[string]bool{}, sliced: map[string]bool{}}
			q.prods[pk] = pa
		}
		msg := p.traceID + "/" + trimSpanID(p.prodSpanID)
		pa.msgs[msg] = true
		if p.sliced {
			pa.sliced[msg] = true
			mark(prodSliced, pk, msg)
		}
		mark(prodTotal, pk, msg)
		reached[pk] = true
		if p.routingKey != "" {
			q.keys[p.routingKey]++
		}
		ek := p.exchange.String()
		if routes[ek] == nil {
			routes[ek] = map[string]bool{}
		}
		routes[ek][p.queue.name] = true
	}
	// The exact rate of a producer, from the row of the destination it names.
	producerRate := func(exchange queueKey, pk string) (QueueService, bool) {
		r, ok := byKey[exchange.String()]
		if !ok {
			return QueueService{}, false
		}
		for _, s := range r.Producers {
			if serviceKey(s.Service, s.Namespace, s.Operation) == pk {
				return s, true
			}
		}
		return QueueService{}, false
	}
	var out []QueueLinkPatch
	for _, r := range rows {
		k := queueKey{r.System, r.Name, r.Kind}.String()
		patch := QueueLinkPatch{System: r.System, Name: r.Name, Kind: r.Kind}
		changed := false
		if q, ok := queues[k]; ok && r.Kind == queueKindQueue {
			patch.TimeInQueue = timeInQueue(q.delays)
			patch.RoutingKeys = topKeys(q.keys, queueRoutingKeys)
			changed = true
			if r.Published <= 0 && len(q.prods) > 0 {
				var rate float64
				queueMsgs := 0
				for _, pa := range q.prods {
					queueMsgs += len(pa.msgs)
				}
				prods := make([]QueueService, 0, len(q.prods))
				for pk, pa := range q.prods {
					share := float64(len(pa.msgs)) / float64(len(prodTotal[pk]))
					if n := len(prodSliced[pk]); n > 0 {
						share = float64(len(pa.sliced)) / float64(n)
					}
					s, known := producerRate(pa.exchange, pk)
					if !known {
						s = QueueService{Service: pa.svc, Namespace: pa.ns, Operation: pa.op}
					}
					// A quiet queue met only by its own search: the sliced sample of the producer's
					// messages has none of it, which says its share is small, not 0. Its consumers'
					// exact count says how small: the queue's processed messages, this producer's
					// part of them by the pairs.
					quiet := len(pa.sliced) == 0 && len(prodSliced[pk]) > 0
					if quiet && r.Processed > 0 && s.Count > 0 {
						share = math.Min(1, r.Processed*float64(len(pa.msgs))/float64(queueMsgs)/s.Count)
					}
					s.Via = pa.exchange.name
					s.Share = roundTo(share, 6)
					s.Rate *= share
					s.Count *= share
					s.Errors *= share
					if share < 0.999 || quiet {
						patch.PublishEstimated = true
					}
					rate += s.Rate
					prods = append(prods, s)
				}
				sort.Slice(prods, func(i, j int) bool {
					if prods[i].Rate != prods[j].Rate {
						return prods[i].Rate > prods[j].Rate
					}
					return prods[i].Service+prods[i].Operation < prods[j].Service+prods[j].Operation
				})
				patch.Producers = prods
				patch.PublishRate = floatPtr(rate)
			}
		}
		if dests, ok := routes[k]; ok && r.Kind == queueKindExchange {
			for d := range dests {
				patch.RoutesTo = append(patch.RoutesTo, d)
			}
			sort.Strings(patch.RoutesTo)
			patch.Folded = len(r.Producers) > 0
			for _, s := range r.Producers {
				if !reached[serviceKey(s.Service, s.Namespace, s.Operation)] {
					patch.Folded = false
				}
			}
			changed = true
		}
		if changed {
			out = append(out, patch)
		}
	}
	return out
}

// applyQueueLinks puts the patches into the rows (as the list page does), dropping folded
// exchanges. Pure.
func applyQueueLinks(rows []QueueRow, patches []QueueLinkPatch) []QueueRow {
	byKey := map[string]QueueLinkPatch{}
	for _, p := range patches {
		byKey[queueKey{p.System, p.Name, p.Kind}.String()] = p
	}
	out := make([]QueueRow, 0, len(rows))
	for _, r := range rows {
		p, ok := byKey[queueKey{r.System, r.Name, r.Kind}.String()]
		if !ok {
			out = append(out, r)
			continue
		}
		if p.Folded {
			continue
		}
		out = append(out, applyQueuePatch(r, p))
	}
	return out
}

// linksResponse is the payload of a search.
func linksResponse(data queueLinkData, rows []QueueRow) QueueLinksResponse {
	resp := QueueLinksResponse{Mode: "traces", From: data.from.UnixMilli(), To: data.to.UnixMilli(), Traces: data.traces,
		Pairs: len(data.pairs), Patches: queueLinkPatches(rows, data.pairs)}
	if resp.Patches == nil {
		resp.Patches = []QueueLinkPatch{}
	}
	if data.from.IsZero() {
		resp.Mode, resp.Note = "unavailable", "No traces are kept this far back."
		resp.From, resp.To = 0, 0
	} else if data.failed {
		resp.Mode, resp.Note = "unavailable", "Tempo did not answer the trace search"
	} else if data.partial {
		resp.Partial, resp.Note = true, "Tempo did not answer part of the trace search: the sample is partial"
	}
	return resp
}

// handleQueueLinks serves GET /queues/links?from=&to=&environment=&tracesUid=
func (a *App) handleQueueLinks(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, QueueLinksResponse{Mode: "unavailable", Note: "traces datasource not configured", Patches: []QueueLinkPatch{}})
		return
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("queuelinks", orgID, roundedUnix(from), roundedUnix(to), env, tracesUID)
	headers := req.Header
	a.writeCached(ctx, w, ck, "searching queue traces failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "queue-links")
		api := a.newTempoAPI(ctx, headers, tracesUID)
		if api == nil {
			return QueueLinksResponse{Mode: "unavailable", Note: "traces datasource not configured", Patches: []QueueLinkPatch{}}, nil
		}
		snap := a.queueSnapshot(ctx, a.queueProm(ctx), a.cachedOrDetectCapabilities(ctx), env, from, to, logger)
		as := a.assembleQueues(snap, env)
		return linksResponse(a.queueLinks(ctx, api, as, from, to, nil, logger), as.rows), nil
	})
}
