import {
  QueueKind,
  QueueLinkPatch,
  QueueRole,
  QueueLinksResponse,
  QueueRow,
  QueueService,
  QueueState,
  QueueStateKind,
  queueSegment,
} from '../../api/queues';

/**
 * The Queues page's logic, kept apart from the components for tests: which rows show (a
 * RabbitMQ exchange folds into the queues sampled traces show it feeding), the names and words
 * a row is shown with, and how its numbers read.
 */

export function queueKey(r: { system: string; name: string; kind: QueueKind }): string {
  return `${r.system}\u0000${r.kind}\u0000${r.name}`;
}

/** A row with what the traces found applied (the backend's applyQueuePatch). */
export function applyPatch(row: QueueRow, p: QueueLinkPatch): QueueRow {
  const next = { ...row };
  if (p.timeInQueue) {
    next.timeInQueue = p.timeInQueue;
  }
  if (p.publishRate !== undefined && p.publishRate !== null) {
    next.producers = p.producers ?? [];
    next.publishRate = p.publishRate;
    next.publishEstimated = p.publishEstimated;
  }
  return next;
}

/**
 * The rows the list shows. Until the trace sample has answered, exchanges wait (they fold into
 * the queues they feed once it has), so the table does not lose rows under the reader; without
 * a traces datasource (or when the sample failed) they show as they are.
 */
export function visibleQueueRows(
  rows: QueueRow[],
  links: QueueLinksResponse | null,
  linksPending: boolean
): QueueRow[] {
  if (linksPending) {
    return rows.filter((r) => r.kind !== 'exchange');
  }
  if (!links || links.mode !== 'traces') {
    return rows;
  }
  const patches = new Map(links.patches.map((p) => [queueKey(p), p]));
  const out: QueueRow[] = [];
  for (const r of rows) {
    const p = patches.get(queueKey(r));
    if (!p) {
      out.push(r);
    } else if (!p.folded) {
      out.push(applyPatch(r, p));
    }
  }
  return out;
}

/** The patch the traces have for one row, if any. */
export function patchFor(links: QueueLinksResponse | null | undefined, row: QueueRow): QueueLinkPatch | undefined {
  return links?.patches.find((p) => queueKey(p) === queueKey(row));
}

const SYSTEM_NAMES: Record<string, string> = {
  rabbitmq: 'RabbitMQ',
  kafka: 'Kafka',
  aws_sqs: 'SQS',
  aws_sns: 'SNS',
  gcp_pubsub: 'Pub/Sub',
  servicebus: 'Service Bus',
  eventhubs: 'Event Hubs',
  activemq: 'ActiveMQ',
  rocketmq: 'RocketMQ',
  jms: 'JMS',
  pulsar: 'Pulsar',
  nats: 'NATS',
  'socket.io': 'Socket.IO',
};

/** A messaging system's name for people: "RabbitMQ", "Kafka"; "Messaging" when unknown. */
export function systemLabel(system: string): string {
  if (!system) {
    return 'Messaging';
  }
  return SYSTEM_NAMES[system.toLowerCase()] ?? system;
}

/** What a destination is called: an exchange, a Kafka topic, a queue. */
export function destinationNoun(system: string, kind: QueueKind): string {
  if (kind === 'exchange') {
    return 'exchange';
  }
  return system === 'kafka' || system === 'pulsar' || system === 'gcp_pubsub' || system === 'aws_sns'
    ? 'topic'
    : 'queue';
}

/** RabbitMQ's default exchange routes by routing key; its name reads better spelled out. */
export function displayName(row: { name: string; kind: QueueKind }): string {
  return row.kind === 'exchange' && row.name === '<default>' ? 'Default exchange' : row.name;
}

/** The app path of a queue's page; an exchange adds queuePageParams. */
export function queuePagePath(row: { system: string; name: string }): string {
  return `queues/${queueSegment(row.system || '_')}/${queueSegment(row.name)}`;
}

/** The query params of a queue's page: its kind when an exchange, and the environment. */
export function queuePageParams(row: { kind: QueueKind }, environment?: string): Record<string, string> {
  const params: Record<string, string> = {};
  if (row.kind === 'exchange') {
    params.kind = 'exchange';
  }
  if (environment) {
    params.environment = environment;
  }
  return params;
}

