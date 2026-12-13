package plugin

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The Queues page: the message queues the services publish to and consume from, in the manner
// of an APM tool's data-streams view. One row per queue (or per exchange no consumer was seen
// to read from), from three sources:
//
//   - span metrics (exact, every span): the producers' and consumers' rates, the consumers'
//     errors and durations, which services publish and consume;
//   - the broker's own metrics when it exports them (RabbitMQ's Prometheus plugin): messages
//     ready and unacknowledged, and consumers, per queue;
//   - sampled traces (queues_links.go): which producer reached which queue, through which
//     exchange, and how long the message waited in the queue (a consumer span is the child of
//     its producer span when the context travels with the message).
//
// The span-metric and broker queries are a handful of requests for every queue at once,
// shared by the list, the queue page and a service's Queues section (spanMetricsAnswers).

// QueueService is a service publishing to or consuming from a queue.
type QueueService struct {
	Service   string `json:"service"`
	Namespace string `json:"namespace,omitempty"`
	// Operation is the span name, e.g. "publish orders" or "orders process".
	Operation string `json:"operation"`
	// Rate is spans per second over the window; Count the spans in it.
	Rate      float64 `json:"rate"`
	Count     float64 `json:"count"`
	Errors    float64 `json:"errors"`
	ErrorRate float64 `json:"errorRate"`
	// P95Ms is a consumer's processing time p95.
	P95Ms float64 `json:"p95Ms,omitempty"`
	// Via is the exchange (or other destination) a producer publishes through, and Share the
	// part of its traced messages that reached this queue: both from sampled traces.
	Via   string  `json:"via,omitempty"`
	Share float64 `json:"share,omitempty"`
}

// QueueBrokerInstance is one broker's copy of a queue (the same name can exist on several
// brokers or virtual hosts).
type QueueBrokerInstance struct {
	// Broker names the broker from its metrics' labels (cluster and broker name).
	Broker  string  `json:"broker"`
	Vhost   string  `json:"vhost,omitempty"`
	Ready   float64 `json:"ready"`
	Unacked float64 `json:"unacked"`
	Backlog float64 `json:"backlog"`
	// Consumers is the count at the window's end, ConsumersSeen the most at any step of it.
	Consumers     float64 `json:"consumers"`
	ConsumersSeen float64 `json:"consumersSeen"`
	// ConsumersUnknown: the broker reported no consumer count for the queue in the window (its
	// consumers gauge is not scraped), so Consumers is 0 for want of one, not a count.
	ConsumersUnknown bool `json:"consumersUnknown,omitempty"`
	// OldestAgeSec is how long the oldest message has waited, when publishers set a timestamp.
	OldestAgeSec *float64 `json:"oldestAgeSec,omitempty"`
	Growing      bool     `json:"growing"`
	// Scoped is false when the broker's metrics could not be tied to the environment asked for.
	Scoped bool `json:"scoped"`
}

// QueueBroker sums a queue's broker instances.
type QueueBroker struct {
	Ready         float64 `json:"ready"`
	Unacked       float64 `json:"unacked"`
	Backlog       float64 `json:"backlog"`
	Consumers     float64 `json:"consumers"`
	ConsumersSeen float64 `json:"consumersSeen"`
	// ConsumersUnknown: an instance's consumer count is unknown (QueueBrokerInstance), so
	// Consumers counts the others only.
	ConsumersUnknown bool     `json:"consumersUnknown,omitempty"`
	OldestAgeSec     *float64 `json:"oldestAgeSec,omitempty"`
	Growing          bool     `json:"growing"`
	// BacklogSeries is ready + unacked at the end of each bucket (null where unknown).
	BacklogSeries []*float64            `json:"backlogSeries"`
	Instances     []QueueBrokerInstance `json:"instances"`
}

