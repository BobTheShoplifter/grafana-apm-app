import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import DatabaseServer from './DatabaseServer';
import {
  DBServerDetailResponse,
  DBStatementDetailResponse,
  DBStatementServicesResponse,
  DBStatementsResponse,
  DBTablesResponse,
  DBTiesResponse,
} from '../api/databases';
import { dbRow } from './databases/dbFixtures';

const timeline = { times: [0, 60_000], seconds: [60, 60], stepMs: 60_000, panels: [] };

const mysql: DBServerDetailResponse = {
  found: true,
  server: dbRow({
    version: '8.4.0',
    stats: [
      { key: 'slow_queries', label: 'Slow queries', value: 4, unit: 'count', status: 'warn' },
      { key: 'qps', label: 'Queries', value: 120, unit: 'ops' },
    ],
  }),
  timeline,
};

const redis: DBServerDetailResponse = {
  found: true,
  server: dbRow({ id: 'redis~east~shop~cache', kind: 'redis', name: 'cache', connectionsLabel: 'Clients' }),
  timeline,
  commands: [{ command: 'GET', calls: 6000, rate: 10, avgUs: 12, p50Us: 8, p99Us: 40, share: 0.6 }],
  keyspaces: [{ db: 'db0', keys: 1200, expiring: 300 }],
};

const statements: DBStatementsResponse = {
  digests: 2,
  totalTimeMs: 4000,
  windowSeconds: 3600,
  digestTextLimit: 120,
  statements: [
    {
      statement: 'SELECT * FROM `orders` WHERE `status` = ?',
      dbSystem: 'mysql',
      schema: 'shop',
      digest: 'aaaa1111',
      calls: 100,
      avgLatencyMs: 30,
      totalTimeMs: 3000,
      timeShare: 0.75,
      rowsExaminedPerCall: 5000,
      rowsSentPerCall: 1,
      rowsAffectedPerCall: 0,
      rowsExaminedPerReturned: 5000,
      noIndexShare: 1,
      tmpDiskTables: 10,
      tmpTables: 10,
      sortMergePasses: 0,
      lockTimeMsPerCall: 0.1,
      cpuTimeMsPerCall: 20,
      errors: 0,
      flags: [{ kind: 'full_scan', text: 'Full scan / no index' }],
    },
    {
      statement: 'SELECT `id` FROM `items` WHERE `id` = ?',
      dbSystem: 'mysql',
      schema: 'shop',
      digest: 'bbbb2222',
      calls: 1000,
      avgLatencyMs: 1,
      totalTimeMs: 1000,
      timeShare: 0.25,
      rowsExaminedPerCall: 1,
      rowsSentPerCall: 1,
      rowsAffectedPerCall: 0,
      rowsExaminedPerReturned: 1,
      noIndexShare: 0,
      tmpDiskTables: 0,
      tmpTables: 0,
      sortMergePasses: 0,
      lockTimeMsPerCall: 0,
      cpuTimeMsPerCall: 1,
      errors: 0,
    },
  ],
};

const services: DBStatementServicesResponse = {
  statements: [
    {
      schema: 'shop',
      digest: 'aaaa1111',
      services: [
        { service: 'checkout', namespace: 'shop', calls: 90, traceQL: '{ resource.service.name="checkout" }' },
      ],
    },
  ],
  matched: 1,
  ambiguous: 1,
  unmatched: 0,
  hosts: ['orders-db.example.net'],
  tieFrom: 1,
  tieTo: 2,
};

const ties: DBTiesResponse = {
  source: 'spanmetrics',
  hosts: [
    {
      address: 'orders-db.example.net',
      system: 'mysql',
      serverId: 'mysql~east~monitoring~orders-db',
      matchedBy: 'statements',
      services: [
        { service: 'checkout', namespace: 'shop', environment: 'prod', calls: 600, errors: 6, rate: 1, p95Ms: 4 },
      ],
    },
  ],
};

