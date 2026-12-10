import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { RuntimeTab } from './RuntimeTab';
import { getRuntimeMetrics, NodeJSRuntime } from '../../api/client';

jest.mock('../../api/client', () => ({
  getRuntimeMetrics: jest.fn(),
}));

const MiB = 1024 * 1024;

function nodejs(over: Partial<NodeJSRuntime>): NodeJSRuntime {
  return {
    status: 'detected',
    eventLoopP99: 0.012,
    eventLoopP90: 0.011,
    eventLoopP50: 0.01,
    eventLoopMean: 0.01,
    eventLoopUtil: 0.1,
    heapUsed: 56 * MiB,
    heapTotal: 64 * MiB,
    externalMem: 4 * MiB,
    rss: 180 * MiB,
    gcRate: 0.5,
    activeHandles: 12,
    activeRequests: 0,
    cpuUsage: 0.05,
    openFds: 30,
    maxFds: 1024,
    podCount: 2,
    ...over,
  };
}

async function renderCard(n: NodeJSRuntime) {
  (getRuntimeMetrics as jest.Mock).mockResolvedValue({ nodejs: n });
  render(<RuntimeTab service="api" namespace="shop" fromMs={0} toMs={60_000} />);
  await screen.findByText('Node.js Runtime');
  // The memory group: the card's group whose title is "Memory".
  return screen.getByText('Memory').parentElement as HTMLElement;
}

describe('RuntimeTab Node.js heap', () => {
  beforeEach(() => jest.clearAllMocks());

  it('measures heap used against the heap limit, not the committed heap', async () => {
    const memory = await renderCard(nodejs({ heapLimit: 2240 * MiB }));

    expect(within(memory).getByText('Heap used')).toBeInTheDocument();
    expect(within(memory).getByText('56.0 MiB')).toBeInTheDocument();
    expect(within(memory).getByText('Heap limit')).toBeInTheDocument();
    expect(within(memory).getByText('2.19 GiB')).toBeInTheDocument();
    expect(within(memory).getByText('Committed')).toBeInTheDocument();
    expect(within(memory).getByText('64.0 MiB')).toBeInTheDocument();
    // "Committed" explains itself: to screen readers, and in a tooltip on hover or focus.
    const help = within(memory).getByLabelText(/heap V8 has reserved so far/);
    fireEvent.focus(help);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(/heap V8 has reserved so far/);

    // 56 / 2240 = 2.5% (reads 3%), not 56 / 64 = 88%.
    expect(within(memory).getByText('3%')).toBeInTheDocument();
    expect(within(memory).queryByText('88%')).not.toBeInTheDocument();
    const bar = within(memory).getByTestId('utilization-bar');
    expect(within(bar).getByText('3%')).toBeInTheDocument();
    expect(within(memory).queryByText('88%')).not.toBeInTheDocument();
    // The committed heap shows as the lighter fill behind the used one: 64 / 2240.
    const reserved = within(bar).getByTestId('utilization-bar-reserved');
    expect(parseFloat(reserved.style.width)).toBeCloseTo((64 / 2240) * 100, 3);
  });

  it('warns when heap used passes 80% of the limit', async () => {
    const memory = await renderCard(nodejs({ heapUsed: 1900 * MiB, heapTotal: 1950 * MiB, heapLimit: 2240 * MiB }));
    const used = within(memory).getByText('1.86 GiB');
    // The warn style is a different class from the plain value's.
    const limitValue = within(memory).getByText('2.19 GiB');
    expect(used.className).not.toEqual(limitValue.className);
    expect(within(within(memory).getByTestId('utilization-bar')).getByText('85%')).toBeInTheDocument();
  });

  it('keeps the plain style under 80% of the limit', async () => {
    const memory = await renderCard(nodejs({ heapUsed: 1000 * MiB, heapTotal: 1100 * MiB, heapLimit: 2240 * MiB }));
    const used = within(memory).getByText('1000.0 MiB');
    const limitValue = within(memory).getByText('2.19 GiB');
    expect(used.className).toEqual(limitValue.className);
  });

  it('shows the numbers without a bar when the exporter has no limit series', async () => {
    const memory = await renderCard(nodejs({ heapLimit: 0 }));

    expect(within(memory).getByText('Heap used')).toBeInTheDocument();
    expect(within(memory).getByText('56.0 MiB')).toBeInTheDocument();
    expect(within(memory).getByText('Committed')).toBeInTheDocument();
    expect(within(memory).getByText('64.0 MiB')).toBeInTheDocument();
    expect(within(memory).queryByText('Heap limit')).not.toBeInTheDocument();
    expect(within(memory).queryByTestId('utilization-bar')).not.toBeInTheDocument();
    expect(within(memory).queryByText(/%$/)).not.toBeInTheDocument();
  });

  it('shows the Node.js version with one v, whether or not the exporter sends one', async () => {
    await renderCard(
      nodejs({
        versions: [
          { version: 'v24.22.1', count: 1 },
          { version: '22.15.0', count: 1 },
        ],
      })
    );
    expect(screen.getByText('v24.22.1')).toBeInTheDocument();
    expect(screen.getByText('v22.15.0')).toBeInTheDocument();
    expect(screen.queryByText(/^vv/)).not.toBeInTheDocument();
  });

  it('treats a missing heapLimit field like no limit series', async () => {
    const memory = await renderCard(nodejs({}));
    expect(within(memory).queryByTestId('utilization-bar')).not.toBeInTheDocument();
    expect(within(memory).getByText('Committed')).toBeInTheDocument();
  });
});
