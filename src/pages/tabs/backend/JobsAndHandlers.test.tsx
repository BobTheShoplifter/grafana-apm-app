import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { JobsAndHandlers } from './JobsAndHandlers';
import { getServiceHandlers, HandlerRow, ServiceHandlersResponse } from '../../../api/handlers';

jest.mock('../../../api/handlers', () => ({
  ...jest.requireActual('../../../api/handlers'),
  getServiceHandlers: jest.fn(),
}));

function row(over: Partial<HandlerRow>): HandlerRow {
  return {
    type: 'cron',
    controller: 'Scheduler',
    handler: 'tick',
    name: 'Scheduler.tick',
    calls: 60,
    rate: 60 / 3600,
    errors: 0,
    rejected: 0,
    errorRate: 0,
    p50Ms: 12,
    p95Ms: 20,
    p99Ms: 22,
    latencyCapMs: 300_000,
    ...over,
  };
}

function respond(over: Partial<ServiceHandlersResponse>) {
  (getServiceHandlers as jest.Mock).mockResolvedValue({
    handlers: [],
    exceptions: [],
    windowSeconds: 3600,
    ...over,
  });
}

const renderSection = () =>
  render(
    <MemoryRouter>
      <JobsAndHandlers service="api" namespace="shop" environment="prod-eu" fromMs={0} toMs={3_600_000} />
    </MemoryRouter>
  );

/** The handler names in table order. */
function names(): string[] {
  const table = screen.getByRole('table');
  return within(table)
    .getAllByRole('row')
    .slice(1)
    .map((r) => within(r).getAllByRole('cell')[1].textContent ?? '');
}

describe('JobsAndHandlers', () => {
  beforeEach(() => jest.clearAllMocks());

  it('lists the handlers busiest first, with type pills, calls, rate, errors and percentiles', async () => {
    respond({
      handlers: [
        row({}),
        row({
          type: 'ws',
          controller: 'ChatGateway',
          handler: 'sendMessage',
          name: 'ChatGateway.sendMessage',
          calls: 1000,
          rate: 1000 / 3600,
          errors: 40,
          rejected: 60,
          errorRate: 4,
          p50Ms: 5,
          p95Ms: 300_000,
          p99Ms: 300_000,
        }),
        row({
          type: 'event',
          controller: 'Consumer',
          handler: 'startConsumer',
          name: 'Consumer.startConsumer',
          calls: 0,
          rate: 0,
          p50Ms: 0,
          p95Ms: 0,
          p99Ms: 0,
        }),
        row({ type: 'rmq', controller: 'Orders', handler: 'bound ', name: 'Orders', calls: 10, rate: 10 / 3600 }),
      ],
    });
    renderSection();

    expect(await screen.findByText('Jobs & handlers')).toBeInTheDocument();
    expect(screen.getByText("Counted from every call, including handlers that aren't traced")).toBeInTheDocument();
    expect(getServiceHandlers).toHaveBeenCalledWith('shop', 'api', 0, 3_600_000, 'prod-eu');

    expect(names()).toEqual(['ChatGateway.sendMessage', 'Scheduler.tick', 'Orders', 'Consumer.startConsumer']);
    for (const pill of ['WebSocket', 'Cron', 'RabbitMQ', 'Event']) {
      expect(screen.getByText(pill)).toBeInTheDocument();
    }

    const ws = screen.getByText('ChatGateway.sendMessage').closest('tr') as HTMLElement;
    expect(within(ws).getByText('1,000')).toBeInTheDocument();
    expect(within(ws).getByText('0.28/s')).toBeInTheDocument();
    const errors = within(ws).getByText('4.0%');
    expect(errors.getAttribute('title')).toContain('40 errors of 1,000 calls');
    expect(errors.getAttribute('title')).toContain('60 rejected');
    expect(within(ws).getByText('5.0ms')).toBeInTheDocument();
    expect(within(ws).getAllByText('≥ 300.00s')).toHaveLength(2);

    const cron = screen.getByText('Scheduler.tick').closest('tr') as HTMLElement;
    expect(within(cron).getByText('1.0/min')).toBeInTheDocument();
    expect(within(cron).getByText('0.0%')).toBeInTheDocument();

    // A handler not called in the window: listed, with dashes.
    const idle = screen.getByText('Consumer.startConsumer').closest('tr') as HTMLElement;
    expect(within(idle).getAllByText('–')).toHaveLength(5);
  });

  it('sorts by a column', async () => {
    respond({
      handlers: [
        row({ name: 'A.slow', handler: 'slow', calls: 10, p95Ms: 900 }),
        row({ name: 'B.busy', handler: 'busy', calls: 100, p95Ms: 10 }),
      ],
    });
    renderSection();
    await screen.findByText('Jobs & handlers');
    expect(names()).toEqual(['B.busy', 'A.slow']);
    fireEvent.click(screen.getByRole('button', { name: /p95/ }));
    expect(names()).toEqual(['A.slow', 'B.busy']);
    fireEvent.click(screen.getByRole('button', { name: /Handler/ }));
    fireEvent.click(screen.getByRole('button', { name: /Handler/ }));
    expect(names()).toEqual(['A.slow', 'B.busy']);
  });

  it('lists the exceptions per handler type', async () => {
    respond({
      handlers: [row({ errors: 3, errorRate: 5 })],
      exceptions: [
        { type: 'cron', exception: 'QueryFailedError', expected: false, count: 12 },
        { type: 'cron', exception: 'TimeoutError', expected: false, count: 3 },
        { type: 'rmq', exception: 'ValidationError', expected: true, count: 4 },
      ],
    });
    renderSection();
    const box = await screen.findByTestId('handler-exceptions');
    expect(box).toHaveTextContent('Cron QueryFailedError 12, TimeoutError 3');
    expect(box).toHaveTextContent('RabbitMQ ValidationError 4 (expected)');
  });

  it('says which parts did not answer', async () => {
    respond({ handlers: [row({})], incomplete: ['latency'] });
    renderSection();
    expect(await screen.findByText(/did not answer for the latency/)).toBeInTheDocument();
  });

  it('renders nothing for a service without handler counters', async () => {
    respond({ handlers: [] });
    const { container } = renderSection();
    await new Promise((r) => setTimeout(r, 0));
    expect(getServiceHandlers).toHaveBeenCalled();
    expect(container).toBeEmptyDOMElement();
  });

  it('renders nothing while it looks', () => {
    (getServiceHandlers as jest.Mock).mockReturnValue(new Promise(() => undefined));
    const { container } = renderSection();
    expect(container).toBeEmptyDOMElement();
  });

  it('says when the handlers could not be read', async () => {
    (getServiceHandlers as jest.Mock).mockRejectedValue(new Error('metrics store down'));
    renderSection();
    expect(await screen.findByText(/Could not load the jobs and handlers/)).toBeInTheDocument();
  });
});
