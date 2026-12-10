import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';
import { ServiceQueues } from './ServiceQueues';
import { QueueRow, ServiceQueuesResponse } from '../../api/queues';

function row(over: Partial<QueueRow>): QueueRow {
  return {
    system: 'rabbitmq',
    name: 'orders',
    kind: 'queue',
    publishRate: 0,
    published: 0,
    processRate: 1,
    processed: 60,
    processErrors: 3,
    processErrorRate: 5,
    processP50Ms: 5,
    processP95Ms: 20,
    producers: [],
    consumers: [{ service: 'fulfilment', operation: 'orders process', rate: 1, count: 60, errors: 3, errorRate: 5 }],
    publishSeries: [],
    processSeries: [1, 1],
    states: [{ kind: 'errors', severity: 'warning', detail: '3 of 60 failed' }],
    ...over,
  };
}

let mockResponse: ServiceQueuesResponse;
jest.mock('../../api/queues', () => ({
  getServiceQueues: () => Promise.resolve(mockResponse),
}));

describe('ServiceQueues', () => {
  it('lists what the service consumes and publishes, each opening its queue', async () => {
    mockResponse = {
      times: [0, 60_000],
      seconds: [60, 60],
      brokerScope: '',
      consumes: [row({})],
      produces: [
        row({ name: 'audit.exchange', kind: 'exchange', publishRate: 2, published: 120, consumers: [], states: [] }),
      ],
    };
    const onOpen = jest.fn();
    render(<ServiceQueues service="fulfilment" namespace="shop" fromMs={0} toMs={60_000} onOpenQueue={onOpen} />);
    expect(await screen.findByText('Consumes from')).toBeInTheDocument();
    expect(screen.getByText('orders')).toBeInTheDocument();
    expect(screen.getByText('Errors')).toBeInTheDocument();
    expect(screen.getByText('Publishes to')).toBeInTheDocument();
    expect(screen.getByText('Open the exchange to see the queues it feeds')).toBeInTheDocument();
    fireEvent.click(screen.getByText('audit.exchange'));
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ name: 'audit.exchange', kind: 'exchange' }));
  });

  it('renders nothing for a service without queues', async () => {
    mockResponse = { times: [], seconds: [], brokerScope: '', consumes: [], produces: [] };
    const { container } = render(
      <ServiceQueues service="api" namespace="" fromMs={0} toMs={60_000} onOpenQueue={() => undefined} />
    );
    await new Promise((r) => setTimeout(r, 0));
    expect(container.querySelector('[data-testid="service-queues"]')).toBeNull();
  });
});
