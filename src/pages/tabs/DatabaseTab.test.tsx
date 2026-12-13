import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { DatabaseTab } from './DatabaseTab';
import { getEndpoints, getRuntimeMetrics, EndpointGroups, RuntimeResponse } from '../../api/client';
import { getDatabaseServers, getNPlusOne, getTopQueries, NPlusOneResponse } from '../../api/analytics';

jest.mock('../../api/analytics', () => ({
  getNPlusOne: jest.fn(),
  getDatabaseServers: jest.fn(),
  getTopQueries: jest.fn(),
}));

jest.mock('../../utils/datasources', () => ({
  usePluginDatasources: () => ({ metricsUid: 'mimir', tracesUid: 'tempo', logsUid: 'loki' }),
  usePluginLabelOverrides: () => ({}),
}));

jest.mock('../../api/client', () => ({
  getEndpoints: jest.fn(),
  getRuntimeMetrics: jest.fn(),
  getCapabilities: jest.fn().mockResolvedValue({
    spanMetrics: {
      detected: true,
      namespace: 'traces_spanmetrics',
      callsMetric: 'traces_spanmetrics_calls_total',
      durationMetric: 'traces_spanmetrics_duration_milliseconds_bucket',
      durationUnit: 'ms',
    },
    serviceGraph: { detected: false },
    tempo: { available: true },
    loki: { available: true },
    services: [],
  }),
}));

// The Scenes RED panels (buildDatabaseScene) are exercised in isolation by
// database/scene.test.ts. No test in this codebase renders an EmbeddedScene's
// `.Component` in jsdom (panel visualizations rely on canvas/uPlot which jsdom
// doesn't implement), so this stubs the scene to null here and keeps this
// suite focused on data-fetch gating, table/section wiring, and navigation.
jest.mock('./database/scene', () => ({
  buildDatabaseScene: jest.fn().mockReturnValue(null),
  buildDbTracesExploreUrl: jest.fn().mockReturnValue('/explore?left=stub'),
}));

const emptyEndpoints: EndpointGroups = {
  http: [],
  grpc: [],
  database: [],
  messaging: [],
  internal: [],
  client: [],
  durationUnit: 'ms',
};

const emptyRuntime: RuntimeResponse = {};

const dbOperation = {
  spanName: 'SELECT users',
  dbSystem: 'postgresql',
  rate: 10,
  errorRate: 0,
  p50Duration: 2,
  p95Duration: 8,
  p99Duration: 15,
  durationUnit: 'ms',
};

const hikariRuntime: RuntimeResponse = {
  dbPool: {
    status: 'detected',
    pools: [
      {
        name: 'HikariPool-1',
        type: 'hikari',
        active: 2,
        idle: 8,
        max: 10,
        pending: 0,
        timeoutRate: 0,
        utilization: 20,
      },
    ],
  },
};

const renderTab = (props: Partial<React.ComponentProps<typeof DatabaseTab>> = {}) =>
  render(
    <MemoryRouter>
      <DatabaseTab
        service="checkout"
        namespace="team-a"
        environment="prod"
        fromMs={1000}
        toMs={2000}
        from="now-1h"
        to="now"
        {...props}
      />
    </MemoryRouter>
  );

const nplusone: NPlusOneResponse = {
  mode: 'traceql',
  requests: 300,
  affectedRequests: 12,
  unattributed: 0,
  truncated: false,
  from: 0,
  to: 3_600_000,
  windowSeconds: 3600,
  threshold: 10,
  patterns: [
    {
      endpoint: 'GET /v1/items',
      endpointKind: 'server',
      dbSystem: 'postgresql',
      statement: 'SELECT * FROM items WHERE id = ?',
      requests: 12,
      endpointRequests: 100,
      medianRepeats: 20,
      maxRepeats: 25,
      medianTimeMs: 40,
      medianShare: 0.4,
      totalTimeMs: 480,
      examples: [],
      remediation: 'Use a JOIN.',
    },
  ],
};

let afterTestRestore: (() => void) | null = null;