// QueueState is a condition a queue is in, for the pills.
type QueueState struct {
	// Kind is no-consumers, backlog-growing or errors.
	Kind string `json:"kind"`
	// Severity is critical, warning or info.
	Severity string `json:"severity"`
	Detail   string `json:"detail"`
}

const (
	queueStateNoConsumers    = "no-consumers"
	queueStateBacklogGrowing = "backlog-growing"
	queueStateErrors         = "errors"
	// queueStateDeadLetters: a dead-letter queue holds messages, each one a consumer gave up on.
	queueStateDeadLetters = "dead-letters"
)

// QueueTimeInQueue is how long messages waited between being published and a consumer starting
// on them, from producer/consumer span pairs in sampled traces.
type QueueTimeInQueue struct {
	P50Ms   float64 `json:"p50Ms"`
	P95Ms   float64 `json:"p95Ms"`
	MaxMs   float64 `json:"maxMs"`
	Samples int     `json:"samples"`
}

// QueueRow is one row of the Queues page.
type QueueRow struct {
	System string `json:"system"`
	Name   string `json:"name"`
	// Kind is "queue" (where consumers read) or "exchange" (a RabbitMQ producer's destination).
	Kind string `json:"kind"`
	// PublishRate is messages published per second: producer spans that name this destination
	// (exact), or for a RabbitMQ queue the producers sampled traces tie to it (PublishEstimated
	// when some of them also feed other queues).
	PublishRate      float64 `json:"publishRate"`
	Published        float64 `json:"published"`
	PublishEstimated bool    `json:"publishEstimated,omitempty"`
	ProcessRate      float64 `json:"processRate"`
	Processed        float64 `json:"processed"`
	ProcessErrors    float64 `json:"processErrors"`
	// ProcessErrorRate is a percentage.
	ProcessErrorRate float64        `json:"processErrorRate"`
	ProcessP50Ms     float64        `json:"processP50Ms"`
	ProcessP95Ms     float64        `json:"processP95Ms"`
	Producers        []QueueService `json:"producers"`
	Consumers        []QueueService `json:"consumers"`
	// PublishSeries and ProcessSeries are per second per bucket (the response's Times).
	PublishSeries []float64         `json:"publishSeries"`
	ProcessSeries []float64         `json:"processSeries"`
	Broker        *QueueBroker      `json:"broker,omitempty"`
	TimeInQueue   *QueueTimeInQueue `json:"timeInQueue,omitempty"`
	States        []QueueState      `json:"states"`
	// Role is "dead-letter" or "retry" for a queue whose name says it holds another queue's
	// failed or delayed messages, and Source names that queue. Both empty otherwise.
	Role   string `json:"role,omitempty"`
	Source string `json:"source,omitempty"`
}

// QueuesResponse is the /queues payload.
type QueuesResponse struct {
	Queues []QueueRow `json:"queues"`
	// Times are the buckets' starts (unix ms) the series cover, Seconds their lengths.
	Times   []int64   `json:"times"`
	Seconds []float64 `json:"seconds"`
	StepMs  int64     `json:"stepMs"`
	// BrokerScope says how the broker's metrics relate to the environment asked for: "all" (no
	// environment asked for), "environment" (tied to it), "unscoped" (matched by queue name on
	// every broker) or "" (no broker metrics).
	BrokerScope string `json:"brokerScope"`
	Note        string `json:"note,omitempty"`
	// Incomplete names the sources that did not answer: "span metrics", "broker".
	Incomplete []string `json:"incomplete,omitempty"`
}