const STATE_LABELS: Record<QueueStateKind, string> = {
  'no-consumers': 'No consumers',
  'backlog-growing': 'Backlog growing',
  errors: 'Errors',
  'dead-letters': 'Failed messages',
};

/** A dead-letter or retry queue's role, as its badge reads. */
export function roleLabel(role: QueueRole): string {
  return role === 'dead-letter' ? 'Dead letter' : 'Retry';
}

export function stateLabel(s: QueueState): string {
  return STATE_LABELS[s.kind] ?? s.kind;
}

/** 0 for a row with a critical state, 1 warning, 2 otherwise: the attention sort. */
export function attentionRank(row: QueueRow): number {
  let best = 2;
  for (const s of row.states) {
    if (s.severity === 'critical') {
      best = Math.min(best, 0);
    } else if (s.severity === 'warning') {
      best = Math.min(best, 1);
    }
  }
  return best;
}

/** Whether a row needs looking at: any state that is not informational. */
export function needsAttention(row: QueueRow): boolean {
  return attentionRank(row) < 2;
}

/** Messages per second as people read them: "12/s", "0.42/s", "3.5/min", "4/h". */
export function formatPerSecond(v: number): string {
  if (!isFinite(v) || v <= 0) {
    return '0';
  }
  if (v >= 100) {
    return `${Math.round(v)}/s`;
  }
  if (v >= 1) {
    return `${v.toFixed(1)}/s`;
  }
  if (v >= 0.1) {
    return `${v.toFixed(2)}/s`;
  }
  const perMin = v * 60;
  if (perMin >= 1) {
    return `${perMin.toFixed(1)}/min`;
  }
  const perHour = v * 3600;
  return perHour >= 10 ? `${Math.round(perHour)}/h` : `${perHour.toFixed(1)}/h`;
}

/** A message count: "1,234", "1.2M". */
export function formatCount(v: number): string {
  if (!isFinite(v)) {
    return '–';
  }
  if (v >= 1_000_000) {
    return `${(v / 1_000_000).toFixed(1)}M`;
  }
  return Math.round(v).toLocaleString('en-US');
}

/** "3m 20s", "2h 5m", "3d 4h": how long the oldest message has waited, or a key's time to live. */
export function formatAge(sec: number): string {
  if (!isFinite(sec) || sec < 0) {
    return '–';
  }
  if (sec < 60) {
    return `${Math.round(sec)}s`;
  }
  if (sec < 3600) {
    const m = Math.floor(sec / 60);
    const s = Math.round(sec % 60);
    return s ? `${m}m ${s}s` : `${m}m`;
  }
  if (sec < 86400) {
    const h = Math.floor(sec / 3600);
    const m = Math.round((sec % 3600) / 60);
    return m ? `${h}h ${m}m` : `${h}h`;
  }
  const d = Math.floor(sec / 86400);
  const h = Math.round((sec % 86400) / 3600);
  return h ? `${d}d ${h}h` : `${d}d`;
}

/** The distinct services of a list, busiest first. */
export function serviceNames(set: QueueService[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const s of set) {
    if (!seen.has(s.service)) {
      seen.add(s.service);
      out.push(s.service);
    }
  }
  return out;
}

/** Whether a row matches the search: its name, system or any of its services. */
export function matchesQueueSearch(row: QueueRow, q: string): boolean {
  const needle = q.trim().toLowerCase();
  if (!needle) {
    return true;
  }
  const hay = [
    row.name,
    row.system,
    systemLabel(row.system),
    ...serviceNames(row.producers),
    ...serviceNames(row.consumers),
  ];
  return hay.some((h) => h.toLowerCase().includes(needle));
}

/** The sortable columns. */
export type QueueSortField =
  | 'name'
  | 'publishRate'
  | 'processRate'
  | 'processErrorRate'
  | 'processP95Ms'
  | 'timeInQueueMs'
  | 'backlog'
  | 'consumers'
  | 'attention';

/** A row's sort values, flat for the table's comparator. */
export type QueueSortRow = Record<QueueSortField, string | number> & { row: QueueRow };

