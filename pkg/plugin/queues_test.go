package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func TestDestinationFromSpanName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"publish orders", "orders"},
		{"publish <default>", "<default>"},
		{"orders process", "orders"},
		{"payments.queue receive", "payments.queue"},
		{"process checkout-events", "checkout-events"},
		{"send /chat", "/chat"},
		{"Publish orders", "orders"},
		{"process", ""},
		{"GET /orders", ""},
		{"", ""},
	} {
		if got := destinationFromSpanName(tc.in); got != tc.want {
			t.Errorf("destinationFromSpanName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestQueueDestination(t *testing.T) {
	for _, tc := range []struct{ system, role, attr, span, want string }{
		// A RabbitMQ consumer's span name names the queue; the attribute names the exchange.
		{"rabbitmq", queueRoleConsumer, "orders.exchange", "orders process", "orders"},
		{"rabbitmq", queueRoleProducer, "", "publish orders.exchange", "orders.exchange"},
		{"kafka", queueRoleConsumer, "orders", "orders process", "orders"},
		{"kafka", queueRoleProducer, "orders-topic", "publish something", "orders-topic"},
		{"aws_sqs", queueRoleConsumer, "", "jobs receive", "jobs"},
		{"", queueRoleProducer, "", "enqueue job", "enqueue job"},
	} {
		if got := queueDestination(tc.system, tc.role, tc.attr, tc.span); got != tc.want {
			t.Errorf("queueDestination(%q, %q, %q, %q) = %q, want %q", tc.system, tc.role, tc.attr, tc.span, got, tc.want)
		}
	}
	if queueKindOf("rabbitmq", queueRoleProducer) != queueKindExchange || queueKindOf("kafka", queueRoleProducer) != queueKindQueue ||
		queueKindOf("rabbitmq", queueRoleConsumer) != queueKindQueue {
		t.Error("queueKindOf: only a RabbitMQ producer names an exchange")
	}
}

func TestValidBrokerMatchers(t *testing.T) {
	for _, ok := range []string{`cluster="prod-eu"`, `cluster="prod", namespace=~"rabbit.*"`, ` cluster != "x" ,`, `a="b\"c"`} {
		if !validBrokerMatchers(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", `cluster=prod`, `cluster="a"} or vector(1) or {x="b"`, `"x"="y"`, `cluster="a" foo`} {
		if validBrokerMatchers(bad) {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestBackogGrowing(t *testing.T) {
	ptrs := func(v ...float64) []*float64 {
		out := make([]*float64, len(v))
		for i := range v {
			out[i] = floatPtr(v[i])
		}
		return out
	}
	for _, tc := range []struct {
		name string
		s    []*float64
		want bool
	}{
		{"rising", ptrs(0, 5, 20, 40, 80, 120), true},
		{"flat", ptrs(50, 50, 50, 50, 50, 50), false},
		{"drained spike", ptrs(0, 0, 500, 300, 20, 15), false},
		{"too few points", ptrs(0, 100, 200), false},
		{"small numbers", ptrs(0, 1, 2, 3, 4, 5), false},
		{"gaps", []*float64{nil, floatPtr(0), nil, floatPtr(30), floatPtr(60), floatPtr(90)}, true},
	} {
		if got := backlogGrowing(tc.s); got != tc.want {
			t.Errorf("%s: backlogGrowing = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// queueTestApp is an App with the label names a Tempo metrics-generator writes.
func queueTestApp() *App {
	a := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache()}
	a.otelCfg.Labels.ServiceName = "service"
	a.otelCfg.Labels.ServiceNamespace = "service_namespace"
	a.otelCfg.Labels.DeploymentEnv = "deployment_environment"
	return a
}

// queueTestPlan is a 10-minute window in minute steps.
func queueTestPlan() smPlan {
	from := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	return planSpanMetrics(from, from.Add(10*time.Minute), true)
}

// steady is a series with v per bucket over the plan.
func queueSteady(p smPlan, labels map[string]string, v float64) smSeries {
	s := smSeries{labels: labels}
	for _, b := range p.buckets() {
		s.points = append(s.points, smPoint{startMs: b.startMs, endMs: b.endMs, value: v})
	}
	return s
}

func callLabels(service, span, kind, system, status string) map[string]string {
	return map[string]string{"service": service, "service_namespace": "shop", "span_name": span, "span_kind": kind,
		"messaging_system": system, "status_code": status}
}

func latencyLabels(service, span, system, le string) map[string]string {
	return map[string]string{"service": service, "service_namespace": "shop", "span_name": span, "messaging_system": system, "le": le}
}

// queueTestSnapshot: a RabbitMQ producer publishing through an exchange to a queue with a
// consumer, a Kafka topic with both sides, and a RabbitMQ queue whose consumers are gone.
func queueTestSnapshot() queueSnapshot {
	p := queueTestPlan()
	const prod, cons = "SPAN_KIND_PRODUCER", "SPAN_KIND_CONSUMER"
	s := queueSnapshot{plan: p, unit: "s"}
	s.calls = []smSeries{
		queueSteady(p, callLabels("checkout", "publish orders.exchange", prod, "rabbitmq", "STATUS_CODE_UNSET"), 60),
		queueSteady(p, callLabels("fulfilment", "orders process", cons, "rabbitmq", "STATUS_CODE_UNSET"), 57),
		queueSteady(p, callLabels("fulfilment", "orders process", cons, "rabbitmq", "STATUS_CODE_ERROR"), 3),
		queueSteady(p, callLabels("billing", "publish payments", prod, "kafka", "STATUS_CODE_UNSET"), 30),
		queueSteady(p, callLabels("ledger", "payments process", cons, "kafka", "STATUS_CODE_UNSET"), 30),
	}
	s.latency = []smSeries{
		queueSteady(p, latencyLabels("fulfilment", "orders process", "rabbitmq", "0.01"), 30),
		queueSteady(p, latencyLabels("fulfilment", "orders process", "rabbitmq", "0.1"), 57),
		queueSteady(p, latencyLabels("fulfilment", "orders process", "rabbitmq", "+Inf"), 60),
		queueSteady(p, latencyLabels("ledger", "payments process", "kafka", "0.05"), 30),
		queueSteady(p, latencyLabels("ledger", "payments process", "kafka", "+Inf"), 30),
	}
	n := len(p.buckets())
	series := func(f func(i int) float64) []*float64 {
		out := make([]*float64, n)
		for i := range out {
			out[i] = floatPtr(f(i))
		}
		return out
	}
	s.broker = brokerSnapshot{instances: []*brokerInstance{
		{queue: "orders", vhost: "/", broker: "eu/main", scoped: true,
			ready: floatPtr(0), unacked: floatPtr(2), consumers: floatPtr(3),
			readySeries: series(func(int) float64 { return 0 }), unackedSeries: series(func(int) float64 { return 2 }),
			consumersSeries: series(func(int) float64 { return 3 })},
		// Consumers gone half-way, messages piling up.
		{queue: "invoices", vhost: "/", broker: "eu/main", scoped: true,
			ready: floatPtr(400), unacked: floatPtr(0), consumers: floatPtr(0),
			readySeries:     series(func(i int) float64 { return float64(i * i * 4) }),
			unackedSeries:   series(func(int) float64 { return 0 }),
			consumersSeries: series(func(i int) float64 { return map[bool]float64{true: 2, false: 0}[i < n/2] })},
		// A parking queue nobody reads.
		{queue: "orders.dead-letter", vhost: "/", broker: "eu/main", scoped: true,
			ready: floatPtr(6), unacked: floatPtr(0), consumers: floatPtr(0),
			readySeries: series(func(int) float64 { return 6 }), unackedSeries: series(func(int) float64 { return 0 }),
			consumersSeries: series(func(int) float64 { return 0 })},
		// Idle: no row.
		{queue: "orders.retry", vhost: "/", broker: "eu/main", scoped: true,
			ready: floatPtr(0), unacked: floatPtr(0), consumers: floatPtr(0),
			readySeries: series(func(int) float64 { return 0 }), unackedSeries: series(func(int) float64 { return 0 }),
			consumersSeries: series(func(int) float64 { return 0 })},
	}}
	return s
}

func rowByName(t *testing.T, rows []QueueRow, name, kind string) QueueRow {
	t.Helper()
	for _, r := range rows {
		if r.Name == name && r.Kind == kind {
			return r
		}
	}
	t.Fatalf("no %s row %q in %+v", kind, name, rows)
	return QueueRow{}
}

func stateKinds(r QueueRow) []string {
	var out []string
	for _, s := range r.States {
		out = append(out, s.Kind+":"+s.Severity)
	}
	return out
}

func TestAssembleQueues(t *testing.T) { //nolint:gocyclo // one scenario, many independent assertions
	a := queueTestApp()
	snap := queueTestSnapshot()
	as := a.assembleQueues(snap, "")
	secs := snap.plan.coveredSeconds()

	ex := rowByName(t, as.rows, "orders.exchange", queueKindExchange)
	if ex.System != "rabbitmq" || ex.Published != 600 || !qNear(ex.PublishRate, 600/secs) || len(ex.Producers) != 1 || ex.Producers[0].Service != "checkout" {
		t.Errorf("exchange row = %+v", ex)
	}
	q := rowByName(t, as.rows, "orders", queueKindQueue)
	if q.Processed != 600 || q.ProcessErrors != 30 || !qNear(q.ProcessErrorRate, 5) || q.Published != 0 {
		t.Errorf("queue row counts = %+v", q)
	}
	if q.ProcessP95Ms <= 10 || q.ProcessP95Ms > 100 || q.ProcessP50Ms > 10 {
		t.Errorf("queue row p50/p95 = %v/%v ms", q.ProcessP50Ms, q.ProcessP95Ms)
	}
	if len(q.Consumers) != 1 || q.Consumers[0].Service != "fulfilment" || q.Consumers[0].P95Ms == 0 || !qNear(q.Consumers[0].ErrorRate, 5) {
		t.Errorf("consumers = %+v", q.Consumers)
	}
	if q.Broker == nil || q.Broker.Backlog != 2 || q.Broker.Consumers != 3 || len(q.Broker.Instances) != 1 {
		t.Errorf("broker = %+v", q.Broker)
	}
	if got := stateKinds(q); len(got) != 1 || got[0] != "errors:warning" {
		t.Errorf("orders states = %v", got)
	}
	if len(q.ProcessSeries) != len(as.buckets) || !qNear(q.ProcessSeries[1], 1) {
		t.Errorf("process series = %v", q.ProcessSeries)
	}

	// Kafka names the topic on both sides: one row with publish and process.
	k := rowByName(t, as.rows, "payments", queueKindQueue)
	if k.System != "kafka" || k.Published != 300 || k.Processed != 300 || len(k.Producers) != 1 || len(k.Consumers) != 1 {
		t.Errorf("kafka row = %+v", k)
	}

	// Only the broker knows these: consumers gone (critical, growing), and a dead-letter queue
	// holding messages (warning: each is one a consumer gave up on).
	inv := rowByName(t, as.rows, "invoices", queueKindQueue)
	if got := stateKinds(inv); len(got) != 2 || got[0] != "no-consumers:critical" || got[1] != "backlog-growing:warning" {
		t.Errorf("invoices states = %v", got)
	}
	dl := rowByName(t, as.rows, "orders.dead-letter", queueKindQueue)
	if got := stateKinds(dl); len(got) != 1 || got[0] != "dead-letters:warning" {
		t.Errorf("dead-letter states = %v", got)
	}
	if dl.Role != queueRoleDeadLetter || dl.Source != "orders" {
		t.Errorf("dead-letter role = %q of %q", dl.Role, dl.Source)
	}
	for _, r := range as.rows {
		if r.Name == "orders.retry" {
			t.Error("an idle queue only the broker knows should not get a row")
		}
	}
	// Attention first.
	if as.rows[0].Name != "invoices" {
		t.Errorf("first row = %q, want the queue without consumers", as.rows[0].Name)
	}
	if as.scope != "all" {
		t.Errorf("scope = %q", as.scope)
	}
}

func TestBrokerFromResults(t *testing.T) {
	a := queueTestApp()
	p := queueTestPlan()
	b := p.buckets()
	last := b[len(b)-1]
	at := func(ms int64) float64 { return float64(ms) / 1000 }
	series := func(name, queue, env string, v string) queries.PromResult {
		m := map[string]string{"__name__": name, "queue": queue, "vhost": "/", "cluster": "eu", "rabbitmq_cluster": "main"}
		if env != "" {
			m["deployment_environment"] = env
		}
		return queries.PromResult{Metric: m, Values: []queries.PromValue{queries.NewPromValue(at(b[2].endMs), v)},
			Value: queries.NewPromValue(at(last.endMs), v)}
	}
	res := []queries.PromResult{
		series("rabbitmq_detailed_queue_messages_ready", "orders", "", "12"),
		series("rabbitmq_detailed_queue_consumers", "orders", "", "0"),
		series("rabbitmq_queue_messages_unacked", "orders", "", "3"),
		series("rabbitmq_detailed_queue_messages_ready", "jobs", "prod", "5"),
		series("rabbitmq_detailed_queue_messages_ready", "jobs", "dev", "7"),
		series("rabbitmq_detailed_queue_messages_ready", "", "", "99"),
	}
	head := queries.PromResult{Metric: map[string]string{"__name__": "rabbitmq_detailed_queue_head_message_timestamp", "queue": "orders", "vhost": "/", "cluster": "eu", "rabbitmq_cluster": "main"},
		Value: queries.NewPromValue(at(last.endMs), fmt.Sprint(p.to.Unix()-90))}

	snap := a.brokerFromResults(res, append(res, head), p, "prod", false)
	if len(snap.instances) != 2 {
		t.Fatalf("instances = %d, want orders and the prod jobs (dev dropped, no-queue series ignored)", len(snap.instances))
	}
	var orders, jobs *brokerInstance
	for _, in := range snap.instances {
		switch in.queue {
		case "orders":
			orders = in
		case "jobs":
			jobs = in
		}
	}
	if orders == nil || jobs == nil {
		t.Fatalf("instances = %+v", snap.instances)
	}
	if valueOr0(orders.ready) != 12 || valueOr0(orders.unacked) != 3 || orders.consumers == nil || *orders.consumers != 0 {
		t.Errorf("orders now = %v %v %v", orders.ready, orders.unacked, orders.consumers)
	}
	if orders.age == nil || *orders.age != 90 {
		t.Errorf("orders oldest message age = %v, want 90s", orders.age)
	}
	if orders.readySeries[2] == nil || *orders.readySeries[2] != 12 || orders.readySeries[len(b)-1] == nil || orders.readySeries[1] != nil {
		t.Errorf("orders ready series = %v", orders.readySeries)
	}
	if orders.broker != "eu/main" || orders.scoped || !jobs.scoped || valueOr0(jobs.ready) != 5 {
		t.Errorf("orders broker %q scoped %v; jobs scoped %v ready %v", orders.broker, orders.scoped, jobs.scoped, jobs.ready)
	}
	if got := snap.scopeFor("prod"); got != "unscoped" {
		t.Errorf("scope = %q, want unscoped (orders' series carry no environment)", got)
	}
	if got := a.brokerFromResults(res, res, p, "prod", true).scopeFor("prod"); got != "environment" {
		t.Errorf("scope with configured matchers = %q", got)
	}
	if got := (brokerSnapshot{}).scopeFor("prod"); got != "" {
		t.Errorf("scope without broker metrics = %q", got)
	}
}

func TestBrokerMatchersAndExprs(t *testing.T) {
	a := queueTestApp()
	a.settings.QueueBrokerSelectors = map[string]string{"prod": `cluster="prod-eu"`, "dev": `cluster=dev`}
	if m, ok := a.brokerMatchers("prod"); !ok || m != `cluster="prod-eu"` {
		t.Errorf("prod matchers = %q %v", m, ok)
	}
	for _, env := range []string{"", "dev", "prod,dev", "other"} {
		if _, ok := a.brokerMatchers(env); ok {
			t.Errorf("%q should not be scoped", env)
		}
	}
	r, i := brokerExprs(a.brokerBy(), `cluster="prod-eu"`)
	for _, want := range []string{`max by (__name__, queue, vhost, cluster, k8s_cluster_name, namespace, rabbitmq_cluster, deployment_environment)`,
		`__name__=~"rabbitmq_(detailed_)?queue_(messages_ready|messages_unacked|consumers)"`, `queue!=""`, `cluster="prod-eu"`} {
		if !strings.Contains(r, want) {
			t.Errorf("range expr %s lacks %s", r, want)
		}
	}
	if !strings.Contains(i, "head_message_timestamp") || strings.Contains(r, "head_message_timestamp") {
		t.Error("only the instant query reads the oldest message's timestamp")
	}
}

func TestServiceQueues(t *testing.T) {
	a := queueTestApp()
	snap := queueTestSnapshot()
	list := queuesResponse(snap, a.assembleQueues(snap, ""))
	got := serviceQueues(list, "shop", "checkout")
	if len(got.Produces) != 1 || got.Produces[0].Name != "orders.exchange" || len(got.Consumes) != 0 {
		t.Errorf("checkout = %+v", got)
	}
	got = serviceQueues(list, "", "fulfilment")
	if len(got.Consumes) != 1 || got.Consumes[0].Name != "orders" {
		t.Errorf("fulfilment = %+v", got)
	}
	if got := serviceQueues(list, "other", "fulfilment"); len(got.Consumes) != 0 {
		t.Error("namespace must match")
	}
	if len(list.Times) != len(list.Seconds) || len(list.Times) == 0 || list.Seconds[0] != 60 {
		t.Errorf("times %v seconds %v", list.Times, list.Seconds)
	}
}

// pairTrace is one trace with a producer span and its consumer child, delayMs apart.
func pairTrace(id string, atMs, delayMs float64, prodSvc, prodOp, consSvc, consOp, rk string) tempoTrace {
	return tempoTrace{TraceID: id, Spans: []tempoSpan{
		{SpanID: "00aa" + id, Name: prodOp, StartMs: atMs, Attrs: map[string]string{"kind": "producer", "span:parentID": "0000000000000000",
			"service.name": prodSvc, "service.namespace": "shop", "messaging.system": "rabbitmq"}},
		{SpanID: "bb" + id, Name: consOp, StartMs: atMs + delayMs, Attrs: map[string]string{"kind": "consumer", "span:parentID": "aa" + id,
			"service.name": consSvc, "service.namespace": "shop", "messaging.system": "rabbitmq", "messaging.rabbitmq.routing_key": rk}},
	}}
}

func TestQueuePairsAndPatches(t *testing.T) { //nolint:gocyclo // one scenario, many independent assertions
	a := queueTestApp()
	snap := queueTestSnapshot()
	as := a.assembleQueues(snap, "")
	t0 := float64(snap.plan.from.UnixMilli())
	var traces []tempoTrace
	for i := 0; i < 20; i++ {
		traces = append(traces, pairTrace(fmt.Sprintf("%02d", i), t0+float64(i)*20_000, float64(10+i), "checkout", "publish orders.exchange", "fulfilment", "orders process", "order.created"))
	}
	// A consumer whose parent is not in the span set, and a pair of another environment.
	traces = append(traces, tempoTrace{TraceID: "x1", Spans: []tempoSpan{{SpanID: "c1", Name: "orders process", Attrs: map[string]string{"kind": "consumer", "span:parentID": "ff"}}}},
		pairTrace("99", t0, 5, "elsewhere", "publish other", "nobody", "other process", ""))
	pairs := queuePairs(traces)
	if len(pairs) != 21 {
		t.Fatalf("pairs = %d, want 21", len(pairs))
	}
	if pairs[0].queue != (queueKey{"rabbitmq", "orders", queueKindQueue}) || pairs[0].exchange != (queueKey{"rabbitmq", "orders.exchange", queueKindExchange}) || pairs[0].delayMs != 10 {
		t.Errorf("pair = %+v", pairs[0])
	}
	for i := range pairs {
		pairs[i].sliced = true
	}
	pairs = keepRowPairs(pairs, as.rows)
	if len(pairs) != 20 {
		t.Fatalf("kept %d pairs, want the 20 of the rows' services", len(pairs))
	}

	patches := queueLinkPatches(as.rows, pairs)
	var qp, ep *QueueLinkPatch
	for i := range patches {
		switch patches[i].Kind {
		case queueKindQueue:
			qp = &patches[i]
		case queueKindExchange:
			ep = &patches[i]
		}
	}
	if qp == nil || ep == nil {
		t.Fatalf("patches = %+v", patches)
	}
	if qp.TimeInQueue == nil || qp.TimeInQueue.Samples != 20 || qp.TimeInQueue.P50Ms != 19 || qp.TimeInQueue.P95Ms != 28 || qp.TimeInQueue.MaxMs != 29 {
		t.Errorf("time in queue = %+v", qp.TimeInQueue)
	}
	if qp.PublishRate == nil || !qNear(*qp.PublishRate, 600/snap.plan.coveredSeconds()) || qp.PublishEstimated || len(qp.Producers) != 1 ||
		qp.Producers[0].Via != "orders.exchange" || qp.Producers[0].Share != 1 || len(qp.RoutingKeys) != 1 {
		t.Errorf("queue patch = %+v", qp)
	}
	if !ep.Folded || len(ep.RoutesTo) != 1 || ep.RoutesTo[0] != "orders" {
		t.Errorf("exchange patch = %+v", ep)
	}

	rows := applyQueueLinks(as.rows, patches)
	if len(rows) != len(as.rows)-1 {
		t.Errorf("the folded exchange should leave the list: %d rows from %d", len(rows), len(as.rows))
	}
	q := rowByName(t, rows, "orders", queueKindQueue)
	if q.TimeInQueue == nil || q.PublishRate == 0 || q.Producers[0].Service != "checkout" {
		t.Errorf("patched row = %+v", q)
	}

	// Half of the producer's sliced messages go to another queue: an estimated share.
	other := pairs[0]
	other.queue = queueKey{"rabbitmq", "audit", queueKindQueue}
	other.consOp = "audit process"
	var mixed []queuePair
	for _, p := range pairs {
		mixed = append(mixed, p)
		o := other
		o.traceID, o.consSpanID = "o"+p.traceID, "o"+p.consSpanID
		mixed = append(mixed, o)
	}
	for _, p := range queueLinkPatches(as.rows, mixed) {
		if p.Kind == queueKindQueue && p.Name == "orders" {
			if !p.PublishEstimated || p.Producers[0].Share != 0.5 {
				t.Errorf("mixed patch = %+v", p)
			}
		}
		if p.Kind == queueKindExchange && len(p.RoutesTo) != 2 {
			t.Errorf("exchange routes = %v", p.RoutesTo)
		}
	}
}

// A fanout (or topic) exchange delivers every message to each bound queue: each producer span
// has a consumer child in both queues, and each queue gets the producer's whole rate.
func TestQueueLinkPatchesFanout(t *testing.T) {
	ex := queueKey{system: systemRabbitMQ, name: "events", kind: queueKindExchange}
	rows := []QueueRow{
		{System: systemRabbitMQ, Name: "events", Kind: queueKindExchange, Published: 6000, PublishRate: 10,
			Producers: []QueueService{{Service: "pub", Operation: "events publish", Rate: 10, Count: 6000}}},
		{System: systemRabbitMQ, Name: "q1", Kind: queueKindQueue, Processed: 6000},
		{System: systemRabbitMQ, Name: "q2", Kind: queueKindQueue, Processed: 6000},
	}
	var pairs []queuePair
	for i := 0; i < 40; i++ {
		tid := fmt.Sprintf("t%d", i)
		for _, q := range []string{"q1", "q2"} {
			pairs = append(pairs, queuePair{traceID: tid, prodSpanID: "p" + tid, consSpanID: tid + q, prodSvc: "pub", prodOp: "events publish",
				exchange: ex, consSvc: "c-" + q, consOp: q + " process", queue: queueKey{system: systemRabbitMQ, name: q, kind: queueKindQueue}, sliced: true})
		}
	}
	n := 0
	for _, p := range queueLinkPatches(rows, pairs) {
		if p.Kind != queueKindQueue {
			continue
		}
		n++
		if p.PublishRate == nil || !qNear(*p.PublishRate, 10) || p.PublishEstimated || p.Producers[0].Share != 1 {
			t.Errorf("%s: %+v (rate %v)", p.Name, p, p.PublishRate)
		}
	}
	if n != 2 {
		t.Errorf("queue patches: %d", n)
	}
}

// A quiet queue met only by its own search: the sliced sample of the producer's messages has
// none of it, and its publish rate comes from what its consumers processed, not 0.
func TestQueueLinkPatchesQuietQueue(t *testing.T) {
	ex := queueKey{system: systemRabbitMQ, name: "events", kind: queueKindExchange}
	rows := []QueueRow{
		{System: systemRabbitMQ, Name: "events", Kind: queueKindExchange, Published: 6000, PublishRate: 10,
			Producers: []QueueService{{Service: "pub", Operation: "events publish", Rate: 10, Count: 6000}}},
		{System: systemRabbitMQ, Name: "a", Kind: queueKindQueue, Processed: 5950},
		{System: systemRabbitMQ, Name: "b", Kind: queueKindQueue, Processed: 50},
	}
	var pairs []queuePair
	add := func(q string, n int, sliced bool) {
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("%s%d", q, i)
			pairs = append(pairs, queuePair{traceID: id, prodSpanID: "p" + id, consSpanID: id, prodSvc: "pub", prodOp: "events publish", exchange: ex,
				consSvc: "c-" + q, consOp: q + " process", queue: queueKey{system: systemRabbitMQ, name: q, kind: queueKindQueue}, sliced: sliced})
		}
	}
	add("a", 40, true)
	add("b", 3, false)
	got := applyQueueLinks(rows, queueLinkPatches(rows, pairs))
	b := rowByName(t, got, "b", queueKindQueue)
	if !qNear(b.PublishRate, 50.0/600) || !b.PublishEstimated || len(b.Producers) != 1 || b.Producers[0].Service != "pub" {
		t.Errorf("quiet queue: rate %v, estimated %v, producers %+v", b.PublishRate, b.PublishEstimated, b.Producers)
	}
	if a := rowByName(t, got, "a", queueKindQueue); !qNear(a.PublishRate, 10) {
		t.Errorf("busy queue: rate %v", a.PublishRate)
	}
}

func TestQueueTimelineAndDetailText(t *testing.T) { //nolint:gocyclo // one scenario, many independent assertions
	a := queueTestApp()
	snap := queueTestSnapshot()
	as := a.assembleQueues(snap, "")
	key := queueKey{"rabbitmq", "orders", queueKindQueue}
	row, _ := as.row(key)
	t0 := float64(snap.plan.from.UnixMilli())
	var traces []tempoTrace
	for i := 0; i < 10; i++ {
		traces = append(traces, pairTrace(fmt.Sprintf("%02d", i), t0+float64(i)*60_000+1000, 40, "checkout", "publish orders.exchange", "fulfilment", "orders process", "k"))
	}
	pairs := queuePairs(traces)
	for i := range pairs {
		pairs[i].sliced = true
	}
	patches := queueLinkPatches(as.rows, pairs)
	var patch *QueueLinkPatch
	for i := range patches {
		if patches[i].Name == "orders" {
			patch = &patches[i]
		}
	}
	row = applyQueuePatch(row, *patch)
	tl := queueTimeline(as, as.accs[key.String()], row, patch, queuePairsOf(pairs, key), snap.unit)
	n := len(as.buckets)
	if len(tl.Times) != n || len(tl.Publish) != n || tl.Publish[0] == nil || !qNear(*tl.Publish[0], 1) || !qNear(tl.Process[0], 1) || !qNear(tl.ProcessErrors[0], 0.05) {
		t.Fatalf("timeline = %+v", tl)
	}
	if len(tl.Latency) != 2 || tl.Latency[1].Values[0] == nil || len(tl.TimeInQueue) != 2 || tl.TimeInQueue[0].Values[0] == nil || *tl.TimeInQueue[0].Values[0] != 40 || tl.TimeInQueueSamples[0] != 1 {
		t.Errorf("latency %+v, time in queue %+v samples %v", tl.Latency, tl.TimeInQueue, tl.TimeInQueueSamples)
	}
	if tl.Ready[0] == nil || tl.Unacked[0] == nil || *tl.Unacked[0] != 2 || tl.Consumers[0] == nil || *tl.Consumers[0] != 3 {
		t.Errorf("broker series ready %v unacked %v consumers %v", tl.Ready[0], tl.Unacked[0], tl.Consumers[0])
	}

	d := QueueDetailResponse{Found: true, Queue: row, Timeline: tl, Traces: QueueTraceSample{Mode: "traces", Traces: 10, Pairs: 10,
		From: snap.plan.from.UnixMilli(), To: snap.plan.to.UnixMilli()}, RoutingKeys: patch.RoutingKeys}
	text := formatQueueDetail(d, snap.plan.from, snap.plan.to)
	for _, want := range []string{`Queue "orders" (rabbitmq queue)`, "ERRORS (warning)", "Processed (span metrics, every message): 1.0/s",
		"Published: 1.0/s (the producers sampled traces tie", "Broker eu/main: ready 0, unacked 2, consumers 3",
		"Time in queue (sampled traces: 10 messages", "p50 40.0ms", `fulfilment (shop) "orders process"`, `via "orders.exchange"`, "Routing keys seen: k."} {
		if !strings.Contains(text, want) {
			t.Errorf("detail text lacks %q:\n%s", want, text)
		}
	}

	invKey := queueKey{"rabbitmq", "invoices", queueKindQueue}
	inv, _ := as.row(invKey)
	itl := queueTimeline(as, as.accs[invKey.String()], inv, nil, nil, snap.unit)
	if at := consumersDroppedAt(itl); at != itl.Times[n/2] {
		t.Errorf("consumers dropped at %d, want %d", at, itl.Times[n/2])
	}
	if peak, at := backlogPeak(itl); peak != float64((n-1)*(n-1)*4) || at != itl.Times[n-1] {
		t.Errorf("backlog peak %v at %d", peak, at)
	}
	text = formatQueueDetail(QueueDetailResponse{Found: true, Queue: inv, Timeline: itl, Traces: QueueTraceSample{Mode: "unavailable", Note: "no traces"}}, snap.plan.from, snap.plan.to)
	for _, want := range []string{"NO CONSUMERS (critical)", "Consumers dropped to 0 at", "Backlog peak:", "Processed: no consumer span", "Time in queue: unknown (no traces)"} {
		if !strings.Contains(text, want) {
			t.Errorf("invoices text lacks %q:\n%s", want, text)
		}
	}

	list := formatQueueList(as.rows, "unscoped", nil, snap.plan.from, snap.plan.to)
	for _, want := range []string{`- "invoices" (rabbitmq queue)`, "matched by queue name on every broker", "producers: checkout", "its producers name an exchange"} {
		if !strings.Contains(list, want) {
			t.Errorf("list text lacks %q:\n%s", want, list)
		}
	}
	if k, ok := resolveQueueKey(as.rows, "orders", "", ""); !ok || k.kind != queueKindQueue {
		t.Errorf("resolve orders = %+v %v", k, ok)
	}
	if k, ok := resolveQueueKey(as.rows, "orders.exchange", "", ""); !ok || k.kind != queueKindExchange {
		t.Errorf("resolve exchange = %+v %v", k, ok)
	}
	if _, ok := resolveQueueKey(as.rows, "orders", "kafka", ""); ok {
		t.Error("system must match")
	}
}

func TestQueueTraceSelectors(t *testing.T) {
	a := queueTestApp()
	sel, ok := a.queueTraceSelectors(QueueRow{Consumers: []QueueService{
		{Service: "fulfilment", Namespace: "shop", Operation: "orders process"},
		{Service: "audit", Operation: `orders "x" process`},
	}})
	if !ok {
		t.Fatal("selectors")
	}
	wantEp := `span:kind=consumer && ((resource.service.name="audit" && span:name="orders \"x\" process") || (resource.service.name="fulfilment" && resource.service.namespace="shop" && span:name="orders process"))`
	if sel.ep != wantEp {
		t.Errorf("ep = %s\nwant %s", sel.ep, wantEp)
	}
	if sel.svc != `((resource.service.name="audit") || (resource.service.name="fulfilment" && resource.service.namespace="shop"))` {
		t.Errorf("svc = %s", sel.svc)
	}
	ex, ok := a.queueTraceSelectors(QueueRow{Producers: []QueueService{{Service: "checkout", Operation: "publish orders.exchange"}}})
	if !ok || !strings.HasPrefix(ex.ep, "span:kind=producer && ") {
		t.Errorf("exchange selectors = %+v", ex)
	}
	if _, ok := a.queueTraceSelectors(QueueRow{}); ok {
		t.Error("a row without spans has no traces")
	}
	if q := queuePairQuery(consumerNamesSelector([]string{"a process"})); !strings.Contains(q, `&> {span:kind=consumer && span.messaging.system != nil && (span:name="a process")}`) ||
		!strings.Contains(q, "span:parentID") {
		t.Errorf("pair query = %s", q)
	}
}

func TestParseQueueRef(t *testing.T) {
	mk := func(system, name, query string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/queues/x/y"+query, nil)
		r.SetPathValue("system", system)
		r.SetPathValue("name", name)
		return r
	}
	if k, ok := parseQueueRef(mk("_", "orders", "?kind=exchange")); !ok || k != (queueKey{"", "orders", queueKindExchange}) {
		t.Errorf("ref = %+v %v", k, ok)
	}
	if k, ok := parseQueueRef(mk("rabbitmq", "<default>", "?kind=other")); !ok || k.kind != queueKindQueue || k.name != "<default>" {
		t.Errorf("ref = %+v %v", k, ok)
	}
	for _, bad := range []string{"", "a\nb", strings.Repeat("x", 513)} {
		if _, ok := parseQueueRef(mk("rabbitmq", bad, "")); ok {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// queueStore answers the span-metric batch and the broker queries of a window like
// queueTestSnapshot's, for the handler test.
func queueStore(t *testing.T, p smPlan) *httptest.Server {
	t.Helper()
	at := func(ms int64) float64 { return float64(ms) / 1000 }
	var spanVals, consumerVals []queries.PromValue
	for ts := p.first; !ts.After(p.last); ts = ts.Add(p.step) {
		spanVals = append(spanVals, queries.NewPromValue(at(ts.UnixMilli()), "60"))
		consumerVals = append(consumerVals, queries.NewPromValue(at(ts.UnixMilli()), "0"))
	}
	withQ := func(m map[string]string, q string) map[string]string {
		m["apm_q"] = q
		return m
	}
	broker := func(name, v string) queries.PromResult {
		return queries.PromResult{Metric: map[string]string{"__name__": name, "queue": "orders", "vhost": "/", "cluster": "eu"},
			Values: consumerVals, Value: queries.NewPromValue(at(p.to.UnixMilli()), v)}
	}
	return mockPromServer(t, map[string][]queries.PromResult{
		`"apm_q", "qCalls"`: {
			{Metric: withQ(callLabels("checkout", "publish orders.exchange", "SPAN_KIND_PRODUCER", "rabbitmq", "STATUS_CODE_UNSET"), "qCalls"), Values: spanVals},
			{Metric: withQ(callLabels("fulfilment", "orders process", "SPAN_KIND_CONSUMER", "rabbitmq", "STATUS_CODE_UNSET"), "qCalls"), Values: spanVals},
		},
		"rabbitmq_(detailed_)?queue": {
			broker("rabbitmq_detailed_queue_messages_ready", "25"),
			broker("rabbitmq_detailed_queue_consumers", "0"),
		},
	})
}

func TestHandleQueues(t *testing.T) {
	from := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	to := from.Add(10 * time.Minute)
	srv := queueStore(t, planSpanMetrics(from, to, true))
	defer srv.Close()
	caps := defaultCaps()
	caps.SpanMetrics.Anchored = true
	app := newTestApp(t, srv.URL, caps)
	app.otelCfg = queueTestApp().otelCfg

	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s?from=%d&to=%d", path, from.Unix(), to.Unix()), nil)
		w := httptest.NewRecorder()
		mux := http.NewServeMux()
		app.registerRoutes(mux)
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, w.Code, w.Body.String())
		}
		return w
	}
	var resp QueuesResponse
	if err := json.Unmarshal(get("/queues").Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Incomplete) > 0 || resp.BrokerScope != "all" || resp.StepMs != 60_000 || len(resp.Times) != 10 {
		t.Errorf("response = %+v", resp)
	}
	q := rowByName(t, resp.Queues, "orders", queueKindQueue)
	if !qNear(q.ProcessRate, 1) || q.Broker == nil || q.Broker.Ready != 25 || q.Broker.Consumers != 0 {
		t.Errorf("orders = %+v broker %+v", q, q.Broker)
	}
	// Consumer spans in the window, no consumer now: the queue's consumers are gone.
	if got := stateKinds(q); len(got) == 0 || got[0] != "no-consumers:critical" {
		t.Errorf("orders states = %v", got)
	}
	if resp.Queues[0].Name != "orders" {
		t.Errorf("the queue without consumers should come first, got %q", resp.Queues[0].Name)
	}

	var svc ServiceQueuesResponse
	if err := json.Unmarshal(get("/services/shop/checkout/queues").Body.Bytes(), &svc); err != nil {
		t.Fatal(err)
	}
	if len(svc.Produces) != 1 || svc.Produces[0].Name != "orders.exchange" || len(svc.Consumes) != 0 {
		t.Errorf("service queues = %+v", svc)
	}

	var d QueueDetailResponse
	if err := json.Unmarshal(get("/queues/rabbitmq/orders").Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if !d.Found || d.Traces.Mode != "unavailable" || len(d.Timeline.Process) != 10 || d.Timeline.Ready[9] == nil || *d.Timeline.Ready[9] != 25 {
		t.Errorf("detail = %+v", d)
	}
	var missing QueueDetailResponse
	if err := json.Unmarshal(get("/queues/rabbitmq/nothing").Body.Bytes(), &missing); err != nil {
		t.Fatal(err)
	}
	if missing.Found || missing.Note == "" {
		t.Errorf("missing queue = %+v", missing)
	}
	var tr EndpointTracesResponse
	if err := json.Unmarshal(get("/queues/rabbitmq/orders/traces").Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.Mode != "unavailable" {
		t.Errorf("traces without a traces datasource = %+v", tr)
	}
	var links QueueLinksResponse
	if err := json.Unmarshal(get("/queues/links").Body.Bytes(), &links); err != nil {
		t.Fatal(err)
	}
	if links.Mode != "unavailable" || links.Patches == nil {
		t.Errorf("links without a traces datasource = %+v", links)
	}
}

func qNear(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }

func TestQueueRole(t *testing.T) {
	for name, want := range map[string][2]string{
		"periodic_claim_queue.dead-letter": {queueRoleDeadLetter, "periodic_claim_queue"},
		"orders_dlq":                       {queueRoleDeadLetter, "orders"},
		"orders.DLX":                       {queueRoleDeadLetter, "orders"},
		"dlq.orders":                       {queueRoleDeadLetter, "orders"},
		"payments.parking-lot":             {queueRoleDeadLetter, "payments"},
		"dead-letter":                      {queueRoleDeadLetter, ""},
		"slot-import-alea.retry":           {queueRoleRetry, "slot-import-alea"},
		"emails.retry-5m":                  {queueRoleRetry, "emails"},
		"orders":                           {"", ""},
		"retry":                            {"", ""},
		"/recent-bets":                     {"", ""},
		"dlqueue":                          {"", ""},
	} {
		role, source := queueRole(name)
		if role != want[0] || source != want[1] {
			t.Errorf("queueRole(%q) = %q, %q; want %q, %q", name, role, source, want[0], want[1])
		}
	}
}

func TestQueueStatesDeadLetterAndRetry(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	broker := func(backlog float64, series ...float64) *QueueBroker {
		b := &QueueBroker{Backlog: backlog, Instances: []QueueBrokerInstance{{Backlog: backlog}}}
		for _, v := range series {
			b.BacklogSeries = append(b.BacklogSeries, f(v))
		}
		return b
	}
	kinds := func(states []QueueState) []string {
		var out []string
		for _, s := range states {
			out = append(out, s.Kind+"/"+s.Severity)
		}
		return out
	}
	dlq := QueueRow{Kind: queueKindQueue, Name: "claims.dead-letter", Role: queueRoleDeadLetter, Source: "claims"}

	dlq.Broker = broker(6, 6, 6)
	if got := kinds(queueStates(dlq)); !reflect.DeepEqual(got, []string{"dead-letters/warning"}) {
		t.Errorf("old dead letters: %v", got)
	}
	dlq.Broker = broker(9, 6, 9)
	st := queueStates(dlq)
	if got := kinds(st); !reflect.DeepEqual(got, []string{"dead-letters/critical"}) || !strings.Contains(st[0].Detail, "3 messages arrived in the window") || !strings.Contains(st[0].Detail, "consumer of claims") {
		t.Errorf("new dead letters: %v %q", got, st[0].Detail)
	}
	dlq.Broker = broker(0, 0, 0)
	if got := queueStates(dlq); len(got) != 0 {
		t.Errorf("empty dead-letter queue: %v", kinds(got))
	}

	retry := QueueRow{Kind: queueKindQueue, Name: "claims.retry", Role: queueRoleRetry, Source: "claims", Broker: broker(4, 4, 4)}
	if got := queueStates(retry); len(got) != 0 {
		t.Errorf("a retry queue without consumers is normal: %v", kinds(got))
	}
	plain := QueueRow{Kind: queueKindQueue, Name: "claims", Broker: broker(4, 4, 4)}
	if got := kinds(queueStates(plain)); !reflect.DeepEqual(got, []string{"no-consumers/info"}) {
		t.Errorf("plain queue: %v", got)
	}
}

// A broker scraped without its consumers gauge (only the queue's message counts): the
// consumer count is unknown, not 0, and a queue with messages is not flagged as having none.
func TestQueueWithoutConsumersGauge(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	in := &brokerInstance{queue: "claims", broker: "eu/main", scoped: true, ready: f(40), unacked: f(0),
		readySeries: []*float64{f(40), f(40)}, unackedSeries: []*float64{f(0), f(0)}, consumersSeries: []*float64{nil, nil}}
	b := brokerRow([]*brokerInstance{in}, 2)
	if !b.ConsumersUnknown || !b.Instances[0].ConsumersUnknown || b.Backlog != 40 {
		t.Fatalf("broker row: %+v", b)
	}
	row := QueueRow{Kind: queueKindQueue, Name: "claims", Processed: 100, Broker: b}
	if got := queueStates(row); len(got) != 0 {
		t.Errorf("no consumers gauge, yet states %+v", got)
	}
	// The Investigate model is told the count is unknown, never "consumers 0".
	start, end := time.Unix(1_765_000_000, 0), time.Unix(1_765_003_600, 0)
	detail := formatQueueDetail(QueueDetailResponse{Found: true, Queue: row, Traces: QueueTraceSample{Mode: "unavailable", Note: "no traces"}}, start, end)
	list := formatQueueList([]QueueRow{row}, "", nil, start, end)
	for text, want := range map[string]string{detail: "Broker eu/main: ready 40, unacked 0, consumers unknown", list: "backlog 40, consumers unknown"} {
		if !strings.Contains(text, want) || strings.Contains(text, "consumers 0") {
			t.Errorf("text lacks %q or says 0 consumers:\n%s", want, text)
		}
	}
	if got := consumersText(3, true); got != "at least 3 (a broker reports no consumer count)" {
		t.Errorf("a count missing from one broker: %q", got)
	}
	// With the gauge reporting 0, the queue has no consumer.
	in.consumers = f(0)
	in.consumersSeries = []*float64{f(2), f(0)}
	row.Broker = brokerRow([]*brokerInstance{in}, 2)
	if got := queueStates(row); len(got) != 1 || got[0].Kind != queueStateNoConsumers || got[0].Severity != "critical" || row.Broker.ConsumersUnknown {
		t.Errorf("consumers gone: %+v", got)
	}
}

func TestRelatedQueues(t *testing.T) {
	backlog := func(v float64) *QueueBroker { return &QueueBroker{Backlog: v} }
	rows := []QueueRow{
		{System: "rabbitmq", Kind: queueKindQueue, Name: "claims", Broker: backlog(0)},
		{System: "rabbitmq", Kind: queueKindQueue, Name: "claims.retry", Role: queueRoleRetry, Source: "claims", Broker: backlog(1)},
		{System: "rabbitmq", Kind: queueKindQueue, Name: "claims.dead-letter", Role: queueRoleDeadLetter, Source: "claims", Broker: backlog(6)},
		{System: "rabbitmq", Kind: queueKindQueue, Name: "orders.dead-letter", Role: queueRoleDeadLetter, Source: "orders"},
		{System: "kafka", Kind: queueKindQueue, Name: "claims.dead-letter", Role: queueRoleDeadLetter, Source: "claims"},
	}
	names := func(rel []QueueRelated) []string {
		var out []string
		for _, r := range rel {
			out = append(out, r.Name)
		}
		return out
	}
	if got := names(relatedQueues(rows, rows[0])); !reflect.DeepEqual(got, []string{"claims.dead-letter", "claims.retry"}) {
		t.Errorf("source queue: %v", got)
	}
	got := relatedQueues(rows, rows[2])
	if !reflect.DeepEqual(names(got), []string{"claims", "claims.retry"}) || got[0].Backlog == nil || *got[0].Backlog != 0 {
		t.Errorf("dead-letter queue: %v", names(got))
	}
	if got := relatedQueues(rows, QueueRow{System: "rabbitmq", Kind: queueKindExchange, Name: "claims"}); got != nil {
		t.Errorf("an exchange has no related queues: %v", names(got))
	}
}

func TestOperationFromSpanName(t *testing.T) {
	for in, want := range map[string]string{
		"orders process": "process", "process orders": "process", "Orders Receive": "receive",
		"publish orders": "publish", "orders": "", "process": "", "GET /orders": "",
	} {
		if got := operationFromSpanName(in); got != want {
			t.Errorf("operationFromSpanName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProcessingOperations(t *testing.T) {
	svc := func(service, op string, count float64) *QueueService {
		return &QueueService{Service: service, Namespace: "shop", Operation: op, Count: count}
	}
	set := map[string]*QueueService{}
	for _, sv := range []*QueueService{
		// A batch poll: fewer receive spans than messages; the process spans count them.
		svc("ledger", "payments receive", 3), svc("ledger", "payments process", 30),
		// Receive and settle: the receive spans.
		svc("audit", "payments settle", 30), svc("audit", "payments receive", 30),
		// No operation word: the busiest.
		svc("legacy", "handle payment", 5), svc("legacy", "payment handler", 25),
		// A process operation without spans in the window counts nothing.
		svc("idle", "payments process", 0), svc("idle", "payments receive", 7),
	} {
		set[serviceKey(sv.Service, sv.Namespace, sv.Operation)] = sv
	}
	var got []string
	for _, k := range processingOperations(set) {
		got = append(got, set[k].Service+": "+set[k].Operation)
	}
	want := []string{"audit: payments receive", "idle: payments receive", "ledger: payments process", "legacy: payment handler"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("processingOperations = %v, want %v", got, want)
	}
}

// A topic two consumer groups read, one of them recording a receive and a process span for every
// message (as a Kafka client's instrumentation does): each group counts the messages once.
func TestAssembleQueuesCountsEachConsumerOnce(t *testing.T) {
	a := queueTestApp()
	p := queueTestPlan()
	const prod, cons = "SPAN_KIND_PRODUCER", "SPAN_KIND_CONSUMER"
	s := queueSnapshot{plan: p, unit: "s"}
	s.calls = []smSeries{
		queueSteady(p, callLabels("checkout", "orders publish", prod, "kafka", "STATUS_CODE_UNSET"), 10),
		queueSteady(p, callLabels("accounting", "orders receive", cons, "kafka", "STATUS_CODE_UNSET"), 10),
		queueSteady(p, callLabels("fraud-detection", "orders receive", cons, "kafka", "STATUS_CODE_UNSET"), 10),
		queueSteady(p, callLabels("fraud-detection", "orders process", cons, "kafka", "STATUS_CODE_UNSET"), 9),
		queueSteady(p, callLabels("fraud-detection", "orders process", cons, "kafka", "STATUS_CODE_ERROR"), 1),
	}
	s.latency = []smSeries{
		// The receive span waits on the poll (slow); the process span is the handler (fast).
		queueSteady(p, latencyLabels("accounting", "orders receive", "kafka", "0.05"), 10),
		queueSteady(p, latencyLabels("accounting", "orders receive", "kafka", "+Inf"), 10),
		queueSteady(p, latencyLabels("fraud-detection", "orders receive", "kafka", "5"), 10),
		queueSteady(p, latencyLabels("fraud-detection", "orders receive", "kafka", "+Inf"), 10),
		queueSteady(p, latencyLabels("fraud-detection", "orders process", "kafka", "0.005"), 10),
		queueSteady(p, latencyLabels("fraud-detection", "orders process", "kafka", "+Inf"), 10),
	}
	as := a.assembleQueues(s, "")
	secs := s.plan.coveredSeconds()
	n := float64(len(as.buckets))

	q := rowByName(t, as.rows, "orders", queueKindQueue)
	if q.Published != 10*n || q.Processed != 2*10*n || !qNear(q.ProcessRate, 2*q.PublishRate) {
		t.Errorf("published %v, processed %v (rate %v), want processed = 2 x published (two groups, once each)", q.Published, q.Processed, q.ProcessRate)
	}
	if q.ProcessErrors != n || !qNear(q.ProcessErrorRate, 5) {
		t.Errorf("errors = %v (%v%%), want the process spans' %v (5%%)", q.ProcessErrors, q.ProcessErrorRate, n)
	}
	// The fraud-detection receive spans' 5s waits are not processing time.
	if q.ProcessP95Ms > 50 {
		t.Errorf("process p95 = %vms, want at most 50ms (accounting's receive and fraud-detection's process)", q.ProcessP95Ms)
	}
	if len(q.ProcessSeries) != len(as.buckets) || !qNear(q.ProcessSeries[1], 20/(secs/n)) {
		t.Errorf("process series = %v", q.ProcessSeries)
	}
	// Every operation is still listed under the consumers, with its own numbers.
	if len(q.Consumers) != 3 {
		t.Errorf("consumers = %+v, want all three operations", q.Consumers)
	}
	// The queue page's timeline adds up the same spans.
	acc := as.accs[queueKey{system: "kafka", name: "orders", kind: queueKindQueue}.String()]
	var processed, failed float64
	for i := range acc.process {
		processed += acc.process[i]
		failed += acc.errors[i]
	}
	if processed != 2*10*n || failed != n {
		t.Errorf("timeline processed %v failed %v, want %v and %v", processed, failed, 2*10*n, n)
	}
}

// Some trace searches failing leaves a partial sample: flagged, and not cached.
func TestQueueLinksPartialSearchIsFlagged(t *testing.T) {
	now := time.Now()
	data := queueLinkData{from: now.Add(-time.Hour), to: now, partial: true}
	resp := linksResponse(data, nil)
	if !resp.Partial || resp.Note == "" || resp.Mode != "traces" {
		t.Errorf("partial search not flagged: %+v", resp)
	}
	if !resp.uncacheable() {
		t.Error("a partial sample must not be cached")
	}
	if full := linksResponse(queueLinkData{from: now.Add(-time.Hour), to: now}, nil); full.Partial || full.uncacheable() {
		t.Errorf("a full sample is flagged: %+v", full)
	}
}