// uncacheable keeps a partial answer out of the response cache.
func (r QueuesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// queueSnapshot is what the queries returned for one window: the source of the list, a
// queue's page and a service's section.
type queueSnapshot struct {
	plan       smPlan
	unit       string
	calls      []smSeries
	latency    []smSeries
	broker     brokerSnapshot
	incomplete []string
}

// queueSpanQueries are the span-metric queries: every producer and consumer span by service,
// span name, messaging system and destination, and the consumers' durations.
func (a *App) queueSpanQueries(caps queries.Capabilities, env string) []smQuery {
	l, kinds := a.otelCfg.Labels, a.otelCfg.SpanKinds
	envFilter := ""
	if m := envMatcher(l.DeploymentEnv, env); m != "" {
		envFilter = ", " + m
	}
	all := fmt.Sprintf(`%s=~"%s|%s"%s`, l.SpanKind, kinds.Producer, kinds.Consumer, envFilter)
	consumers := fmt.Sprintf(`%s="%s"%s`, l.SpanKind, kinds.Consumer, envFilter)
	return []smQuery{
		{key: "qCalls", batch: "queues", metric: caps.SpanMetrics.CallsMetric, filter: all,
			by: []string{l.ServiceName, l.ServiceNamespace, l.SpanName, l.SpanKind, l.MessagingSystem, l.MessagingDestination, l.StatusCode}},
		{key: "qLatency", batch: "queues", metric: caps.SpanMetrics.DurationMetric, filter: consumers,
			by: []string{l.ServiceName, l.ServiceNamespace, l.SpanName, l.MessagingSystem, l.MessagingDestination, l.Le}},
	}
}

// queueProm is the request's metrics client, nil when there is none.
func (a *App) queueProm(ctx context.Context) promQuerier {
	if c := a.prom(ctx); c != nil {
		return c.WithMaxResponseBytes(spanMetricsMaxResponse)
	}
	return nil
}

// queueSnapshot runs the span-metric and broker queries for [from, to] in parallel.
func (a *App) queueSnapshot(ctx context.Context, prom promQuerier, caps queries.Capabilities, env string, from, to time.Time, logger log.Logger) queueSnapshot {
	now := time.Now()
	if to.After(now) {
		to = now
	}
	snap := queueSnapshot{
		plan: planSpanMetrics(from, spanMetricsEnd(from, to, now), caps.SpanMetrics.Anchored),
		unit: caps.SpanMetrics.DurationUnit,
	}
	if prom == nil {
		snap.incomplete = []string{"span metrics", "broker"}
		return snap
	}
	var spansFailed bool
	var wg sync.WaitGroup
	if spanMetricsDetected(caps) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, failed := runSpanMetricQueries(ctx, prom, a.queueSpanQueries(caps, env), snap.plan, logger)
			snap.calls, snap.latency = data["qCalls"], data["qLatency"]
			spansFailed = len(failed) > 0
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		snap.broker = a.queryBroker(ctx, prom, env, snap.plan, logger)
	}()
	wg.Wait()
	if spansFailed {
		snap.incomplete = append(snap.incomplete, "span metrics")
	}
	if snap.broker.failed {
		snap.incomplete = append(snap.incomplete, "broker")
	}
	return snap
}

// queueAcc collects one row while the series are read.
type queueAcc struct {
	row       QueueRow
	producers map[string]*QueueService
	consumers map[string]*QueueService
	consHist  map[string]histogram
	hist      histogram
	publish   []float64
	process   []float64
	errors    []float64
	bucketH   []histogram
	// prodBuckets are each producer's spans per bucket, for the producers of a queue that only
	// traces tie to it (the queue page's publish chart).
	prodBuckets map[string][]float64
	// consBuckets, consErrBuckets and consBucketH are each consumer operation's spans, failed
	// spans and durations per bucket, until countProcessed picks the ones the row adds up.
	consBuckets    map[string][]float64
	consErrBuckets map[string][]float64
	consBucketH    map[string][]histogram
	brokerIns      []*brokerInstance
}

