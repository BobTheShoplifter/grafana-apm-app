import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import Dependencies from './Dependencies';
import { getGlobalDependencies } from '../api/client';

jest.mock('../api/client', () => ({
  getGlobalDependencies: jest.fn(() =>
    Promise.resolve({
      dependencies: [
        {
          name: 'orders-db',
          type: 'postgresql',
          rate: 2,
          errorRate: 0,
          p95Duration: 12,
          durationUnit: 'ms',
          impact: 0.5,
        },
      ],
    })
  ),
}));

jest.mock('../utils/datasources', () => ({
  useConfiguredEnvironments: () => [],
}));

function renderPage(route: string) {
  return render(
    <MemoryRouter initialEntries={[route]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
      <Dependencies />
    </MemoryRouter>
  );
}

describe('Dependencies', () => {
  it('shows an absolute window from the URL in the shared time picker, not as a raw ISO value', async () => {
    renderPage('/dependencies?from=2026-12-11T03:13:00.000Z&to=2026-12-11T04:01:45.000Z');
    expect(await screen.findByText('orders-db')).toBeInTheDocument();
    expect(screen.getByTestId('header-time-controls')).toBeInTheDocument();
    expect(screen.getByText('2026-12-11 03:13:00 to 2026-12-11 04:01:45')).toBeInTheDocument();
    expect(screen.queryByDisplayValue(/2026-12-11T03:13/)).not.toBeInTheDocument();
    await waitFor(() =>
      expect(getGlobalDependencies).toHaveBeenLastCalledWith(
        Date.parse('2026-12-11T03:13:00.000Z'),
        Date.parse('2026-12-11T04:01:45.000Z'),
        undefined
      )
    );
  });

  it('keeps a relative range relative', async () => {
    renderPage('/dependencies?from=now-6h&to=now');
    expect(await screen.findByText('orders-db')).toBeInTheDocument();
    expect(screen.getByText(/Last 6 hours/i)).toBeInTheDocument();
  });
});
