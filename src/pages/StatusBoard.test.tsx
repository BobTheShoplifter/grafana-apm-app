import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import StatusBoard from './StatusBoard';
import { getServices } from '../api/client';

jest.mock('../api/client', () => ({
  getServices: jest.fn().mockResolvedValue([
    {
      name: 'api-gw',
      namespace: 'myteam',
      environment: 'prod',
      rate: 42.5,
      errorRate: 0.3,
      p95Duration: 120,
      durationUnit: 'ms',
    },
    {
      name: 'payment',
      namespace: 'myteam',
      environment: 'prod',
      rate: 8,
      errorRate: 7.3,
      p95Duration: 3200,
      durationUnit: 'ms',
    },
  ]),
}));

function renderBoard(namespace = 'myteam', search = '') {
  return render(
    <MemoryRouter
      initialEntries={[`/a/nais-apm-app/namespaces/${namespace}/status${search}`]}
      future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
    >
      <Routes>
        <Route path="/a/nais-apm-app/namespaces/:namespace/status" element={<StatusBoard />} />
      </Routes>
    </MemoryRouter>
  );
}

describe('StatusBoard', () => {
  it('renders without crashing', () => {
    const { container } = renderBoard();
    expect(container).toBeTruthy();
  });

  it('shows the namespace in the title', async () => {
    renderBoard();
    expect(await screen.findByText(/myteam — Status Board/)).toBeInTheDocument();
  });

  it('renders service cards after loading', async () => {
    renderBoard();
    expect(await screen.findByText('api-gw')).toBeInTheDocument();
    expect(await screen.findByText('payment')).toBeInTheDocument();
  });

  it('shows an absolute window in the shared time picker and keeps its own refresh interval', async () => {
    renderBoard('myteam', '?from=2026-12-11T03:13:00.000Z&to=2026-12-11T04:01:45.000Z&refresh=300000');
    expect(await screen.findByText('api-gw')).toBeInTheDocument();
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
        { namespace: 'myteam' }
      )
    );
  });
});
