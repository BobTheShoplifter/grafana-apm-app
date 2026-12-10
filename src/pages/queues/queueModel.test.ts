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
  sortRow,
  systemLabel,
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
