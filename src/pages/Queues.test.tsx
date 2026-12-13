import React from 'react';
import { render, screen, fireEvent, within, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import Queues from './Queues';
import { QueueLinksResponse, QueueRow, QueuesResponse } from '../api/queues';

function row(over: Partial<QueueRow>): QueueRow {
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
    publishSeries: [0, 0],
    processSeries: [1, 1],
    states: [],
    ...over,
  };
}

const mockList: QueuesResponse = {
  times: [0, 60_000],
  seconds: [60, 60],
  stepMs: 60_000,
  brokerScope: 'all',
  queues: [
    row({
      name: 'invoices',
      processed: 0,
      processRate: 0,
      consumers: [],
      broker: {
        ready: 400,
        unacked: 0,
        backlog: 400,
        consumers: 0,
        consumersSeen: 2,
        growing: true,
        backlogSeries: [10, 400],
        instances: [
          {
            broker: 'eu/main',
            ready: 400,
            unacked: 0,
            backlog: 400,
            consumers: 0,
            consumersSeen: 2,
            growing: true,
            scoped: true,
          },
        ],
      },
      states: [
        { kind: 'no-consumers', severity: 'critical', detail: '400 messages waiting and no consumer' },
        { kind: 'backlog-growing', severity: 'warning', detail: 'Backlog rose from 10 to 400' },
      ],
    }),
    row({}),
    row({
      name: 'orders.exchange',
      kind: 'exchange',
      publishRate: 1,
      published: 60,
      processed: 0,
      processRate: 0,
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
    }),
    row({ system: 'kafka', name: 'payments', publishRate: 2, published: 120 }),
  ],
};

const mockLinks: QueueLinksResponse = {
  mode: 'traces',
  from: 0,
  to: 1,
  traces: 12,
  pairs: 12,
  patches: [
    {
      system: 'rabbitmq',
      name: 'orders',
      kind: 'queue',
      timeInQueue: { p50Ms: 12, p95Ms: 40, maxMs: 90, samples: 12 },
      publishRate: 1,
      producers: [
        {
          service: 'checkout',
          operation: 'publish orders.exchange',
          rate: 1,
          count: 60,
          errors: 0,
          errorRate: 0,
          via: 'orders.exchange',
          share: 1,
        },
      ],
    },
    { system: 'rabbitmq', name: 'orders.exchange', kind: 'exchange', routesTo: ['orders'], folded: true },
  ],
};

let mockResolveLinks: (v: QueueLinksResponse) => void = () => undefined;
const mockGetQueues = jest.fn(() => Promise.resolve(mockList));
const mockGetQueueLinks = jest.fn(
  () =>
    new Promise<QueueLinksResponse>((resolve) => {
      mockResolveLinks = resolve;
    })
);

jest.mock('../api/queues', () => ({
  getQueues: (...a: unknown[]) => (mockGetQueues as (...x: unknown[]) => Promise<unknown>)(...a),
  getQueueLinks: (...a: unknown[]) => (mockGetQueueLinks as (...x: unknown[]) => Promise<unknown>)(...a),
}));

jest.mock('../utils/datasources', () => ({
  usePluginDatasources: () => ({ logsUid: 'loki', metricsUid: 'mimir', tracesUid: 'tempo' }),
  useConfiguredEnvironments: () => ['prod', 'dev'],
}));

jest.mock('../components/HeaderTimeControls', () => ({ HeaderTimeControls: () => null }));

