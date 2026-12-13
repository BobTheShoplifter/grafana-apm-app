package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// The investigation's queue_detail tool: the Queues page and a queue's page as text. Without a
// name it lists the queues (optionally those of one service) with their states; with a name it
// gives one queue's numbers, its producers and consumers, the broker's backlog and consumers,
// and the time in queue from sampled traces, with the moments that matter (the backlog's
// peak, consumers dropping to zero).

func queueInvestigationTools() []investigationTool {
	return []investigationTool{{
		name: "queue_detail",
		description: "Message queues (RabbitMQ, Kafka, SQS and other OpenTelemetry messaging). Without a name: every queue " +
			"(or exchange) in the environment with publish and process rates, processing errors and p95, the broker's " +
			"backlog and consumer count, producer and consumer services, and states (no consumers while messages wait, " +
			"backlog growing, errors), worst first. With a name: that queue's numbers over the window, when consumers " +
			"dropped to zero and when the backlog peaked, its producers and consumers, and the time messages waited in " +
			"the queue. Rates, errors and durations are exact (span metrics); backlog and consumers come from the " +
			"broker's metrics when it exports them; time in queue and which producer feeds a RabbitMQ queue come from " +
			"sampled traces and are labelled so.",
		properties: withTimeProps(map[string]any{
			"name":    map[string]any{"type": "string", "description": "The queue or exchange name, as the list prints it. Omit to list the queues."},
			"system":  map[string]any{"type": "string", "description": "The messaging system (rabbitmq, kafka, ...), when a name exists in more than one."},
			"kind":    map[string]any{"type": "string", "enum": []string{queueKindQueue, queueKindExchange}, "description": "queue (default) or exchange (a RabbitMQ producer's destination)."},
			"service": map[string]any{"type": "string", "description": "List only the queues this service publishes to or consumes from."},
		}),
		run: runQueueDetailTool,
	}}
}

func runQueueDetailTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		Name    string `json:"name"`
		System  string `json:"system"`
		Kind    string `json:"kind"`
		Service string `json:"service"`
		timeArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	client, err := inv.promClient()
	if err != nil {
		return "", err
	}
	ctx = withAuthContext(ctx, client)
	prom := client.WithMaxResponseBytes(spanMetricsMaxResponse)
	caps := inv.app.cachedOrDetectCapabilities(ctx)
	logger := log.DefaultLogger.With("tool", "queue_detail")
	snap := inv.app.queueSnapshot(ctx, prom, caps, inv.env, start, end, logger)
	as := inv.app.assembleQueues(snap, inv.env)

	name := strings.TrimSpace(args.Name)
	if name == "" {
		rows := as.rows
		if svc := strings.TrimSpace(args.Service); svc != "" {
			sq := serviceQueues(QueuesResponse{Queues: rows}, "", svc)
			both := make([]QueueRow, 0, len(sq.Consumes)+len(sq.Produces))
			both = append(both, sq.Consumes...)
			both = append(both, sq.Produces...)
			rows = dedupeRows(both)
		}
		return formatQueueList(rows, as.scope, snap.incomplete, start, end), nil
	}
	key, ok := resolveQueueKey(as.rows, name, strings.TrimSpace(args.System), strings.TrimSpace(args.Kind))
	if !ok {
		return fmt.Sprintf("No queue named %q in %s to %s. Call queue_detail without a name to list them.", name,
			start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339)), nil
	}
	api, _ := inv.tempo()
	d := inv.app.queueDetail(ctx, prom, api, caps, inv.env, key, start, end, logger)
	return formatQueueDetail(d, start, end), nil
}

// dedupeRows drops repeated rows (a service both producing to and consuming from one). Pure.
func dedupeRows(rows []QueueRow) []QueueRow {
	seen := map[string]bool{}
	out := rows[:0:0]
	for _, r := range rows {
		k := queueKey{r.System, r.Name, r.Kind}.String()
		if !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
	}
	return out
}

// resolveQueueKey finds the row a name means: the given system and kind, else a queue before an
// exchange. Pure.
func resolveQueueKey(rows []QueueRow, name, system, kind string) (queueKey, bool) {
	var best *QueueRow
	for i := range rows {
		r := &rows[i]
		if r.Name != name || (system != "" && r.System != system) || (kind != "" && r.Kind != kind) {
			continue
		}
		if best == nil || (best.Kind != queueKindQueue && r.Kind == queueKindQueue) {
			best = r
		}
	}
	if best == nil {
		return queueKey{}, false
	}
	return queueKey{best.System, best.Name, best.Kind}, true
}

func rateText(v float64) string {
	switch {
	case v == 0:
		return "0/s"
	case v < 0.01:
		return fmt.Sprintf("%.1f/h", v*3600)
	case v < 1:
		return fmt.Sprintf("%.2f/s", v)
	}
	return fmt.Sprintf("%.1f/s", v)
}

