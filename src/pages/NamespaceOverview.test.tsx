import React, { useEffect } from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, NavigateFunction, Route, Routes, useNavigate } from 'react-router-dom';
import NamespaceOverview from './NamespaceOverview';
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
  getServiceMap: jest.fn(() => Promise.resolve({ nodes: [], edges: [] })),
  getNamespaceDependencies: jest.fn(() => Promise.resolve({ dependencies: [] })),
  getNamespaceAlerts: jest.fn(() => Promise.resolve({ rules: [] })),
}));

// The changes list fetches its own data; the graph needs a browser layout engine.
jest.mock('./namespace/NamespaceChanges', () => ({ NamespaceChanges: () => null }));
jest.mock('../components/ServiceGraph', () => ({
  toGraphData: () => ({ graphNodes: [], graphEdges: [] }),
  ServiceGraph: () => null,
}));
jest.mock('../components/CopyMermaidButton', () => ({ CopyMermaidButton: () => null }));

// The router's navigate, to change the URL from a test as the page's own controls would.
const router: { navigate?: NavigateFunction } = {};
function GrabNavigate() {
  const navigate = useNavigate();
  useEffect(() => {
    router.navigate = navigate;
  }, [navigate]);
  return null;
}

function renderPage(search: string, namespace = 'shop') {
  return render(
    <MemoryRouter
      initialEntries={[`/namespaces/${namespace}${search}`]}
      future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
    >
      <GrabNavigate />
      <Routes>
        <Route path="/namespaces/:namespace" element={<NamespaceOverview />} />
      </Routes>
    </MemoryRouter>
  );
}

describe('NamespaceOverview', () => {
  it('shows an absolute window from the URL in the shared time picker, not as a raw ISO value', async () => {
    renderPage('?from=2026-12-11T03:13:00.000Z&to=2026-12-11T04:01:45.000Z');
    expect(await screen.findAllByText('checkout')).not.toHaveLength(0);
    expect(screen.getByTestId('header-time-controls')).toBeInTheDocument();
    expect(screen.getByText('2026-12-11 03:13:00 to 2026-12-11 04:01:45')).toBeInTheDocument();
    expect(screen.queryByDisplayValue(/2026-12-11T03:13/)).not.toBeInTheDocument();
    await waitFor(() =>
      expect(getServices).toHaveBeenCalledWith(
        Date.parse('2026-12-11T03:13:00.000Z'),
        Date.parse('2026-12-11T04:01:45.000Z'),
        60,
        false,
        { namespace: 'shop' }
      )
    );
  });

  it('drops the "was N" deltas after switching to an absolute range', async () => {
    renderPage('');
    expect(await screen.findAllByText('was 0')).toHaveLength(1);

    await act(async () =>
      router.navigate!('/namespaces/shop?from=2026-12-11T03:00:00.000Z&to=2026-12-11T04:00:00.000Z')
    );
    await waitFor(() => expect(screen.queryByText(/^was \d+$/)).not.toBeInTheDocument());
  });

  it('reads a namespace with a % in its name', async () => {
    renderPage('', encodeURIComponent('50%off'));
    expect(await screen.findByRole('heading', { name: '50%off' })).toBeInTheDocument();
    await waitFor(() =>
      expect(getServices).toHaveBeenCalledWith(expect.any(Number), expect.any(Number), 60, false, {
        namespace: '50%off',
      })
    );
  });
});