const tables: DBTablesResponse = {
  tables: [{ schema: 'shop', table: 'orders', waitSeconds: 3, share: 1, fetch: 5000, insert: 5, update: 0, delete: 0 }],
  unusedIndexes: [{ schema: 'shop', table: 'orders', index: 'idx_status', tableIdle: false }],
  unusedTotal: 1,
  windowSeconds: 7 * 86400,
};

const statementDetail: DBStatementDetailResponse = { found: true, statement: statements.statements[0], timeline };

const mockGetServer = jest.fn((id: string) => Promise.resolve(id.startsWith('redis') ? redis : mysql));
const mockGetStatements = jest.fn((..._args: unknown[]) => Promise.resolve(statements));
const mockGetTables = jest.fn((..._args: unknown[]) => Promise.resolve(tables));
const mockGetStatement = jest.fn((..._args: unknown[]) => Promise.resolve(statementDetail));
jest.mock('../api/databases', () => ({
  getDatabaseServer: (id: string) => mockGetServer(id),
  getDatabaseTies: () => Promise.resolve(ties),
  getDatabaseStatements: (...args: unknown[]) => mockGetStatements(...args),
  getDatabaseStatementServices: () => Promise.resolve(services),
  getDatabaseTables: (...args: unknown[]) => mockGetTables(...args),
  getDatabaseStatement: (...args: unknown[]) => mockGetStatement(...args),
}));

jest.mock('../utils/datasources', () => ({
  usePluginDatasources: () => ({ logsUid: 'loki', metricsUid: 'mimir', tracesUid: 'tempo' }),
  usePluginLabelOverrides: () => ({}),
}));
jest.mock('../utils/capabilities', () => ({
  useCapabilities: () => ({ caps: undefined }),
  datasourceStatus: () => undefined,
}));
const mockFetchRuns = jest.fn(() =>
  Promise.resolve([
    {
      traceId: '0123456789abcdef0123456789abcdef',
      spanId: '0123456789abcdef',
      startMs: 1700000000000,
      durationMs: 3.2,
      root: 'checkout · POST /orders',
      error: true,
    },
  ])
);
jest.mock('./databases/statementTraces', () => ({
  fetchStatementTraces: (...args: unknown[]) => mockFetchRuns(...(args as [])),
}));
jest.mock('../components/TraceDrawer/TraceDrawer', () => ({ TraceDrawer: () => null }));
let mockInView = true;
jest.mock('../utils/useInView', () => ({ useInView: () => [() => undefined, mockInView] }));
jest.mock('./endpoint/useStableScene', () => ({ useStableScene: () => null }));
jest.mock('../components/HeaderTimeControls', () => ({ HeaderTimeControls: () => null }));