function renderQueues(route = '/queues') {
  return render(
    <MemoryRouter initialEntries={[route]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
      <Queues />
    </MemoryRouter>
  );
}

describe('Queues', () => {
  beforeEach(() => {
    mockGetQueues.mockClear();
    mockGetQueueLinks.mockClear();
  });

  it('lists the queues with their states, attention first', async () => {
    renderQueues();
    const table = await screen.findByTestId('queues-table');
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByText('invoices')).toBeInTheDocument();
    expect(within(rows[0]).getByText('No consumers')).toBeInTheDocument();
    expect(within(rows[0]).getByText('Backlog growing')).toBeInTheDocument();
    expect(within(rows[0]).getByText('400')).toBeInTheDocument();
    expect(screen.getByText('payments')).toBeInTheDocument();
    // The exchange waits for the trace sample.
    expect(screen.queryByText('orders.exchange')).not.toBeInTheDocument();
    expect(mockGetQueues).toHaveBeenCalledTimes(1);
  });

  it('marks dead-letter and retry queues', async () => {
    mockGetQueues.mockImplementationOnce(() =>
      Promise.resolve({
        ...mockList,
        queues: [
          row({
            name: 'claims.dead-letter',
            role: 'dead-letter',
            source: 'claims',
            consumers: [],
            processed: 0,
            states: [
              { kind: 'dead-letters', severity: 'critical', detail: '6 messages the consumer of claims gave up on' },
            ],
          }),
          row({ name: 'claims.retry', role: 'retry', source: 'claims', states: [] }),
        ],
      })
    );
    renderQueues();
    const table = await screen.findByTestId('queues-table');
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByText('claims.dead-letter')).toBeInTheDocument();
    expect(within(rows[0]).getByText('Dead letter')).toBeInTheDocument();
    expect(within(rows[0]).getByText('Failed messages')).toBeInTheDocument();
    expect(within(rows[1]).getByText('Retry')).toBeInTheDocument();
  });

  it('shows an unknown consumer count as ?, not a red 0', async () => {
    const broker = {
      ready: 400,
      unacked: 0,
      backlog: 400,
      consumers: 0,
      consumersSeen: 0,
      consumersUnknown: true,
      growing: false,
      backlogSeries: [400, 400],
      instances: [],
    };
    mockGetQueues.mockImplementationOnce(() =>
      Promise.resolve({ ...mockList, queues: [row({ name: 'audit', consumers: [], broker, states: [] })] })
    );
    renderQueues();
    const table = await screen.findByTestId('queues-table');
    const cell = within(within(table).getAllByRole('row')[1]).getByTitle(
      'The broker reports no consumer count for this queue'
    );
    expect(cell).toHaveTextContent('?');
  });

  it('applies the trace sample: time in queue, producers, folded exchange', async () => {
    renderQueues();
    await screen.findByTestId('queues-table');
    await waitFor(() => expect(mockGetQueueLinks).toHaveBeenCalled());
    mockResolveLinks(mockLinks);
    expect(await screen.findByText(/12\.0ms \/ 40\.0ms/)).toBeInTheDocument();
    expect(screen.getByText('checkout')).toBeInTheDocument();
    expect(screen.queryByText('orders.exchange')).not.toBeInTheDocument();
    expect(screen.getByText(/12 producer\/consumer pairs in 12 sampled traces/)).toBeInTheDocument();
  });

  it('warns when Tempo did not answer part of the trace search', async () => {
    renderQueues();
    await screen.findByTestId('queues-table');
    await waitFor(() => expect(mockGetQueueLinks).toHaveBeenCalled());
    mockResolveLinks({ ...mockLinks, partial: true, note: 'Tempo did not answer part of the trace search' });
    expect(await screen.findByText(/12 producer\/consumer pairs in 12 sampled traces/)).toBeInTheDocument();
    expect(
      screen.getByText(
        /the sample is partial: a queue showing – under Time in queue may have pairs in the missing part/
      )
    ).toBeInTheDocument();
  });

  it('does not warn about a whole trace sample', async () => {
    renderQueues();
    await screen.findByTestId('queues-table');
    await waitFor(() => expect(mockGetQueueLinks).toHaveBeenCalled());
    mockResolveLinks(mockLinks);
    expect(await screen.findByText(/12 producer\/consumer pairs in 12 sampled traces/)).toBeInTheDocument();
    expect(screen.queryByText(/the sample is partial/)).not.toBeInTheDocument();
  });

  it('says why time in queue is empty instead of counting 0 pairs in 0 traces', async () => {
    mockGetQueues.mockImplementationOnce(() =>
      Promise.resolve({
        ...mockList,
        queues: [row({ system: 'kafka', name: 'orders', publishRate: 1, published: 60 })],
      })
    );
    renderQueues();
    await screen.findByTestId('queues-table');
    await waitFor(() => expect(mockGetQueueLinks).toHaveBeenCalled());
    mockResolveLinks({ ...mockLinks, traces: 0, pairs: 0, patches: [] });
    expect(
      await screen.findByText(
        'Time in queue is not shown: no producer/consumer pair in the sampled traces (the trace context may not travel with the messages).'
      )
    ).toBeInTheDocument();
    expect(screen.queryByText(/0 producer\/consumer pairs/)).not.toBeInTheDocument();
    expect(screen.queryByText(/RabbitMQ/)).not.toBeInTheDocument();
  });

  it('explains what Processed sums', async () => {
    renderQueues();
    await screen.findByTestId('queues-table');
    expect(screen.getByRole('columnheader', { name: /Processed/ })).toHaveAttribute(
      'title',
      expect.stringContaining('summed over the consumer services')
    );
  });

  it('shows the exchange when the trace sample has nothing', async () => {
    renderQueues();
    await screen.findByTestId('queues-table');
    await waitFor(() => expect(mockGetQueueLinks).toHaveBeenCalled());
    mockResolveLinks({ ...mockLinks, mode: 'unavailable', note: 'Tempo did not answer', patches: [] });
    expect(await screen.findByText('orders.exchange')).toBeInTheDocument();
  });

  it('filters by search, system and attention', async () => {
    renderQueues();
    await screen.findByTestId('queues-table');
    fireEvent.click(screen.getByText(/^Needs attention/));
    expect(await screen.findByText('invoices')).toBeInTheDocument();
    expect(screen.queryByText('payments')).not.toBeInTheDocument();
    fireEvent.click(screen.getByText(/^Needs attention/));
    fireEvent.click(await screen.findByText('Kafka (1)'));
    expect(await screen.findByText('payments')).toBeInTheDocument();
    expect(screen.queryByText('invoices')).not.toBeInTheDocument();
  });

  it('searches services too', async () => {
    renderQueues('/queues?queuesQ=fulfil');
    await screen.findByTestId('queues-table');
    expect(screen.getByText('orders')).toBeInTheDocument();
    expect(screen.queryByText('invoices')).not.toBeInTheDocument();
  });
});
