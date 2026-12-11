import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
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

function renderPage(search: string) {
  return render(
    <MemoryRouter
      initialEntries={[`/namespaces/shop${search}`]}
      future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
    >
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
});
