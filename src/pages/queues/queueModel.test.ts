import { parseQueueSegment, queueSegment, QueueLinksResponse, QueueRow } from '../../api/queues';
import {
  attentionRank,
  brokerScopeNote,
  destinationNoun,
  displayName,
  formatAge,
  formatCount,
  formatPerSecond,
  matchesQueueSearch,
  needsAttention,
  queuePageParams,
  queuePagePath,
  queueTraceSampleNote,
  sortRow,
  systemLabel,
  traceSampleNote,
  traceSamplePartialNote,
  visibleQueueRows,
} from './queueModel';

function queueRow(over: Partial<QueueRow>): QueueRow {
  return {
    system: 'rabbitmq',
    name: 'orders',
    kind: 'queue',
    publishRate: 0,
    published: 0,
    processRate: 1,
    processed: 60,
    processErrors: 0,
    processErrorRate: 0,
    processP50Ms: 5,
    processP95Ms: 20,
    producers: [],
    consumers: [
      {
        service: 'fulfilment',
        namespace: 'shop',
        operation: 'orders process',
        rate: 1,
        count: 60,
        errors: 0,
        errorRate: 0,
      },
    ],
    publishSeries: [],
    processSeries: [1, 1],
    states: [],
    ...over,
  };
}

const exchange = queueRow({
  name: 'orders.exchange',
  kind: 'exchange',
  publishRate: 1,
  published: 60,
  processRate: 0,
  processed: 0,
  consumers: [],
  producers: [
    {
      service: 'checkout',
      namespace: 'shop',
      operation: 'publish orders.exchange',
      rate: 1,
      count: 60,
      errors: 0,
      errorRate: 0,
    },
  ],
});
const queue = queueRow({});

const links: QueueLinksResponse = {
  mode: 'traces',
  from: 0,
  to: 1,
  traces: 10,
  pairs: 10,
  patches: [
    {
      system: 'rabbitmq',
      name: 'orders',
      kind: 'queue',
      timeInQueue: { p50Ms: 12, p95Ms: 40, maxMs: 90, samples: 10 },
      publishRate: 0.5,
      publishEstimated: true,
      producers: [
        {
          service: 'checkout',
          operation: 'publish orders.exchange',
          rate: 0.5,
          count: 30,
          errors: 0,
          errorRate: 0,
          via: 'orders.exchange',
          share: 0.5,
        },
      ],
    },
    { system: 'rabbitmq', name: 'orders.exchange', kind: 'exchange', routesTo: ['orders'], folded: true },
  ],
};

describe('visibleQueueRows', () => {
  it('holds exchanges back while the trace sample loads', () => {
    expect(visibleQueueRows([exchange, queue], null, true).map((r) => r.name)).toEqual(['orders']);
  });

  it('folds an exchange into its queues and applies what the traces found', () => {
    const rows = visibleQueueRows([exchange, queue], links, false);
    expect(rows).toHaveLength(1);
    expect(rows[0].timeInQueue?.p95Ms).toBe(40);
    expect(rows[0].publishRate).toBe(0.5);
    expect(rows[0].publishEstimated).toBe(true);
    expect(rows[0].producers[0].via).toBe('orders.exchange');
  });

  it('shows every row as it is without a trace sample', () => {
    expect(visibleQueueRows([exchange, queue], null, false)).toHaveLength(2);
    expect(visibleQueueRows([exchange, queue], { ...links, mode: 'unavailable' }, false)).toHaveLength(2);
  });
});

describe('queue naming', () => {
  it('names systems and destinations', () => {
    expect(systemLabel('rabbitmq')).toBe('RabbitMQ');
    expect(systemLabel('')).toBe('Messaging');
    expect(systemLabel('custom')).toBe('custom');
    expect(destinationNoun('kafka', 'queue')).toBe('topic');
    expect(destinationNoun('rabbitmq', 'exchange')).toBe('exchange');
    expect(destinationNoun('aws_sqs', 'queue')).toBe('queue');
    expect(displayName({ name: '<default>', kind: 'exchange' })).toBe('Default exchange');
  });

  it('builds the page path and params', () => {
    // Grafana decodes %2F before routing, so a slash travels as ~2F (and ~ as ~7E).
    expect(queuePagePath({ system: '', name: 'a/b c' })).toBe('queues/_/a~2Fb%20c');
    expect(queuePagePath({ system: 'socket.io', name: '/recent-bets' })).toBe('queues/socket.io/~2Frecent-bets');
  });

  it('reads back every queue name it writes into a path', () => {
    for (const name of ['/recent-bets', 'a/b/c', 'x~2Fy', '~', 'orders', 'é ü/ß', '~7E/']) {
      expect(parseQueueSegment(decodeURIComponent(queueSegment(name)))).toBe(name);
    }
    expect(queuePageParams({ kind: 'exchange' }, 'prod')).toEqual({ kind: 'exchange', environment: 'prod' });
    expect(queuePageParams({ kind: 'queue' })).toEqual({});
  });
});

