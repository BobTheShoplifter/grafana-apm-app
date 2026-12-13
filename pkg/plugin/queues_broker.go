package plugin

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The broker's own metrics: RabbitMQ's Prometheus plugin exports, per queue, the messages ready
// for delivery, the messages delivered but not yet acknowledged, and the consumers
// (rabbitmq_detailed_queue_* from /metrics/detailed, or rabbitmq_queue_* with a queue label
// when per-object metrics are on). The Queues page works without them; with them it shows the
// backlog and flags a queue whose consumers are gone while messages pile up.
//
// These metrics carry the broker's labels (its cluster, namespace and name), not the
// environment of the services using it. A queue is tied to an environment by the environment
// label when the broker's series have it, else by the queueBrokerSelectors setting; failing
// both, its numbers are matched by queue name on every broker (BrokerScope "unscoped").

// brokerQueueLabels tell a queue's series apart; brokerIdentityLabels name the broker.
var (
	brokerQueueLabels    = []string{"queue", "vhost"}
	brokerIdentityLabels = []string{"cluster", "k8s_cluster_name", "namespace", "rabbitmq_cluster"}
)

// brokerGauges matches the gauges read per queue, in the detailed family and in the plain one
// (which carries a queue label when the broker exports per-object metrics there): one selector,
// so the metrics store fetches the series once.
const (
	brokerGauges       = `rabbitmq_(detailed_)?queue_(messages_ready|messages_unacked|consumers)`
	brokerGaugesAndAge = `rabbitmq_(detailed_)?queue_(messages_ready|messages_unacked|consumers|head_message_timestamp)`
)

// brokerGauge is which gauge a series is: ready, unacked, consumers or head (the oldest
// message's timestamp), "" for another metric.
func brokerGauge(name string) string {
	for _, prefix := range []string{"rabbitmq_detailed_queue_", "rabbitmq_queue_"} {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		switch strings.TrimPrefix(name, prefix) {
		case "messages_ready":
			return "ready"
		case "messages_unacked":
			return "unacked"
		case "consumers":
			return "consumers"
		case "head_message_timestamp":
			return "head"
		}
	}
	return ""
}

// brokerInstance is one queue on one broker, over the window.
type brokerInstance struct {
	queue, vhost, broker, env string
	ready, unacked, consumers *float64
	age                       *float64
	// Per bucket of the plan, at the bucket's end; nil where unknown.
	readySeries, unackedSeries, consumersSeries []*float64
	scoped                                      bool
}

// brokerSnapshot is the broker's answer for a window.
type brokerSnapshot struct {
	failed    bool
	instances []*brokerInstance
}

// brokerMatchers are the configured matchers for an environment. ok is true when they scope
// the broker to it: one environment with a valid queueBrokerSelectors entry.
func (a *App) brokerMatchers(env string) (string, bool) {
	if env == "" || strings.Contains(env, ",") {
		return "", false
	}
	m, ok := a.settings.QueueBrokerSelectors[env]
	if !ok || !validBrokerMatchers(m) {
		return "", false
	}
	return strings.TrimSuffix(strings.TrimSpace(m), ","), true
}

