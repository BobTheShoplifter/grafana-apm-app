import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import OpsStatusBoard from './OpsStatusBoard';
import { getServices } from '../api/client';

jest.mock('../api/client', () => ({
  getServices: jest.fn(() =>
    Promise.resolve([
      {
        name: 'checkout',
        namespace: 'shop',
        environment: 'prod',
        rate: 5,
        errorRate: 0,
        p95Duration: 80,
        durationUnit: 'ms',
      },
    ])
  ),
}));

// One stable answer, as the hook's state is: a new watchlist array on every render would make
// the board refetch forever.
const mockWatchlist = {
  watchlist: [{ namespace: 'shop', service: 'checkout', environment: 'prod' }],
  loading: false,
  error: null,
  add: jest.fn(),
  remove: jest.fn(),
  has: () => true,
  refetch: jest.fn(),
};

jest.mock('../utils/useOpsWatchlist', () => ({
  ...jest.requireActual('../utils/useOpsWatchlist'),
  useOpsWatchlist: () => mockWatchlist,
}));

function renderBoard(route: string) {
  return render(
    <MemoryRouter initialEntries={[route]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
      <OpsStatusBoard />
    </MemoryRouter>
  );
}

describe('OpsStatusBoard', () => {
  it('shows an absolute window in the shared time picker and keeps its own refresh interval', async () => {
    renderBoard('/ops?from=2026-12-11T03:13:00.000Z&to=2026-12-11T04:01:45.000Z&refresh=300000');
    expect(await screen.findByText('checkout')).toBeInTheDocument();
    expect(screen.getByText('2026-12-11 03:13:00 to 2026-12-11 04:01:45')).toBeInTheDocument();
    expect(screen.queryByDisplayValue(/2026-12-11T03:13/)).not.toBeInTheDocument();
    // The board's own refresh param (milliseconds) still drives its interval picker.
    expect(screen.getByDisplayValue('5m')).toBeInTheDocument();
    await waitFor(() =>
      expect(getServices).toHaveBeenCalledWith(
        Date.parse('2026-12-11T03:13:00.000Z'),
        Date.parse('2026-12-11T04:01:45.000Z'),
        60,
        false,
        { services: ['shop/checkout'] }
      )
    );
  });
});