// countProcessed adds the consumers up into the row's processed messages, failures, series and
// durations: each consumer service once, by the operation processingOperations picks. A
// service can record two consumer spans per message (a Kafka client's "orders receive" around
// the poll and "orders process" around the handler); adding up both counted its messages twice.
func (q *queueAcc) countProcessed() {
	for _, k := range processingOperations(q.consumers) {
		sv := q.consumers[k]
		q.row.Processed += sv.Count
		q.row.ProcessErrors += sv.Errors
		addSeries(q.process, q.consBuckets[k])
		addSeries(q.errors, q.consErrBuckets[k])
		q.hist.merge(q.consHist[k])
		for i, h := range q.consBucketH[k] {
			if h == nil || i >= len(q.bucketH) {
				continue
			}
			if q.bucketH[i] == nil {
				q.bucketH[i] = histogram{}
			}
			q.bucketH[i].merge(h)
		}
	}
}

// processingOperations picks, for each consumer service (service and namespace), the operation
// whose spans count its messages: a process or deliver span, which messaging instrumentations
// record once per message, before a receive span, which can cover a batch, before any other
// span; the busiest of equals. An operation without spans in the window counts nothing and is
// passed over. It returns their keys, sorted. Pure.
func processingOperations(consumers map[string]*QueueService) []string {
	best := map[string]string{}
	for k, sv := range consumers {
		if sv.Count <= 0 {
			continue
		}
		svc := sv.Service + "\x00" + sv.Namespace
		if cur, ok := best[svc]; !ok || betterProcessingOperation(sv, consumers[cur]) {
			best[svc] = k
		}
	}
	keys := make([]string, 0, len(best))
	for _, k := range best {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func betterProcessingOperation(a, b *QueueService) bool {
	ra, rb := consumerOperationRank(a.Operation), consumerOperationRank(b.Operation)
	if ra != rb {
		return ra < rb
	}
	if a.Count != b.Count {
		return a.Count > b.Count
	}
	return a.Operation < b.Operation
}

// consumerOperationRank orders a consumer span name's operation: process and deliver first,
// then receive, then anything else. Pure.
func consumerOperationRank(spanName string) int {
	switch operationFromSpanName(spanName) {
	case "process", "deliver":
		return 0
	case "receive":
		return 1
	}
	return 2
}

// addSeries adds src to dst, bucket by bucket.
func addSeries(dst, src []float64) {
	for i, v := range src {
		if i < len(dst) {
			dst[i] += v
		}
	}
}

// merge adds o's buckets to h.
func (h histogram) merge(o histogram) {
	for le, v := range o {
		h[le] += v
	}
}

func serviceKey(service, namespace, operation string) string {
	return service + "\x00" + namespace + "\x00" + operation
}

// queueRole is a span kind label's role: producer or consumer.
func (a *App) queueRole(kind string) string {
	if kind == a.otelCfg.SpanKinds.Consumer {
		return queueRoleConsumer
	}
	return queueRoleProducer
}

// queueKeyOf is the row a span-metric series belongs to, and its role.
func (a *App) queueKeyOf(m map[string]string) (queueKey, string) {
	l := a.otelCfg.Labels
	role := a.queueRole(m[l.SpanKind])
	system := m[l.MessagingSystem]
	return queueKey{system: system, name: queueDestination(system, role, m[l.MessagingDestination], m[l.SpanName]), kind: queueKindOf(system, role)}, role
}

// queueAssembly is the rows of a snapshot with what the queue page needs on top.
type queueAssembly struct {
	rows    []QueueRow
	accs    map[string]*queueAcc
	buckets []smBucket
	scope   string
}

// assembleQueues turns a snapshot into rows. env is the environment asked for. Pure, for tests.
func (a *App) assembleQueues(s queueSnapshot, env string) queueAssembly {
	l := a.otelCfg.Labels
	buckets := s.plan.buckets()
	grid := timelineGrid(buckets)
	secs := s.plan.coveredSeconds()
	accs := map[string]*queueAcc{}
	acc := func(k queueKey) *queueAcc {
		q, ok := accs[k.String()]
		if !ok {
			q = &queueAcc{
				row:       QueueRow{System: k.system, Name: k.name, Kind: k.kind},
				producers: map[string]*QueueService{}, consumers: map[string]*QueueService{},
				consHist: map[string]histogram{}, hist: histogram{}, prodBuckets: map[string][]float64{},
				consBuckets: map[string][]float64{}, consErrBuckets: map[string][]float64{}, consBucketH: map[string][]histogram{},
				publish: make([]float64, len(buckets)), process: make([]float64, len(buckets)),
				errors: make([]float64, len(buckets)), bucketH: make([]histogram, len(buckets)),
			}
			accs[k.String()] = q
		}
		return q
	}
	svcOf := func(set map[string]*QueueService, m map[string]string) *QueueService {
		k := serviceKey(m[l.ServiceName], m[l.ServiceNamespace], m[l.SpanName])
		sv, ok := set[k]
		if !ok {
			sv = &QueueService{Service: m[l.ServiceName], Namespace: m[l.ServiceNamespace], Operation: m[l.SpanName]}
			set[k] = sv
		}
		return sv
	}
	for _, sr := range s.calls {
		k, role := a.queueKeyOf(sr.labels)
		if k.name == "" {
			continue
		}
		q := acc(k)
		failed := sr.labels[l.StatusCode] == a.otelCfg.StatusCodes.Error
		v := sr.total()
		if role == queueRoleProducer {
			sv := svcOf(q.producers, sr.labels)
			sv.Count += v
			q.row.Published += v
			if failed {
				sv.Errors += v
			}
			addPoints(q.publish, grid, sr.points)
			pk := serviceKey(sv.Service, sv.Namespace, sv.Operation)
			if q.prodBuckets[pk] == nil {
				q.prodBuckets[pk] = make([]float64, len(buckets))
			}
			addPoints(q.prodBuckets[pk], grid, sr.points)
			continue
		}
		// Per operation: the row adds up one operation per service (countProcessed).
		sv := svcOf(q.consumers, sr.labels)
		sv.Count += v
		ck := serviceKey(sv.Service, sv.Namespace, sv.Operation)
		if q.consBuckets[ck] == nil {
			q.consBuckets[ck] = make([]float64, len(buckets))
			q.consErrBuckets[ck] = make([]float64, len(buckets))
		}
		addPoints(q.consBuckets[ck], grid, sr.points)
		if failed {
			sv.Errors += v
			addPoints(q.consErrBuckets[ck], grid, sr.points)
		}
	}
	for _, sr := range s.latency {
		m := sr.labels
		k, _ := a.queueKeyOf(map[string]string{
			l.SpanKind: a.otelCfg.SpanKinds.Consumer, l.MessagingSystem: m[l.MessagingSystem],
			l.MessagingDestination: m[l.MessagingDestination], l.SpanName: m[l.SpanName],
		})
		q, ok := accs[k.String()]
		if !ok {
			continue
		}
		v := sr.total()
		sk := serviceKey(m[l.ServiceName], m[l.ServiceNamespace], m[l.SpanName])
		if q.consHist[sk] == nil {
			q.consHist[sk] = histogram{}
			q.consBucketH[sk] = make([]histogram, len(buckets))
		}
		q.consHist[sk].add(m[l.Le], v)
		bh := q.consBucketH[sk]
		for _, p := range sr.points {
			if i := grid.at(p); i >= 0 && i < len(bh) {
				if bh[i] == nil {
					bh[i] = histogram{}
				}
				bh[i].add(m[l.Le], p.value)
			}
		}
	}
	for _, q := range accs {
		q.countProcessed()
	}

	scope := s.broker.scopeFor(env)
	a.attachBroker(accs, s.broker, len(buckets), acc)

	rows := make([]QueueRow, 0, len(accs))
	for _, q := range accs {
		r := q.row
		r.PublishRate = r.Published / secs
		r.ProcessRate = r.Processed / secs
		r.ProcessErrorRate = pct(r.ProcessErrors, r.Processed)
		r.ProcessP50Ms, r.ProcessP95Ms, _ = q.hist.quantiles(s.unit)
		r.Producers = serviceList(q.producers, nil, secs, s.unit)
		r.Consumers = serviceList(q.consumers, q.consHist, secs, s.unit)
		r.PublishSeries = perSecond(q.publish, buckets)
		r.ProcessSeries = perSecond(q.process, buckets)
		if r.Kind == queueKindQueue {
			r.Role, r.Source = queueRole(r.Name)
		}
		r.States = queueStates(r)
		rows = append(rows, r)
	}
	sortQueueRows(rows)
	return queueAssembly{rows: rows, accs: accs, buckets: buckets, scope: scope}
}

// row is the assembled row of a key.
func (as queueAssembly) row(k queueKey) (QueueRow, bool) {
	for _, r := range as.rows {
		if (queueKey{r.System, r.Name, r.Kind}) == k {
			return r, true
		}
	}
	return QueueRow{}, false
}

// addPoints adds a series' points to per-bucket totals.
func addPoints(dst []float64, grid timelineGrid, pts []smPoint) {
	for _, p := range pts {
		if i := grid.at(p); i >= 0 && i < len(dst) {
			dst[i] += p.value
		}
	}
}

// perSecond divides per-bucket counts by the buckets' lengths.
func perSecond(counts []float64, buckets []smBucket) []float64 {
	out := make([]float64, len(counts))
	for i, c := range counts {
		if s := float64(buckets[i].endMs-buckets[i].startMs) / 1000; s > 0 {
			out[i] = roundTo(c/s, 6)
		}
	}
	return out
}

// serviceList turns per-service counts into rates, busiest first.
func serviceList(set map[string]*QueueService, hists map[string]histogram, secs float64, unit string) []QueueService {
	out := make([]QueueService, 0, len(set))
	for k, sv := range set {
		if sv.Count <= 0 {
			continue
		}
		s := *sv
		s.Rate = s.Count / secs
		s.ErrorRate = pct(s.Errors, s.Count)
		if h := hists[k]; h != nil {
			_, s.P95Ms, _ = h.quantiles(unit)
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Service+out[i].Operation < out[j].Service+out[j].Operation
	})
	return out
}

// queueStates are the conditions a row is in, worst first. Pure.
const (
	queueRoleDeadLetter = "dead-letter"
	queueRoleRetry      = "retry"
)

// A dead-letter or retry queue's name: the queue it serves, then a separator and the role's word
// (orders.dead-letter, orders_dlq, orders-retry), or the word first (dlq.orders).
var (
	reDeadLetterSuffix = regexp.MustCompile(`(?i)^(.+?)[._\-:]+(dead[._\-]?letters?|dlq|dlx|parking[._\-]?lot|parking|poison)$`)
	reDeadLetterPrefix = regexp.MustCompile(`(?i)^(dead[._\-]?letters?|dlq|dlx)[._\-:]+(.+)$`)
	reDeadLetterExact  = regexp.MustCompile(`(?i)^(dead[._\-]?letters?|dlq|dlx)$`)
	reRetrySuffix      = regexp.MustCompile(`(?i)^(.+?)[._\-:]+(retry|retries|retry[._\-]?\d+[smh]?|delayed|delay)$`)
)

// queueRole reads a queue's role from its name: "dead-letter" or "retry" with the queue it
// serves, or both empty.
func queueRole(name string) (role, source string) {
	if m := reDeadLetterSuffix.FindStringSubmatch(name); m != nil {
		return queueRoleDeadLetter, m[1]
	}
	if m := reDeadLetterPrefix.FindStringSubmatch(name); m != nil {
		return queueRoleDeadLetter, m[2]
	}
	if reDeadLetterExact.MatchString(name) {
		return queueRoleDeadLetter, ""
	}
	if m := reRetrySuffix.FindStringSubmatch(name); m != nil {
		return queueRoleRetry, m[1]
	}
	return "", ""
}

func queueStates(r QueueRow) []QueueState {
	states := []QueueState{}
	if b := r.Broker; b != nil && r.Role == queueRoleDeadLetter {
		// Nobody consumes a dead-letter queue: what matters is whether it holds anything, and
		// whether more arrived in the window (the consumer is failing now, not once).
		if b.Backlog > 0 {
			first, last := seriesEnds(b.BacklogSeries)
			whose := "a consumer"
			if r.Source != "" {
				whose = "the consumer of " + r.Source
			}
			st := QueueState{Kind: queueStateDeadLetters, Severity: "warning",
				Detail: fmt.Sprintf("%s %s gave up on, waiting to be looked at", messagesText(b.Backlog), whose)}
			if last > first {
				st.Severity = "critical"
				st.Detail += fmt.Sprintf("; %s arrived in the window", messagesText(last-first))
			}
			states = append(states, st)
		}
	} else if b := r.Broker; b != nil {
		expected := r.Processed > 0
		var waiting float64
		var where []string
		for _, in := range b.Instances {
			if in.ConsumersSeen > 0 {
				expected = true
			}
			// Without a consumers gauge the count reads 0: that says nothing about consumers.
			if in.Backlog > 0 && in.Consumers == 0 && !in.ConsumersUnknown {
				waiting += in.Backlog
				if in.Broker != "" {
					where = append(where, in.Broker)
				}
			}
		}
		if waiting > 0 {
			st := QueueState{Kind: queueStateNoConsumers, Severity: "info",
				Detail: fmt.Sprintf("%s waiting and no consumer; none was seen in the window either (normal for a dead-letter or parking queue)", messagesText(waiting))}
			if expected {
				st.Severity = "critical"
				st.Detail = fmt.Sprintf("%s waiting and no consumer, though the queue had consumers in the window", messagesText(waiting))
			}
			if len(where) > 0 && len(b.Instances) > 1 {
				st.Detail += " (on " + strings.Join(where, ", ") + ")"
			}
			// A retry queue has no consumer by design: its messages wait out their delay and go
			// back to the queue they came from.
			if r.Role != queueRoleRetry {
				states = append(states, st)
			}
		}
		if b.Growing {
			first, last := seriesEnds(b.BacklogSeries)
			states = append(states, QueueState{Kind: queueStateBacklogGrowing, Severity: "warning",
				Detail: fmt.Sprintf("Backlog rose from %s to %s over the window", messagesText(first), messagesText(last))})
		}
	}
	if r.ProcessErrors > 0 {
		sev := "info"
		switch {
		case r.ProcessErrorRate > 5:
			sev = "critical"
		case r.ProcessErrorRate > 1:
			sev = "warning"
		}
		states = append(states, QueueState{Kind: queueStateErrors, Severity: sev,
			Detail: fmt.Sprintf("%s of %s processed messages failed (%.2f%%)", countText(r.ProcessErrors), countText(r.Processed), r.ProcessErrorRate)})
	}
	sort.SliceStable(states, func(i, j int) bool { return severityRank(states[i].Severity) < severityRank(states[j].Severity) })
	return states
}

func countText(v float64) string {
	return fmt.Sprintf("%.0f", math.Round(v))
}

func messagesText(v float64) string {
	if math.Round(v) == 1 {
		return "1 message"
	}
	return countText(v) + " messages"
}

// seriesEnds is the first and last known value of a series.
func seriesEnds(s []*float64) (first, last float64) {
	seen := false
	for _, v := range s {
		if v == nil {
			continue
		}
		if !seen {
			first, seen = *v, true
		}
		last = *v
	}
	return first, last
}

// sortQueueRows puts the rows that need attention first, then the busiest. Pure.
func sortQueueRows(rows []QueueRow) {
	rank := func(r QueueRow) int {
		best := 3
		for _, s := range r.States {
			if s.Severity == "info" {
				continue
			}
			if v := severityRank(s.Severity); v < best {
				best = v
			}
		}
		return best
	}
	sort.SliceStable(rows, func(i, j int) bool {
		ri, rj := rank(rows[i]), rank(rows[j])
		if ri != rj {
			return ri < rj
		}
		ti, tj := rows[i].PublishRate+rows[i].ProcessRate, rows[j].PublishRate+rows[j].ProcessRate
		if ti != tj {
			return ti > tj
		}
		if rows[i].Name != rows[j].Name {
			return rows[i].Name < rows[j].Name
		}
		return rows[i].Kind < rows[j].Kind
	})
}

// queuesResponse is the list payload of an assembly.
func queuesResponse(s queueSnapshot, as queueAssembly) QueuesResponse {
	resp := QueuesResponse{Queues: as.rows, StepMs: s.plan.step.Milliseconds(), BrokerScope: as.scope, Incomplete: s.incomplete}
	resp.Times = make([]int64, len(as.buckets))
	resp.Seconds = make([]float64, len(as.buckets))
	for i, b := range as.buckets {
		resp.Times[i] = b.startMs
		resp.Seconds[i] = float64(b.endMs-b.startMs) / 1000
	}
	if resp.Queues == nil {
		resp.Queues = []QueueRow{}
	}
	if as.scope == "unscoped" {
		resp.Note = "The broker's metrics carry no environment, so its numbers are matched to these queues by name on every broker. " +
			"Set queueBrokerSelectors in the plugin settings to tie them to an environment."
	}
	return resp
}

// handleQueues serves GET /queues?from=&to=&environment=
func (a *App) handleQueues(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("queues", orgID, roundedUnix(from), roundedUnix(to), env)
	a.writeCached(ctx, w, ck, "querying queues failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "queues")
		snap := a.queueSnapshot(ctx, a.queueProm(ctx), a.cachedOrDetectCapabilities(ctx), env, from, to, logger)
		return queuesResponse(snap, a.assembleQueues(snap, env)), nil
	})
}

// ServiceQueuesResponse is the /services/{namespace}/{service}/queues payload: the queues the
// service consumes from and the destinations it publishes to.
type ServiceQueuesResponse struct {
	Consumes    []QueueRow `json:"consumes"`
	Produces    []QueueRow `json:"produces"`
	Times       []int64    `json:"times"`
	Seconds     []float64  `json:"seconds"`
	BrokerScope string     `json:"brokerScope"`
	Incomplete  []string   `json:"incomplete,omitempty"`
}

func (r ServiceQueuesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// serviceQueues picks a service's rows out of the list. An empty namespace matches any. Pure.
func serviceQueues(list QueuesResponse, namespace, service string) ServiceQueuesResponse {
	out := ServiceQueuesResponse{Consumes: []QueueRow{}, Produces: []QueueRow{}, Times: list.Times, Seconds: list.Seconds,
		BrokerScope: list.BrokerScope, Incomplete: list.Incomplete}
	has := func(set []QueueService) bool {
		for _, s := range set {
			if s.Service == service && (namespace == "" || s.Namespace == namespace) {
				return true
			}
		}
		return false
	}
	for _, r := range list.Queues {
		if has(r.Consumers) {
			out.Consumes = append(out.Consumes, r)
		}
		if has(r.Producers) {
			out.Produces = append(out.Produces, r)
		}
	}
	return out
}

// handleServiceQueues serves GET /services/{namespace}/{service}/queues?from=&to=&environment=
func (a *App) handleServiceQueues(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("servicequeues", orgID, roundedUnix(from), roundedUnix(to), namespace, service, env)
	a.writeCached(ctx, w, ck, "querying the service's queues failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "service-queues", "service", service)
		snap := a.queueSnapshot(ctx, a.queueProm(ctx), a.cachedOrDetectCapabilities(ctx), env, from, to, logger)
		return serviceQueues(queuesResponse(snap, a.assembleQueues(snap, env)), namespace, service), nil
	})
}