describe('attention', () => {
  const critical = queueRow({ states: [{ kind: 'no-consumers', severity: 'critical', detail: '' }] });
  const info = queueRow({ states: [{ kind: 'no-consumers', severity: 'info', detail: '' }] });
  it('ranks critical, then warning, then the rest', () => {
    expect(attentionRank(critical)).toBe(0);
    expect(attentionRank(queueRow({ states: [{ kind: 'backlog-growing', severity: 'warning', detail: '' }] }))).toBe(1);
    expect(attentionRank(info)).toBe(2);
    expect(needsAttention(info)).toBe(false);
    expect(needsAttention(critical)).toBe(true);
  });

  it('sorts attention first, then the busiest', () => {
    const busy = queueRow({ name: 'busy', processRate: 100 });
    const rows = [busy, critical].map(sortRow).sort((a, b) => (b.attention as number) - (a.attention as number));
    expect(rows[0].row).toBe(critical);
    expect(sortRow(queue).backlog).toBe(-1);
  });
});

describe('formatting', () => {
  it('formats rates people read', () => {
    expect(formatPerSecond(0)).toBe('0');
    expect(formatPerSecond(250)).toBe('250/s');
    expect(formatPerSecond(2.345)).toBe('2.3/s');
    expect(formatPerSecond(0.42)).toBe('0.42/s');
    expect(formatPerSecond(0.05)).toBe('3.0/min');
    expect(formatPerSecond(0.001)).toBe('3.6/h');
    expect(formatPerSecond(0.01)).toBe('36/h');
  });

  it('formats counts and ages', () => {
    expect(formatCount(1234)).toBe('1,234');
    expect(formatCount(2_500_000)).toBe('2.5M');
    expect(formatAge(42)).toBe('42s');
    expect(formatAge(200)).toBe('3m 20s');
    expect(formatAge(7500)).toBe('2h 5m');
    expect(formatAge(259200)).toBe('3d');
    expect(formatAge(97200)).toBe('1d 3h');
  });
});

describe('search and notes', () => {
  it('matches names, systems and services', () => {
    expect(matchesQueueSearch(queue, 'ORD')).toBe(true);
    expect(matchesQueueSearch(queue, 'rabbit')).toBe(true);
    expect(matchesQueueSearch(queue, 'fulfil')).toBe(true);
    expect(matchesQueueSearch(queue, 'payments')).toBe(false);
    expect(matchesQueueSearch(queue, ' ')).toBe(true);
  });

  it('notes an unscoped broker only under an environment filter', () => {
    expect(brokerScopeNote('unscoped', 'prod')).toContain('queueBrokerSelectors');
    expect(brokerScopeNote('unscoped', '')).toBeNull();
    expect(brokerScopeNote('environment', 'prod')).toBeNull();
  });
});

