import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import DependencyDetail from './DependencyDetail';
import { refreshTimeRange } from '../utils/timeRange';

/**
 * The charts are scenes; @grafana/scenes and the scene builders are mocked so the test can see
 * what the page asks of them. The load-bearing part is the page's wiring, not a real chart.
 */
const mockRefreshes: Record<string, jest.Mock> = {};
function mockScene(label: string) {
  const onRefresh = jest.fn();
  mockRefreshes[label] = onRefresh;
  return { label, state: { $timeRange: { onRefresh } }, Component: () => null };
}

jest.mock('@grafana/scenes', () => {
  const panel = (): Record<string, unknown> => ({
    setTitle: () => panel(),
    setData: () => panel(),
    setUnit: () => panel(),
    build: () => ({}),
  });
  return {
    SceneTimeRange: jest.fn(),
    SceneQueryRunner: jest.fn(),
    SceneFlexLayout: jest.fn(),
    SceneFlexItem: jest.fn(),
    EmbeddedScene: jest.fn().mockImplementation(() => mockScene('red')),
    PanelBuilders: { timeseries: panel },
    behaviors: { CursorSync: jest.fn() },
  };
});

jest.mock('./dependency/dependencyScene', () => ({
  buildDependencySummaryScene: () => mockScene('summary'),
  buildDependencyOperationsScene: () => mockScene('operations'),
}));

jest.mock('../components/Explain/ExplainChartAction', () => ({ withExplain: (scene: unknown) => scene }));
jest.mock('../components/TraceDrawer/TraceDrawer', () => ({ TraceDrawer: () => null }));
jest.mock('../components/TraceDrawer/traceDrawerData', () => ({ traceDrawerData: (data: unknown) => data }));
jest.mock('../components/HeaderTimeControls', () => ({ HeaderTimeControls: () => null }));
jest.mock('./dependency/DependencyViews', () => ({
  DependencyCalls: () => null,
  DependencyOperations: () => null,
  formatTotal: () => '',
}));
jest.mock('./endpoint/TraceViews', () => ({ TraceScatter: () => null }));

jest.mock('@grafana/runtime', () => ({
  PluginPage: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}));

jest.mock('../utils/datasources', () => ({
  usePluginDatasources: () => ({ metricsUid: 'mimir', tracesUid: 'tempo', logsUid: 'loki' }),
  usePluginLabelOverrides: () => ({}),
}));

jest.mock('../utils/capabilities', () => ({
  useCapabilities: () => ({ caps: null, loading: false }),
  datasourceStatus: () => undefined,
}));

const mockUpstream = (name: string) => ({
  name,
  type: 'service',
  rate: 1,
  errorRate: 0,
  p95Duration: 12,
  durationUnit: 'ms',
  impact: 0.5,
});

jest.mock('../api/client', () => ({
  getDependencyDetail: jest.fn(() =>
    Promise.resolve({
      dependency: { ...mockUpstream('redis:6379'), type: 'redis' },
      upstreams: [mockUpstream('checkout'), mockUpstream('legacy-job'), mockUpstream('unknown-caller')],
      operations: [],
    })
  ),
  getServices: jest.fn(() =>
    Promise.resolve([
      { name: 'checkout', namespace: 'shop', rate: 1, errorRate: 0, p95Duration: 1, durationUnit: 'ms' },
      { name: 'legacy-job', namespace: '', rate: 1, errorRate: 0, p95Duration: 1, durationUnit: 'ms' },
    ])
  ),
  getDependencyAnalysis: jest.fn(() => new Promise(() => {})),
  getDependencyTraces: jest.fn(() => new Promise(() => {})),
}));

jest.mock('../api/databases', () => ({ getDatabaseTies: jest.fn(() => new Promise(() => {})) }));

function Location() {
  const { pathname } = useLocation();
  return <div data-testid="location">{pathname}</div>;
}

function renderPage() {
  return render(
    <MemoryRouter
      initialEntries={['/a/nais-apm-app/dependencies/redis%3A6379?from=now-1h&to=now']}
      future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
    >
      <Routes>
        <Route path="/a/nais-apm-app/dependencies/:name" element={<DependencyDetail />} />
        <Route path="*" element={null} />
      </Routes>
      <Location />
    </MemoryRouter>
  );
}

describe('DependencyDetail', () => {
  it('re-queries every chart when a relative range is refreshed', async () => {
    renderPage();
    expect(await screen.findByText('checkout')).toBeInTheDocument();
    expect(Object.keys(mockRefreshes).sort()).toEqual(['operations', 'red', 'summary']);
    // Mounting is not a refresh: the scenes already read the window when they were built.
    for (const fn of Object.values(mockRefreshes)) {
      expect(fn).not.toHaveBeenCalled();
    }

    await new Promise((r) => setTimeout(r, 5));
    act(() => refreshTimeRange());
    await waitFor(() => {
      for (const fn of Object.values(mockRefreshes)) {
        expect(fn).toHaveBeenCalledTimes(1);
      }
    });
  });

  it('opens an upstream service, and leaves one the service list does not know unlinked', async () => {
    renderPage();
    const unknown = (await screen.findByText('unknown-caller')).closest('tr')!;
    const known = screen.getByText('checkout').closest('tr')!;
    await waitFor(() => expect(known.className).not.toBe(unknown.className));

    fireEvent.click(unknown);
    expect(screen.getByTestId('location')).toHaveTextContent(/^\/a\/nais-apm-app\/dependencies\/redis/);

    // A service without a namespace opens under the '_' placeholder.
    fireEvent.click(screen.getByText('legacy-job'));
    expect(screen.getByTestId('location')).toHaveTextContent('/a/nais-apm-app/services/_/legacy-job');
  });
});