describe('DatabaseTab', () => {
  afterEach(() => {
    afterTestRestore?.();
    afterTestRestore = null;
  });

  beforeEach(() => {
    jest.clearAllMocks();
    (getNPlusOne as jest.Mock).mockResolvedValue(nplusone);
    (getTopQueries as jest.Mock).mockResolvedValue({
      mode: 'traceql',
      queries: [],
      spans: 0,
      totalTimeMs: 0,
      statements: 0,
      windowSeconds: 3600,
    });
    (getDatabaseServers as jest.Mock).mockResolvedValue({
      mode: 'ok',
      servers: [],
      unmatched: [
        { system: 'postgresql', address: 'db.example.net', calls: 10, errors: 0, p95Ms: 2, reason: 'No exporter.' },
      ],
      statements: [],
      ambiguousStatements: 0,
      unmatchedStatements: 0,
      windowSeconds: 3600,
    });
  });

  it('shows a loading state while fetching', () => {
    (getEndpoints as jest.Mock).mockReturnValue(new Promise(() => {}));
    (getRuntimeMetrics as jest.Mock).mockReturnValue(new Promise(() => {}));

    renderTab();
    expect(screen.getByText(/Checking for database instrumentation/)).toBeInTheDocument();
  });

  it('shows the full requirements checklist when no database activity is detected', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue(emptyEndpoints);
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);

    renderTab();
    expect(await screen.findByText('No database activity detected')).toBeInTheDocument();
    // Checklist item 1: client spans with db.system
    expect(screen.getByText('Database client spans.')).toBeInTheDocument();
    expect(screen.getAllByText('db.system').length).toBeGreaterThanOrEqual(1);
    // Checklist item 2: span-metrics pipeline (platform-side, usually in place)
    expect(screen.getByText('Span-metrics aggregation.')).toBeInTheDocument();
    expect(screen.getByText(/usually already in place on nais/)).toBeInTheDocument();
    // Checklist item 3: pool metrics
    expect(screen.getByText('Connection-pool metrics (only for the pool panels).')).toBeInTheDocument();
    expect(screen.getAllByText('db_client_connections_*').length).toBeGreaterThanOrEqual(1);
    // Docs link at the end of the checklist → database-queries how-to
    const docsLink = screen.getByRole('link', { name: /Instrument database queries with Nais APM/ });
    expect(docsLink).toHaveAttribute('href', 'https://doc.nais.io/observability/apm/how-to/database-queries/');
  });

  it('shows an error state when the endpoints fetch fails', async () => {
    (getEndpoints as jest.Mock).mockRejectedValue(new Error('boom'));
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);

    renderTab();
    expect(await screen.findByText('boom')).toBeInTheDocument();
  });

  it('renders db system badges, the query operations table, and the connection pool section', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, database: [dbOperation] });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(hikariRuntime);

    renderTab();

    expect(await screen.findByText('SELECT users')).toBeInTheDocument();
    expect(screen.getAllByText('PostgreSQL').length).toBeGreaterThan(0);
    expect(screen.getByText('Query operations')).toBeInTheDocument();
    expect(screen.getByText('Connection Pool Health')).toBeInTheDocument();
    expect(screen.getByText('HikariPool-1')).toBeInTheDocument();
    // When both spans and pool metrics exist, no requirement notes appear
    expect(screen.queryByText('Connection-pool metrics not detected')).not.toBeInTheDocument();
    expect(screen.queryByText('No database spans detected')).not.toBeInTheDocument();
  });

  it('shows the pool-specific requirements note when spans exist but pool metrics are absent', async () => {
    // Matches production pdl/pdl-api (mongodb: driver pools not instrumented)
    // and pensjon-person/pensjon-representasjon (oracle UCP: not surfaced).
    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, database: [dbOperation] });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);

    renderTab();

    expect(await screen.findByText('SELECT users')).toBeInTheDocument();
    expect(screen.queryByText('Connection Pool Health')).not.toBeInTheDocument();
    // Pool-specific note, not the full checklist
    expect(screen.getByText('Connection-pool metrics not detected')).toBeInTheDocument();
    expect(screen.getAllByText('db_client_connections_*').length).toBeGreaterThanOrEqual(1);
    expect(screen.queryByText('No database activity detected')).not.toBeInTheDocument();
    expect(screen.queryByText('Span-metrics aggregation.')).not.toBeInTheDocument();
  });

  it('shows the spans-specific requirements note when pool metrics exist but spans are absent', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue(emptyEndpoints);
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(hikariRuntime);

    renderTab();

    expect(await screen.findByText('Connection Pool Health')).toBeInTheDocument();
    expect(screen.getByText('No database spans detected')).toBeInTheDocument();
    expect(screen.getByText(/traces_spanmetrics_\*/)).toBeInTheDocument();
    // Spans-only sections are hidden
    expect(screen.queryByText('Query operations')).not.toBeInTheDocument();
    expect(screen.queryByText('No database activity detected')).not.toBeInTheDocument();
  });

  it("says when the database operations' queries got no answer, inside Query operations", async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({
      ...emptyEndpoints,
      database: [dbOperation],
      incomplete: ['database'],
    });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);

    renderTab();

    expect(await screen.findByText('SELECT users')).toBeInTheDocument();
    expect(
      screen.getByText(/Some of the database operations' queries got no answer: a 0 here may be unknown/)
    ).toBeInTheDocument();
  });

  it('does not call a service without database answers "no database activity"', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, incomplete: ['database'] });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(hikariRuntime);

    renderTab();

    expect(
      await screen.findByText(/The database operations' queries got no answer, so they are unknown here, not absent/)
    ).toBeInTheDocument();
    expect(screen.getByText('Query operations')).toBeInTheDocument();
    expect(screen.queryByText('No database activity detected')).not.toBeInTheDocument();
    expect(screen.queryByText('No database spans detected')).not.toBeInTheDocument();
  });

  // The backend names an empty group only when the query that defines its rows failed: a failed
  // latency query on no database operations leaves the normal empty state.
  it('says "no database activity" when the empty database group is not named', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, incomplete: ['http'] });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);

    renderTab();

    expect(await screen.findByText('No database activity detected')).toBeInTheDocument();
    expect(screen.queryByText(/got no answer/)).not.toBeInTheDocument();
  });

  it('says nothing about the database operations when another group got no answer', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({
      ...emptyEndpoints,
      database: [dbOperation],
      incomplete: ['http', 'client'],
    });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);

    renderTab();

    expect(await screen.findByText('SELECT users')).toBeInTheDocument();
    expect(screen.queryByText(/got no answer/)).not.toBeInTheDocument();
  });

  it('forwards onViewTraces with CLIENT span kind when a query operation row is clicked', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({
      ...emptyEndpoints,
      database: [{ ...dbOperation, errorRate: 2 }],
    });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);
    const onViewTraces = jest.fn();

    renderTab({ onViewTraces });
    await screen.findByText('SELECT users');
    fireEvent.click(screen.getByText('SELECT users'));

    expect(onViewTraces).toHaveBeenCalledWith('SELECT users', 'error', 'SPAN_KIND_CLIENT');
  });

  it('renders a "View DB traces" explore link', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, database: [dbOperation] });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);

    renderTab();
    expect(await screen.findByText('View DB traces')).toBeInTheDocument();
  });

  it('runs the N+1 scan by itself and shows its count in the header, summary before detail', async () => {
    // Everything is in view: the servers' numbers load with Top queries.
    const original = global.IntersectionObserver;
    global.IntersectionObserver = class {
      constructor(private cb: IntersectionObserverCallback) {}
      observe() {
        this.cb([{ isIntersecting: true } as IntersectionObserverEntry], this as unknown as IntersectionObserver);
      }
      unobserve() {}
      disconnect() {}
    } as unknown as typeof IntersectionObserver;
    afterTestRestore = () => (global.IntersectionObserver = original);

    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, database: [dbOperation] });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);

    renderTab();
    expect(await screen.findByText('1 N+1 pattern')).toBeInTheDocument();
    expect(getNPlusOne).toHaveBeenCalledWith('team-a', 'checkout', 1000, 2000, 'tempo');
    expect(screen.getByText('GET /v1/items')).toBeInTheDocument();
    // Sections read top-down: N+1, Top queries, operations, servers.
    const order = ['N+1 queries', 'Top queries', 'Query operations', 'Database servers'].map((t) =>
      screen.getByText(t)
    );
    for (let i = 1; i < order.length; i++) {
      expect(order[i - 1].compareDocumentPosition(order[i]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
    expect(await screen.findByText(/No server numbers: No exporter/)).toBeInTheDocument();
    expect(getDatabaseServers).toHaveBeenCalledWith('team-a', 'checkout', 1000, 2000, 'tempo', 'prod');
  });

  it('does not scan for N+1 when the service makes no database calls', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue(emptyEndpoints);
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(hikariRuntime);

    renderTab();
    await screen.findByText('Connection Pool Health');
    expect(getNPlusOne).not.toHaveBeenCalled();
    expect(getDatabaseServers).not.toHaveBeenCalled();
  });
});