func queueTitle(r QueueRow) string {
	system := r.System
	if system == "" {
		system = "messaging"
	}
	return fmt.Sprintf("%q (%s %s)", r.Name, system, r.Kind)
}

func servicesText(set []QueueService) string {
	if len(set) == 0 {
		return "none seen"
	}
	names := make([]string, 0, len(set))
	seen := map[string]bool{}
	for _, s := range set {
		if !seen[s.Service] {
			seen[s.Service] = true
			names = append(names, s.Service)
		}
	}
	return strings.Join(names, ", ")
}

func statesText(states []QueueState) string {
	parts := make([]string, 0, len(states))
	for _, s := range states {
		parts = append(parts, fmt.Sprintf("%s (%s): %s", strings.ToUpper(strings.ReplaceAll(s.Kind, "-", " ")), s.Severity, s.Detail))
	}
	return strings.Join(parts, "; ")
}

// formatQueueList is the queue list as text. Pure.
func formatQueueList(rows []QueueRow, scope string, incomplete []string, start, end time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Queues, %s to %s (UTC): %d. Rates, errors and p95 from span metrics (every message).\n",
		start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), len(rows))
	switch scope {
	case "":
		b.WriteString("No broker metrics: no backlog or consumer counts.\n")
	case "unscoped":
		b.WriteString("Broker metrics carry no environment: backlog and consumers are matched by queue name on every broker.\n")
	}
	if len(incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer from %s.\n", strings.Join(incomplete, ", "))
	}
	for i, r := range rows {
		if i == maxAPMRows {
			fmt.Fprintf(&b, "… %d more.\n", len(rows)-maxAPMRows)
			break
		}
		fmt.Fprintf(&b, "- %s: publish %s", queueTitle(r), rateText(r.PublishRate))
		if r.Published == 0 && r.Kind == queueKindQueue && r.System == systemRabbitMQ {
			b.WriteString(" (its producers name an exchange; queue_detail ties them to it)")
		}
		fmt.Fprintf(&b, ", process %s", rateText(r.ProcessRate))
		if r.Processed > 0 {
			fmt.Fprintf(&b, ", errors %.2f%%, p95 %s", r.ProcessErrorRate, fmtMs(r.ProcessP95Ms))
		}
		if br := r.Broker; br != nil {
			fmt.Fprintf(&b, ", backlog %s, consumers %s", countText(br.Backlog), consumersText(br.Consumers, br.ConsumersUnknown))
		}
		fmt.Fprintf(&b, "; producers: %s; consumers: %s", servicesText(r.Producers), servicesText(r.Consumers))
		if len(r.States) > 0 {
			fmt.Fprintf(&b, ". %s", statesText(r.States))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// consumersText is a queue's consumer count for the model. Without a count from some broker
// (QueueBroker.ConsumersUnknown) the sum is a floor, and with none at all it is unknown: never
// "0", which reads as a queue nobody consumes. Pure.
func consumersText(n float64, unknown bool) string {
	switch {
	case !unknown:
		return countText(n)
	case n > 0:
		return "at least " + countText(n) + " (a broker reports no consumer count)"
	default:
		return "unknown"
	}
}

// consumersDroppedAt is the start of the first bucket whose consumers are 0 after a bucket
// with some (0 when they never dropped). Pure.
func consumersDroppedAt(t QueueTimeline) int64 {
	had := false
	for i, v := range t.Consumers {
		if v == nil {
			continue
		}
		if *v > 0 {
			had = true
		} else if had {
			return t.Times[i]
		}
	}
	return 0
}

// backlogPeak is the largest backlog of the timeline and when. Pure.
func backlogPeak(t QueueTimeline) (float64, int64) {
	var peak float64
	var at int64
	for i := range t.Times {
		v := valueOr0(t.Ready[i]) + valueOr0(t.Unacked[i])
		if v > peak {
			peak, at = v, t.Times[i]
		}
	}
	return peak, at
}

func clock(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04") }

// formatQueueDetail is one queue's page as text. Pure.
func formatQueueDetail(d QueueDetailResponse, start, end time.Time) string {
	var b strings.Builder
	r := d.Queue
	fmt.Fprintf(&b, "Queue %s, %s to %s (UTC).\n", queueTitle(r), start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	if !d.Found {
		b.WriteString(d.Note + "\n")
		return b.String()
	}
	if len(d.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer from %s.\n", strings.Join(d.Incomplete, ", "))
	}
	if len(r.States) > 0 {
		fmt.Fprintf(&b, "States: %s.\n", statesText(r.States))
	} else {
		b.WriteString("States: none (no consumer gap, no growing backlog, no processing errors).\n")
	}
	if r.Processed > 0 {
		fmt.Fprintf(&b, "Processed (span metrics, every message): %s, %s messages, %s failed (%.2f%%), p50 %s, p95 %s.\n",
			rateText(r.ProcessRate), countText(r.Processed), countText(r.ProcessErrors), r.ProcessErrorRate, fmtMs(r.ProcessP50Ms), fmtMs(r.ProcessP95Ms))
	} else {
		b.WriteString("Processed: no consumer span in the window.\n")
	}
	switch {
	case r.Published > 0:
		fmt.Fprintf(&b, "Published (span metrics, every message): %s, %s messages.\n", rateText(r.PublishRate), countText(r.Published))
	case r.PublishRate > 0 && r.PublishEstimated:
		fmt.Fprintf(&b, "Published: about %s (producers' exact rates times the share of their messages sampled traces saw reach this queue).\n", rateText(r.PublishRate))
	case r.PublishRate > 0:
		fmt.Fprintf(&b, "Published: %s (the producers sampled traces tie to this queue; all their traced messages went here).\n", rateText(r.PublishRate))
	default:
		b.WriteString("Published: no producer is known for this queue in the window.\n")
	}
	if br := r.Broker; br != nil {
		for _, in := range br.Instances {
			where := in.Broker
			if in.Vhost != "" && in.Vhost != "/" {
				where += " vhost " + in.Vhost
			}
			consumers := "unknown (the broker reports no consumer count for this queue)"
			if !in.ConsumersUnknown {
				consumers = fmt.Sprintf("%s (most in the window: %s)", countText(in.Consumers), countText(in.ConsumersSeen))
			}
			fmt.Fprintf(&b, "Broker %s: ready %s, unacked %s, consumers %s",
				strings.TrimSpace(where), countText(in.Ready), countText(in.Unacked), consumers)
			if in.OldestAgeSec != nil {
				fmt.Fprintf(&b, ", oldest message waiting %s", fmtSec(*in.OldestAgeSec))
			}
			if !in.Scoped {
				b.WriteString(" (broker not tied to the environment: matched by queue name)")
			}
			b.WriteString(".\n")
		}
		if at := consumersDroppedAt(d.Timeline); at > 0 {
			fmt.Fprintf(&b, "Consumers dropped to 0 at %s UTC.\n", clock(at))
		}
		if peak, at := backlogPeak(d.Timeline); peak > 0 {
			fmt.Fprintf(&b, "Backlog peak: %s at %s UTC.\n", messagesText(peak), clock(at))
		}
	} else {
		b.WriteString("Broker: no metrics for this queue (backlog and consumer counts unknown).\n")
	}
	switch {
	case r.TimeInQueue != nil:
		fmt.Fprintf(&b, "Time in queue (sampled traces: %d messages from %d traces, %s to %s UTC): p50 %s, p95 %s, max %s.\n",
			r.TimeInQueue.Samples, d.Traces.Traces, clock(d.Traces.From), clock(d.Traces.To), fmtMs(r.TimeInQueue.P50Ms), fmtMs(r.TimeInQueue.P95Ms), fmtMs(r.TimeInQueue.MaxMs))
	case d.Traces.Mode != "traces":
		fmt.Fprintf(&b, "Time in queue: unknown (%s).\n", d.Traces.Note)
	default:
		b.WriteString("Time in queue: no producer/consumer pair in the sampled traces (the trace context may not travel with the messages).\n")
	}
	if len(r.Consumers) > 0 {
		b.WriteString("Consumers:\n")
		for _, c := range r.Consumers {
			fmt.Fprintf(&b, "- %s %q: %s, errors %.2f%%, p95 %s\n", nsService(c), c.Operation, rateText(c.Rate), c.ErrorRate, fmtMs(c.P95Ms))
		}
	}
	if len(r.Producers) > 0 {
		b.WriteString("Producers:\n")
		for _, p := range r.Producers {
			fmt.Fprintf(&b, "- %s %q: %s", nsService(p), p.Operation, rateText(p.Rate))
			if p.Via != "" && p.Via != r.Name {
				fmt.Fprintf(&b, " via %q", p.Via)
			}
			if p.Share > 0 && p.Share < 0.999 {
				fmt.Fprintf(&b, " (%.0f%% of its traced messages)", p.Share*100)
			}
			b.WriteString("\n")
		}
	}
	if len(d.RoutingKeys) > 0 {
		fmt.Fprintf(&b, "Routing keys seen: %s.\n", strings.Join(d.RoutingKeys, ", "))
	}
	if len(d.RoutesTo) > 0 {
		fmt.Fprintf(&b, "Routes to queues: %s.\n", strings.Join(d.RoutesTo, ", "))
	}
	return b.String()
}

func nsService(s QueueService) string {
	if s.Namespace == "" {
		return s.Service
	}
	return s.Service + " (" + s.Namespace + ")"
}