// brokerBy is the grouping of the broker queries: queue, broker and the environment label.
func (a *App) brokerBy() string {
	seen := map[string]bool{}
	var out []string
	for _, l := range append(append(append([]string{}, brokerQueueLabels...), brokerIdentityLabels...), a.otelCfg.Labels.DeploymentEnv) {
		if l != "" && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return strings.Join(out, ", ")
}

// brokerExprs are the broker's range expression (each gauge per queue) and instant expression
// (the same at the window's end, with the oldest message's timestamp). Pure.
func brokerExprs(by, matchers string) (rangeExpr, instantExpr string) {
	sel := func(re string) string {
		m := fmt.Sprintf(`__name__=~"%s", queue!=""`, re)
		if matchers != "" {
			m += ", " + matchers
		}
		return fmt.Sprintf("max by (__name__, %s) ({%s})", by, m)
	}
	return sel(brokerGauges), sel(brokerGaugesAndAge)
}

// queryBroker reads the broker's gauges per queue over the plan: one range query at the end of
// every whole step (and the step before the first, for a partial head), one instant query at
// the window's end.
func (a *App) queryBroker(ctx context.Context, prom promQuerier, env string, plan smPlan, logger log.Logger) brokerSnapshot {
	matchers, scoped := a.brokerMatchers(env)
	rangeExpr, instantExpr := brokerExprs(a.brokerBy(), matchers)
	memo := spanMetricsMemoKey(ctx, prom)
	shared := func(parts ...string) string {
		if memo == "" {
			return ""
		}
		return memo + "|broker|" + strings.Join(parts, "|")
	}
	var rangeRes, instantRes []queries.PromResult
	var rangeErr, instantErr error
	var wg sync.WaitGroup
	if !plan.first.IsZero() {
		start := plan.first.Add(-plan.step)
		wg.Add(1)
		go func() {
			defer wg.Done()
			rangeRes, rangeErr = spanMetricsAnswers.do(ctx, shared("range", rangeExpr, start.Format(time.RFC3339), plan.last.Format(time.RFC3339), plan.step.String()), func(ctx context.Context) ([]queries.PromResult, error) {
				return querySpanMetrics(ctx, func() ([]queries.PromResult, error) {
					return prom.RangeQuery(ctx, rangeExpr, start, plan.last, plan.step)
				})
			})
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		instantRes, instantErr = spanMetricsAnswers.do(ctx, shared("instant", instantExpr, plan.to.Format(time.RFC3339)), func(ctx context.Context) ([]queries.PromResult, error) {
			return querySpanMetrics(ctx, func() ([]queries.PromResult, error) {
				return prom.InstantQuery(ctx, instantExpr, plan.to)
			})
		})
	}()
	wg.Wait()
	for _, err := range []error{rangeErr, instantErr} {
		if err != nil {
			logger.Warn("broker query failed", "error", err)
		}
	}
	snap := a.brokerFromResults(rangeRes, instantRes, plan, env, scoped)
	snap.failed = rangeErr != nil || instantErr != nil
	return snap
}

// brokerName names a broker from its series' labels: its cluster and its name (or namespace).
func brokerName(m map[string]string) string {
	var parts []string
	for _, k := range []string{"cluster", "k8s_cluster_name"} {
		if v := m[k]; v != "" {
			parts = append(parts, v)
			break
		}
	}
	if v := m["rabbitmq_cluster"]; v != "" {
		parts = append(parts, v)
	} else if v := m["namespace"]; v != "" {
		parts = append(parts, v)
	}
	return strings.Join(parts, "/")
}

// envListed says whether env is one of the comma-separated environments.
func envListed(envs, env string) bool {
	for _, e := range strings.Split(envs, ",") {
		if strings.TrimSpace(e) == env {
			return true
		}
	}
	return false
}

// brokerFromResults reads the broker's answers into instances. Series that carry the
// environment label and name another environment are dropped. Pure, for tests.
func (a *App) brokerFromResults(rangeRes, instantRes []queries.PromResult, plan smPlan, env string, scopedByMatchers bool) brokerSnapshot {
	envLabel := a.otelCfg.Labels.DeploymentEnv
	buckets := plan.buckets()
	atEnd := make(map[int64]int, len(buckets))
	for i, b := range buckets {
		atEnd[b.endMs] = i
	}
	last := len(buckets) - 1
	byKey := map[string]*brokerInstance{}
	var order []string
	instance := func(m map[string]string) *brokerInstance {
		ev := m[envLabel]
		if env != "" && ev != "" && !envListed(env, ev) {
			return nil
		}
		parts := []string{m["queue"], m["vhost"], ev}
		for _, l := range brokerIdentityLabels {
			parts = append(parts, m[l])
		}
		key := strings.Join(parts, "\x00")
		in, ok := byKey[key]
		if !ok {
			in = &brokerInstance{
				queue: m["queue"], vhost: m["vhost"], broker: brokerName(m), env: ev,
				readySeries: make([]*float64, len(buckets)), unackedSeries: make([]*float64, len(buckets)),
				consumersSeries: make([]*float64, len(buckets)),
				scoped:          env == "" || scopedByMatchers || ev != "",
			}
			byKey[key] = in
			order = append(order, key)
		}
		return in
	}
	seriesOf := func(in *brokerInstance, k string) []*float64 {
		switch k {
		case "ready":
			return in.readySeries
		case "unacked":
			return in.unackedSeries
		case "consumers":
			return in.consumersSeries
		}
		return nil
	}
	for _, r := range rangeRes {
		if r.Metric["queue"] == "" {
			continue
		}
		in := instance(r.Metric)
		if in == nil {
			continue
		}
		s := seriesOf(in, brokerGauge(r.Metric["__name__"]))
		if s == nil {
			continue
		}
		for _, v := range r.Values {
			i, ok := atEnd[v.Timestamp()*1000]
			if f := v.Float(); ok && isValidMetricValue(f) {
				s[i] = floatPtr(f)
			}
		}
	}
	for _, r := range instantRes {
		if r.Metric["queue"] == "" {
			continue
		}
		in := instance(r.Metric)
		if in == nil {
			continue
		}
		f := r.Value.Float()
		if !isValidMetricValue(f) {
			continue
		}
		k := brokerGauge(r.Metric["__name__"])
		switch k {
		case "ready":
			in.ready = floatPtr(f)
		case "unacked":
			in.unacked = floatPtr(f)
		case "consumers":
			in.consumers = floatPtr(f)
		case "head":
			// A timestamp in seconds; anything else (milliseconds, 0) is not an age.
			if age := float64(plan.to.Unix()) - f; f > 0 && age >= 0 && age < 10*365*24*3600 {
				in.age = floatPtr(age)
			}
		}
		if s := seriesOf(in, k); s != nil && last >= 0 {
			s[last] = floatPtr(f)
		}
	}
	snap := brokerSnapshot{}
	for _, k := range order {
		snap.instances = append(snap.instances, byKey[k])
	}
	return snap
}

func floatPtr(v float64) *float64 { return &v }

// scopeFor is the response's BrokerScope.
func (s brokerSnapshot) scopeFor(env string) string {
	if len(s.instances) == 0 {
		return ""
	}
	if env == "" {
		return "all"
	}
	for _, in := range s.instances {
		if !in.scoped {
			return "unscoped"
		}
	}
	return "environment"
}

func valueOr0(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// backlogSeries is ready + unacked per bucket, nil where both are unknown. Pure.
func backlogSeries(ready, unacked []*float64) []*float64 {
	out := make([]*float64, len(ready))
	for i := range ready {
		if ready[i] == nil && (i >= len(unacked) || unacked[i] == nil) {
			continue
		}
		v := valueOr0(ready[i])
		if i < len(unacked) {
			v += valueOr0(unacked[i])
		}
		out[i] = floatPtr(v)
	}
	return out
}

// backlogGrowing says whether a backlog kept rising over the window: at least four known
// points, the last quarter's average at least 25% (and 10 messages) above the first quarter's,
// and the last point near the window's peak, so a spike that has drained does not count. Pure.
func backlogGrowing(series []*float64) bool {
	var v []float64
	for _, p := range series {
		if p != nil {
			v = append(v, *p)
		}
	}
	if len(v) < 4 {
		return false
	}
	q := len(v) / 4
	if q < 1 {
		q = 1
	}
	avg := func(xs []float64) float64 {
		var s float64
		for _, x := range xs {
			s += x
		}
		return s / float64(len(xs))
	}
	first, lastQ := avg(v[:q]), avg(v[len(v)-q:])
	peak := 0.0
	for _, x := range v {
		peak = math.Max(peak, x)
	}
	end := v[len(v)-1]
	return end >= 10 && lastQ >= first*1.25+10 && end >= 0.9*peak
}

// brokerRow is what a queue row shows of its broker instances. Pure.
func brokerRow(ins []*brokerInstance, buckets int) *QueueBroker {
	if len(ins) == 0 {
		return nil
	}
	b := &QueueBroker{BacklogSeries: make([]*float64, buckets), Instances: []QueueBrokerInstance{}}
	for _, in := range ins {
		series := backlogSeries(in.readySeries, in.unackedSeries)
		qi := QueueBrokerInstance{
			Broker: in.broker, Vhost: in.vhost,
			Ready: valueOr0(in.ready), Unacked: valueOr0(in.unacked), Consumers: valueOr0(in.consumers),
			OldestAgeSec: in.age, Growing: backlogGrowing(series), Scoped: in.scoped,
		}
		qi.Backlog = qi.Ready + qi.Unacked
		qi.ConsumersSeen = qi.Consumers
		qi.ConsumersUnknown = in.consumers == nil
		for _, c := range in.consumersSeries {
			if c == nil {
				continue
			}
			qi.ConsumersUnknown = false
			if *c > qi.ConsumersSeen {
				qi.ConsumersSeen = *c
			}
		}
		for i := 0; i < buckets && i < len(series); i++ {
			if series[i] == nil {
				continue
			}
			if b.BacklogSeries[i] == nil {
				b.BacklogSeries[i] = floatPtr(0)
			}
			*b.BacklogSeries[i] += *series[i]
		}
		b.Ready += qi.Ready
		b.Unacked += qi.Unacked
		b.Backlog += qi.Backlog
		b.Consumers += qi.Consumers
		b.ConsumersSeen += qi.ConsumersSeen
		b.ConsumersUnknown = b.ConsumersUnknown || qi.ConsumersUnknown
		b.Growing = b.Growing || qi.Growing
		if qi.OldestAgeSec != nil && (b.OldestAgeSec == nil || *qi.OldestAgeSec > *b.OldestAgeSec) {
			b.OldestAgeSec = floatPtr(*qi.OldestAgeSec)
		}
		b.Instances = append(b.Instances, qi)
	}
	return b
}

// attachBroker gives each RabbitMQ queue row its broker instances, and adds a row for a queue
// only the broker knows when it holds messages or had consumers, and its broker belongs to
// the environment asked for.
func (a *App) attachBroker(accs map[string]*queueAcc, s brokerSnapshot, buckets int, newRow func(queueKey) *queueAcc) {
	byRow := map[string][]*brokerInstance{}
	var order []string
	for _, in := range s.instances {
		k := queueKey{system: systemRabbitMQ, name: in.queue, kind: queueKindQueue}
		if _, ok := accs[k.String()]; !ok {
			// Span metrics without a messaging system label still name the queue.
			if bare := (queueKey{name: in.queue, kind: queueKindQueue}); accs[bare.String()] != nil {
				k = bare
			}
		}
		if _, ok := byRow[k.String()]; !ok {
			order = append(order, k.String())
		}
		byRow[k.String()] = append(byRow[k.String()], in)
		if _, ok := accs[k.String()]; ok || !in.scoped {
			continue
		}
		if valueOr0(in.ready)+valueOr0(in.unacked) > 0 || seen(in.consumersSeries, in.consumers) {
			newRow(k)
		}
	}
	for _, k := range order {
		if q, ok := accs[k]; ok {
			q.brokerIns = byRow[k]
			q.row.Broker = brokerRow(byRow[k], buckets)
		}
	}
}

// seen says whether a queue had any consumer in the window.
func seen(series []*float64, now *float64) bool {
	if valueOr0(now) > 0 {
		return true
	}
	for _, v := range series {
		if v != nil && *v > 0 {
			return true
		}
	}
	return false
}
