import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import Dependencies from './Dependencies';
import { getGlobalDependencies } from '../api/client';

jest.mock('../api/client', () => ({
  getGlobalDependencies: jest.fn((_from: number, _to: number, env?: string) =>
    Promise.resolve({
      dependencies:
        env === 'dev'
          ? []
          : [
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

let mockEnvironments: string[] = [];
jest.mock('../utils/datasources', () => ({
  useConfiguredEnvironments: () => mockEnvironments,
}));

function Location() {
  const { pathname, search } = useLocation();
  return <div data-testid="location">{pathname + search}</div>;
}

function renderPage(route: string) {
  return render(
    <MemoryRouter initialEntries={[route]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
      <Dependencies />
      <Location />
    </MemoryRouter>
  );
}

beforeEach(() => {
  mockEnvironments = [];
});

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

  it('opens a dependency with the environment and the time range', async () => {
    renderPage('/dependencies?from=now-7d&to=now&environment=prod');
    fireEvent.click(await screen.findByText('orders-db'));
    const url = new URL(screen.getByTestId('location').textContent!, 'http://localhost');
    expect(url.pathname).toBe('/a/nais-apm-app/dependencies/orders-db');
    expect(url.searchParams.get('environment')).toBe('prod');
    expect(url.searchParams.get('from')).toBe('now-7d');
    expect(url.searchParams.get('to')).toBe('now');
  });

  it('keeps the environment picker when the environment has no dependencies', async () => {
    mockEnvironments = ['prod', 'dev'];
    renderPage('/dependencies?environment=dev');
    expect(await screen.findByText('No dependencies detected')).toBeInTheDocument();
    expect(screen.getByPlaceholderText('Environment')).toBeInTheDocument();
  });

  it('keeps a relative range relative', async () => {
    renderPage('/dependencies?from=now-6h&to=now');
    expect(await screen.findByText('orders-db')).toBeInTheDocument();
    expect(screen.getByText(/Last 6 hours/i)).toBeInTheDocument();
  });
});