function renderServer(route: string) {
  return render(
    <MemoryRouter initialEntries={[route]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
      <Routes>
        <Route path="/databases/:id" element={<DatabaseServer />} />
      </Routes>
    </MemoryRouter>
  );
}

beforeEach(() => {
  mockInView = true;
});

describe('DatabaseServer', () => {
  it('shows a MySQL server: header numbers, users, statements with flags and services, tables', async () => {
    renderServer('/databases/mysql~east~monitoring~orders-db');
    expect(await screen.findByRole('heading', { name: 'orders-db' })).toBeInTheDocument();
    const stats = screen.getByTestId('db-stats');
    expect(within(stats).getByText('40 of 100')).toBeInTheDocument();
    expect(within(stats).getByText('Slow queries')).toBeInTheDocument();
    // The header's throughput is not repeated from the stats.
    expect(within(stats).queryByText('Queries')).not.toBeInTheDocument();
    const users = await screen.findByTestId('db-users');
    expect(within(users).getByText('checkout')).toBeInTheDocument();
    const stmts = await screen.findByTestId('db-statements');
    const rows = within(stmts).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByText('Full scan / no index')).toBeInTheDocument();
    expect(await within(rows[0]).findByText('checkout')).toBeInTheDocument();
    expect(screen.getByText(/cuts digest texts at 120 characters/)).toBeInTheDocument();
    expect(await screen.findByText('shop.orders.idx_status')).toBeInTheDocument();
  });

  it('opens a statement in the drawer with the services that run it', async () => {
    renderServer('/databases/mysql~east~monitoring~orders-db');
    const stmts = await screen.findByTestId('db-statements');
    await within(stmts).findByText('checkout');
    fireEvent.click(within(stmts).getAllByRole('row')[1]);
    expect(await screen.findByText('Services that run it')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'All in Explore' })).toBeInTheDocument();
    expect(screen.getByText('Scans without an index')).toBeInTheDocument();
    // The service's latest runs open the trace drawer on the statement's span.
    const run = await screen.findByRole('link', { name: /checkout · POST \/orders/ });
    expect(run.getAttribute('href')).toContain('traceId=0123456789abcdef0123456789abcdef');
    expect(run.getAttribute('href')).toContain('spanId=0123456789abcdef');
    expect(mockFetchRuns).toHaveBeenCalledWith(
      'tempo',
      '{ resource.service.name="checkout" }',
      expect.any(Number),
      expect.any(Number)
    );
  });

  it('matches the services of a deep-linked statement while the statements are below the fold', async () => {
    mockInView = false;
    renderServer('/databases/mysql~east~monitoring~orders-db?stmt=shop:aaaa1111');
    expect(await screen.findByText('Services that run it')).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: /checkout · POST \/orders/ })).toBeInTheDocument();
    expect(screen.queryByText(/Matching the services that run it/)).not.toBeInTheDocument();
  });

  it('says the services could not be matched when the statements fail, instead of matching forever', async () => {
    mockGetStatements.mockImplementationOnce(() => Promise.reject(new Error('timeout')));
    renderServer('/databases/mysql~east~monitoring~orders-db?stmt=shop:aaaa1111');
    expect(await screen.findByText(/Could not match the services that run it/)).toBeInTheDocument();
  });

  it('reads the statements, a statement and the tables from the environment asked for', async () => {
    const id = 'mysql~east~monitoring~orders-db';
    renderServer(`/databases/${id}?environment=prod`);
    const stmts = await screen.findByTestId('db-statements');
    await within(stmts).findByText('checkout');
    expect(await screen.findByText('shop.orders.idx_status')).toBeInTheDocument();
    fireEvent.click(within(stmts).getAllByRole('row')[1]);
    expect(await screen.findByText('Services that run it')).toBeInTheDocument();
    // The environment picks the metrics datasource the server's numbers are read from.
    expect(mockGetStatements).toHaveBeenLastCalledWith(id, expect.any(Number), expect.any(Number), 'prod');
    expect(mockGetTables).toHaveBeenLastCalledWith(id, expect.any(Number), expect.any(Number), 'prod');
    expect(mockGetStatement).toHaveBeenLastCalledWith(
      id,
      'shop',
      'aaaa1111',
      expect.any(Number),
      expect.any(Number),
      'prod'
    );
  });

  it('shows a Redis server’s commands and keyspaces', async () => {
    renderServer('/databases/redis~east~shop~cache');
    const cmds = await screen.findByTestId('db-commands');
    expect(within(cmds).getByText('GET')).toBeInTheDocument();
    expect(within(cmds).getByText('40µs')).toBeInTheDocument();
    expect(screen.queryByTestId('db-statements')).not.toBeInTheDocument();
  });

  it('says so for a server not in the window', async () => {
    mockGetServer.mockImplementationOnce(() =>
      Promise.resolve({ found: false, note: 'No database server with this id reported in the window.', timeline })
    );
    renderServer('/databases/mysql~east~monitoring~gone');
    expect(await screen.findByText('No such database server in this window')).toBeInTheDocument();
  });
});
