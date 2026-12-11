import React from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import Databases from './Databases';
import { DatabasesResponse, DBTiesResponse } from '../api/databases';
import { dbRow } from './databases/dbFixtures';

const mockList: DatabasesResponse = {
  times: [0, 60_000],
  seconds: [60, 60],
  stepMs: 60_000,
  servers: [
    dbRow({}),
    dbRow({
      id: 'redis~east~shop~cache',
      kind: 'redis',
      name: 'cache',
      namespace: 'shop',
      throughputUnit: 'commands/s',
      latencyLabel: 'Avg command',
      connectionsLabel: 'Clients',
      connections: 95,
      maxConnections: 100,
      states: [
        { kind: 'evicting', severity: 'warning', detail: '5 keys evicted to stay under maxmemory.' },
        { kind: 'near-max-connections', severity: 'critical', detail: 'Peak at 95% of the limit.' },
      ],
    }),
    dbRow({
      id: 'postgres~east~auth~users-pg',
      kind: 'postgres',
      name: 'users-pg',
      throughput: undefined,
      latencyMs: undefined,
      connections: undefined,
      states: [{ kind: 'ambiguous', severity: 'info', detail: 'Cannot tell them apart.' }],
      ambiguous: true,
      up: false,
    }),
  ],
};

const mockTies: DBTiesResponse = {
  source: 'spanmetrics',
  hosts: [
    {
      address: 'orders-db.example.net',
      system: 'mysql',
      serverId: 'mysql~east~monitoring~orders-db',
      matchedBy: 'statements',
      services: [{ service: 'checkout', namespace: 'shop', calls: 60, errors: 0, rate: 1 }],
    },
    {
      address: 'managed-cache.example.net',
      system: 'redis',
      reason: 'No exporter carries its address.',
      services: [{ service: 'billing', namespace: 'shop', calls: 6, errors: 0, rate: 0.1 }],
    },
  ],
};

const mockGetDatabases = jest.fn(() => Promise.resolve(mockList));
const mockGetTies = jest.fn(() => Promise.resolve(mockTies));
const mockNavigate = jest.fn();

jest.mock('../api/databases', () => ({
  getDatabases: (...a: unknown[]) => (mockGetDatabases as (...x: unknown[]) => Promise<unknown>)(...a),
  getDatabaseTies: (...a: unknown[]) => (mockGetTies as (...x: unknown[]) => Promise<unknown>)(...a),
}));

jest.mock('../utils/datasources', () => ({
  usePluginDatasources: () => ({ logsUid: 'loki', metricsUid: 'mimir', tracesUid: 'tempo' }),
  useConfiguredEnvironments: () => ['prod', 'dev'],
}));

jest.mock('../components/HeaderTimeControls', () => ({ HeaderTimeControls: () => null }));

jest.mock('react-router-dom', () => ({
  ...jest.requireActual('react-router-dom'),
  useNavigate: () => mockNavigate,
}));

function renderPage(route = '/databases') {
  return render(
    <MemoryRouter initialEntries={[route]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
      <Databases />
    </MemoryRouter>
  );
}

describe('Databases', () => {
  beforeEach(() => {
    mockGetDatabases.mockClear();
    mockGetTies.mockClear();
    mockNavigate.mockClear();
  });

  it('lists the servers, attention first, with their states in words', async () => {
    renderPage();
    const table = await screen.findByTestId('databases-table');
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByText('cache')).toBeInTheDocument();
    expect(within(rows[0]).getByText('Evicting')).toBeInTheDocument();
    expect(within(rows[0]).getByText('Near max connections')).toBeInTheDocument();
    expect(within(rows[0]).getByText('95 of 100')).toBeInTheDocument();
    expect(within(table).getByText('OK')).toBeInTheDocument();
    expect(within(table).getByText('Ambiguous')).toBeInTheDocument();
  });

  it('names a server by its title, cut with an ellipsis and whole on hover with its id', async () => {
    const long = 'orders-primary.cluster-abcdefghijkl.eu-north-1.rds.example.net:5432';
    mockGetDatabases.mockImplementationOnce(() =>
      Promise.resolve({
        ...mockList,
        servers: [dbRow({ id: 'postgres~east~shop~pg-exporter', kind: 'postgres', name: long })],
      })
    );
    renderPage();
    const table = await screen.findByTestId('databases-table');
    const name = within(table).getByText(long);
    expect(name).toHaveAttribute('title', `${long}\npostgres~east~shop~pg-exporter`);
    // The name itself is the element that shrinks: its flex parent cannot put an ellipsis on it.
    expect(getComputedStyle(name).textOverflow).toBe('ellipsis');
    expect(getComputedStyle(name).minWidth).toBe('0');
  });

  it('adds the services that use each server once the ties come', async () => {
    renderPage();
    await screen.findByTestId('databases-table');
    await waitFor(() => expect(mockGetTies).toHaveBeenCalled());
    expect(await screen.findByText('checkout')).toBeInTheDocument();
    expect(screen.getByText('orders-db.example.net')).toBeInTheDocument();
    // An untied host says why.
    expect(screen.getByText('Hosts not tied to a server (1)')).toBeInTheDocument();
  });

  it('filters by kind and attention, and opens a server', async () => {
    renderPage('/databases?dbView=attention');
    const table = await screen.findByTestId('databases-table');
    expect(within(table).queryByText('orders-db')).not.toBeInTheDocument();
    fireEvent.click(within(table).getByText('cache'));
    expect(mockNavigate).toHaveBeenCalledWith('/a/nais-apm-app/databases/redis~east~shop~cache');
  });

  it('says so when no exporter reports a server', async () => {
    mockGetDatabases.mockImplementationOnce(() => Promise.resolve({ ...mockList, servers: [] }));
    renderPage();
    expect(await screen.findByText('No database servers in this window')).toBeInTheDocument();
  });
});
