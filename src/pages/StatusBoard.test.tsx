import React, { useEffect } from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, NavigateFunction, Route, Routes, useNavigate } from 'react-router-dom';
import StatusBoard from './StatusBoard';
import { getServices, ServiceSummary } from '../api/client';

jest.mock('../api/client', () => ({
  getServices: jest.fn(),
}));

const SERVICES: ServiceSummary[] = [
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
];

const mockGetServices = getServices as jest.Mock;

beforeEach(() => {
  mockGetServices.mockReset();
  mockGetServices.mockResolvedValue(SERVICES);
});

// The router's navigate, to change the URL from a test as the page's own controls would.
const router: { navigate?: NavigateFunction } = {};
function GrabNavigate() {
  const navigate = useNavigate();
  useEffect(() => {
    router.navigate = navigate;
  }, [navigate]);
  return null;
}

function renderBoard(namespace = 'myteam', search = '') {
  return render(
    <MemoryRouter
      initialEntries={[`/a/nais-apm-app/namespaces/${namespace}/status${search}`]}
      future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
    >
      <GrabNavigate />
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

  it('hides the services of an environment the filter leaves out, instead of showing them as NO DATA', async () => {
    mockGetServices.mockResolvedValue([
      SERVICES[0],
      { ...SERVICES[0], name: 'worker', environment: 'dev', errorRate: 0, rate: 1, p95Duration: 80 },
    ]);
    renderBoard('myteam', '?size=md&rotation=0');
    expect(await screen.findByText('worker')).toBeInTheDocument();

    await act(async () =>
      router.navigate!('/a/nais-apm-app/namespaces/myteam/status?size=md&rotation=0&environment=prod')
    );
    await waitFor(() => expect(screen.queryByText('worker')).not.toBeInTheDocument());
    expect(screen.queryByText('NO DATA')).not.toBeInTheDocument();
    expect(screen.getByText('api-gw')).toBeInTheDocument();
  });

  it('drops the previous-period arrows after switching to an absolute range', async () => {
    const absoluteTo = Date.parse('2026-12-11T04:00:00.000Z');
    // The current window of the relative range, its previous window, and the absolute window.
    mockGetServices.mockImplementation((_from: number, to: number) =>
      Promise.resolve([{ ...SERVICES[0], rate: to === absoluteTo ? 50 : to > Date.now() - 60_000 ? 10 : 2 }])
    );
    const { container } = renderBoard('myteam', '?size=md&rotation=0');
    await waitFor(() => expect(container.textContent).toContain('↑'));

    await act(async () =>
      router.navigate!(
        '/a/nais-apm-app/namespaces/myteam/status?size=md&rotation=0&from=2026-12-11T03:00:00.000Z&to=2026-12-11T04:00:00.000Z'
      )
    );
    expect(await screen.findByText(/50\.00 req\/s/)).toBeInTheDocument();
    expect(container.textContent).not.toMatch(/[↑↓→]/);
  });

  it('reads a namespace with a % in its name', async () => {
    renderBoard(encodeURIComponent('50%off'));
    expect(await screen.findByText(/50%off — Status Board/)).toBeInTheDocument();
    await waitFor(() =>
      expect(getServices).toHaveBeenCalledWith(expect.any(Number), expect.any(Number), 60, false, {
        namespace: '50%off',
      })
    );
  });
});