describe('trace sample notes', () => {
  const kafkaOnly = [{ system: 'kafka' }];
  const withRabbit = [{ system: 'kafka' }, { system: 'rabbitmq' }];
  const sample = (pairs: number, traces: number, from = 0): QueueLinksResponse => ({
    mode: 'traces',
    from,
    to: from + 3_600_000,
    pairs,
    traces,
    patches: [],
  });

  it('never counts an empty sample as if it were information', () => {
    const note = traceSampleNote(sample(0, 0), { tracesConfigured: true, rows: kafkaOnly, windowFromMs: 0 });
    expect(note).not.toMatch(/\b0 /);
    expect(note).toBe(
      'Time in queue is not shown: no producer/consumer pair in the sampled traces (the trace context may not travel with the messages).'
    );
    expect(traceSampleNote(sample(0, 0), { tracesConfigured: true, rows: withRabbit, windowFromMs: 0 })).toMatch(
      /^Time in queue and the producers of RabbitMQ queues are not shown: no producer\/consumer pair/
    );
  });

  it('names RabbitMQ only when the list has a RabbitMQ queue', () => {
    expect(traceSampleNote(sample(12, 9), { tracesConfigured: true, rows: kafkaOnly, windowFromMs: 0 })).toBe(
      'Time in queue comes from 12 producer/consumer pairs in 9 sampled traces.'
    );
    expect(traceSampleNote(sample(1, 1), { tracesConfigured: true, rows: withRabbit, windowFromMs: 0 })).toBe(
      'Time in queue and the producers of RabbitMQ queues come from 1 producer/consumer pair in 1 sampled trace.'
    );
    expect(traceSampleNote(null, { tracesConfigured: false, rows: kafkaOnly, windowFromMs: 0 })).toBe(
      'No traces datasource: time in queue is not shown.'
    );
    expect(traceSampleNote(null, { tracesConfigured: false, rows: withRabbit, windowFromMs: 0 })).toBe(
      'No traces datasource: time in queue and the producers of RabbitMQ queues are not shown.'
    );
  });

  it('warns when Tempo did not answer part of the trace search', () => {
    const partial = { ...sample(12, 9), partial: true };
    expect(traceSamplePartialNote(partial, kafkaOnly)).toBe(
      'Tempo did not answer part of the trace search, so the sample is partial: a queue showing – under Time in queue may have pairs in the missing part. Reload to try again.'
    );
    expect(traceSamplePartialNote(partial, withRabbit)).toMatch(
      /may have pairs in the missing part, and RabbitMQ queues may miss producers and published rates\./
    );
  });

  it('does not warn for a whole sample, while it loads, or without a queue', () => {
    expect(traceSamplePartialNote(sample(12, 9), kafkaOnly)).toBeNull();
    expect(traceSamplePartialNote(null, kafkaOnly)).toBeNull();
    expect(traceSamplePartialNote({ ...sample(12, 9), partial: true }, [])).toBeNull();
  });

  it('says nothing while the sample loads or when there is no queue', () => {
    expect(traceSampleNote(null, { tracesConfigured: true, rows: kafkaOnly, windowFromMs: 0 })).toBeNull();
    expect(traceSampleNote(sample(0, 0), { tracesConfigured: true, rows: [], windowFromMs: 0 })).toBeNull();
    expect(traceSampleNote(null, { tracesConfigured: false, rows: [], windowFromMs: 0 })).toBeNull();
  });

  it('keeps the unavailable reason and the narrowed window', () => {
    expect(
      traceSampleNote(
        { ...sample(0, 0), mode: 'unavailable', note: 'Tempo did not answer' },
        { tracesConfigured: true, rows: kafkaOnly, windowFromMs: 0 }
      )
    ).toBe('Time in queue: Tempo did not answer.');
    expect(
      traceSampleNote(sample(3, 2, 7 * 86_400_000), { tracesConfigured: true, rows: kafkaOnly, windowFromMs: 0 })
    ).toBe(
      'Time in queue comes from 3 producer/consumer pairs in 2 sampled traces in the last 24 hours of the window.'
    );
  });

  it("words a queue page's sample the same way", () => {
    const window = 'Dec 11 03:13 to Dec 11 04:01';
    expect(queueTraceSampleNote({ mode: 'traces', pairs: 0, traces: 0, from: 1 }, window)).toBe(
      'Time in queue and trace-based links are not shown: no producer/consumer pair in the sampled traces, Dec 11 03:13 to Dec 11 04:01 (the trace context may not travel with the messages).'
    );
    expect(queueTraceSampleNote({ mode: 'traces', pairs: 40, traces: 31, from: 1 }, window)).toBe(
      'Time in queue and trace-based links from 40 producer/consumer pairs in 31 sampled traces, Dec 11 03:13 to Dec 11 04:01.'
    );
    expect(queueTraceSampleNote({ mode: 'unavailable', pairs: 0, traces: 0 }, window)).toBeNull();
  });
});
