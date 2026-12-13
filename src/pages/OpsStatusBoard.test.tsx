import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import OpsStatusBoard from './OpsStatusBoard';
import { getServices } from '../api/client';
import { config } from '@grafana/runtime';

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
const WATCHLIST = [{ namespace: 'shop', service: 'checkout', environment: 'prod' }];
const mockWatchlist = {
  watchlist: WATCHLIST as Array<{ namespace: string; service: string; environment?: string }>,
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

afterEach(() => {
  mockWatchlist.watchlist = WATCHLIST;
});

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

  it('keeps a watched service that sends nothing as a NO DATA card', async () => {
    mockWatchlist.watchlist = [
      ...WATCHLIST,
      { namespace: 'shop', service: 'payments', environment: 'prod' },
      // Saved before entries had an environment: checkout sends in prod, so it is not silent.
      { namespace: 'shop', service: 'checkout' },
    ];
    renderBoard('/ops?rotation=0');
    expect(await screen.findByRole('button', { name: 'payments: No Data' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^checkout: / })).not.toHaveAccessibleName('checkout: No Data');
    expect(screen.getAllByText('NO DATA')).toHaveLength(1);
  });

  it('shows a service sending in an environment for an entry saved without one', async () => {
    mockWatchlist.watchlist = [{ namespace: 'shop', service: 'checkout' }];
    renderBoard('/ops?rotation=0');
    expect(await screen.findByRole('button', { name: /^checkout: / })).not.toHaveAccessibleName('checkout: No Data');
    expect(screen.queryByText('NO DATA')).not.toBeInTheDocument();
  });

  it('leaves a silent service out when the environment filter excludes it', async () => {
    mockWatchlist.watchlist = [...WATCHLIST, { namespace: 'shop', service: 'payments', environment: 'dev' }];
    renderBoard('/ops?rotation=0&environment=prod');
    expect(await screen.findByText('checkout')).toBeInTheDocument();
    expect(screen.queryByText('payments')).not.toBeInTheDocument();
  });

  it("links the plugin configuration under Grafana's sub-path", async () => {
    const subUrl = config.appSubUrl;
    config.appSubUrl = '/grafana';
    try {
      mockWatchlist.watchlist = [];
      renderBoard('/ops');
      expect(await screen.findByRole('link', { name: 'plugin configuration' })).toHaveAttribute(
        'href',
        '/grafana/plugins/nais-apm-app'
      );
    } finally {
      config.appSubUrl = subUrl;
    }
  });
});