export function sortRow(row: QueueRow): QueueSortRow {
  return {
    row,
    name: displayName(row).toLowerCase(),
    publishRate: row.publishRate,
    processRate: row.processRate,
    processErrorRate: row.processErrorRate,
    processP95Ms: row.processP95Ms,
    timeInQueueMs: row.timeInQueue?.p95Ms ?? -1,
    backlog: row.broker?.backlog ?? -1,
    consumers: row.broker?.consumers ?? -1,
    // Higher sorts first under "desc": critical rows, then warnings, then the busiest.
    attention: (2 - attentionRank(row)) * 1e12 + row.publishRate + row.processRate,
  };
}

/** The line under the list when broker numbers are not tied to the environment. */
export function brokerScopeNote(scope: string, environment: string): string | null {
  if (scope === 'unscoped' && environment) {
    return `The broker's metrics carry no environment, so backlog and consumers are matched by queue name on every broker, not only ${environment}'s. An admin can tie them to environments with queueBrokerSelectors in the plugin settings.`;
  }
  return null;
}

function counted(n: number, noun: string): string {
  return `${n} ${noun}${n === 1 ? '' : 's'}`;
}

/**
 * The line under the list on what the trace sample gave it: the time in queue of every queue,
 * and the producers of RabbitMQ queues (only traces tie an exchange to the queues it feeds).
 * RabbitMQ is named only when the list has a RabbitMQ queue, and a sample without a single
 * producer/consumer pair says why the column is empty instead of counting zeros. Null while the
 * sample loads and when there is no queue to explain. Pure.
 */
export function traceSampleNote(
  links: QueueLinksResponse | null,
  opts: { tracesConfigured: boolean; rows: Array<{ system: string }>; windowFromMs: number }
): string | null {
  if (opts.rows.length === 0) {
    return null;
  }
  const rabbitmq = opts.rows.some((r) => r.system === 'rabbitmq');
  // "time in queue is" / "time in queue and the producers of RabbitMQ queues are"
  const also = rabbitmq ? ' and the producers of RabbitMQ queues' : '';
  if (!opts.tracesConfigured) {
    return `No traces datasource: time in queue${also} ${rabbitmq ? 'are' : 'is'} not shown.`;
  }
  if (!links) {
    return null;
  }
  if (links.mode !== 'traces') {
    return `Time in queue: ${links.note ?? 'no trace sample'}.`;
  }
  const part = links.from > opts.windowFromMs + 60_000 ? ' in the last 24 hours of the window' : '';
  if (links.pairs === 0) {
    return `Time in queue${also} ${rabbitmq ? 'are' : 'is'} not shown: no producer/consumer pair in the sampled traces${part} (the trace context may not travel with the messages).`;
  }
  return `Time in queue${also} ${rabbitmq ? 'come' : 'comes'} from ${counted(links.pairs, 'producer/consumer pair')} in ${counted(links.traces, 'sampled trace')}${part}.`;
}

/**
 * The warning under the list when Tempo did not answer part of the trace search: a queue with
 * no pair in the sample (–) may have pairs in the part that is missing, and a RabbitMQ queue its
 * producers. Null for a whole sample, while it loads, and when there is no queue. Pure.
 */
export function traceSamplePartialNote(
  links: QueueLinksResponse | null,
  rows: Array<{ system: string }>
): string | null {
  if (!links?.partial || links.mode !== 'traces' || rows.length === 0) {
    return null;
  }
  const rabbitmq = rows.some((r) => r.system === 'rabbitmq')
    ? ', and RabbitMQ queues may miss producers and published rates'
    : '';
  return `Tempo did not answer part of the trace search, so the sample is partial: a queue showing – under Time in queue may have pairs in the missing part${rabbitmq}. Reload to try again.`;
}

/**
 * The line at the foot of a queue's page on its trace sample, from and to formatted by the
 * caller; null without a sample. A sample without a single pair says so. Pure.
 */
export function queueTraceSampleNote(
  traces: { mode: string; pairs: number; traces: number; from?: number },
  window: string
): string | null {
  if (traces.mode !== 'traces' || !traces.from) {
    return null;
  }
  if (traces.pairs === 0) {
    return `Time in queue and trace-based links are not shown: no producer/consumer pair in the sampled traces, ${window} (the trace context may not travel with the messages).`;
  }
  return `Time in queue and trace-based links from ${counted(traces.pairs, 'producer/consumer pair')} in ${counted(traces.traces, 'sampled trace')}, ${window}.`;
}
