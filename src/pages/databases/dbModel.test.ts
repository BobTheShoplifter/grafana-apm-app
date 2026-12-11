import { DBTiesResponse } from '../../api/databases';
import { dbRow } from './dbFixtures';
import {
  attentionRank,
  connectionRatio,
  databaseServerHref,
  formatBytes,
  formatConnections,
  formatShare,
  formatUs,
  kindIcon,
  kindLabel,
  matchesDbSearch,
  needsAttention,
  parseStatementParam,
  serverOfHost,
  serverTitleOfId,
  sortRow,
  stateLabel,
  statementParam,
  usersOf,
  whereText,
} from './dbModel';

const ties: DBTiesResponse = {
  source: 'spanmetrics',
  hosts: [
    {
      address: 'orders-db.example.net',
      system: 'mysql',
      scope: 'east',
      serverId: 'mysql~east~monitoring~orders-db',
      matchedBy: 'The server ran 12 of its callers’ statements.',
      services: [
        { service: 'checkout', namespace: 'shop', calls: 600, errors: 6, rate: 1, p95Ms: 4 },
        { service: 'billing', namespace: 'shop', calls: 60, errors: 0, rate: 0.1 },
      ],
    },
    {
      address: 'orders-db-ro.example.net',
      system: 'mysql',
      serverId: 'mysql~east~monitoring~orders-db',
      services: [{ service: 'checkout', namespace: 'shop', calls: 300, errors: 0, rate: 0.5, p95Ms: 9 }],
    },
    // A short name resolving to different servers in two namespaces.
    {
      address: 'cache',
      system: 'redis',
      scope: 'east, namespace shop',
      serverId: 'redis~east~shop~cache',
      services: [{ service: 'checkout', calls: 10, errors: 0, rate: 1 }],
    },
    {
      address: 'cache',
      system: 'redis',
      scope: 'east, namespace auth',
      serverId: 'redis~east~auth~cache',
      services: [{ service: 'login', calls: 10, errors: 0, rate: 1 }],
    },
    { address: 'managed.example.net', system: 'redis', reason: 'No exporter carries its address.', services: [] },
  ],
};

describe('dbModel', () => {
  it('names kinds and states', () => {
    expect(kindLabel('postgres')).toBe('PostgreSQL');
    expect(kindIcon('postgres')).toBe('postgresql');
    expect(stateLabel({ kind: 'near-max-connections', severity: 'warning', detail: '' })).toBe('Near max connections');
    expect(stateLabel({ kind: 'something-new', severity: 'info', detail: '' })).toBe('something-new');
    expect(stateLabel({ kind: 'down', severity: 'critical', detail: '' })).toBe('Down');
    expect(stateLabel({ kind: 'down', severity: 'info', detail: '' })).toBe('Was down');
  });

  it('ranks attention: critical, then warning, info does not count', () => {
    const crit = dbRow({ states: [{ kind: 'down', severity: 'critical', detail: '' }] });
    const warn = dbRow({ states: [{ kind: 'busy', severity: 'warning', detail: '' }] });
    const info = dbRow({ states: [{ kind: 'ambiguous', severity: 'info', detail: '' }] });
    expect([attentionRank(crit), attentionRank(warn), attentionRank(info)]).toEqual([0, 1, 2]);
    expect(needsAttention(info)).toBe(false);
    expect(sortRow(crit, []).attention).toBeGreaterThan(sortRow(warn, []).attention as number);
  });

  it('joins a server’s users over its hosts', () => {
    const users = usersOf(ties, 'mysql~east~monitoring~orders-db');
    expect(users.map((u) => [u.service, u.calls, u.p95Ms])).toEqual([
      ['checkout', 900, 9],
      ['billing', 60, undefined],
    ]);
    expect(usersOf(null, 'x')).toEqual([]);
  });

  it('links a host to its server only when every tie agrees', () => {
    expect(serverOfHost(ties, 'Orders-DB.example.net.')?.serverId).toBe('mysql~east~monitoring~orders-db');
    expect(serverOfHost(ties, 'cache')).toBeUndefined();
    expect(serverOfHost(ties, 'managed.example.net')).toBeUndefined();
    expect(serverOfHost(ties, 'unknown')).toBeUndefined();
  });

  it('searches names, hosts and users', () => {
    const row = dbRow({});
    const users = usersOf(ties, row.id);
    const hosts = ties.hosts.slice(0, 2);
    expect(matchesDbSearch(row, users, hosts, 'billing')).toBe(true);
    expect(matchesDbSearch(row, users, hosts, 'ro.example')).toBe(true);
    expect(matchesDbSearch(row, users, hosts, 'mysql')).toBe(true);
    expect(matchesDbSearch(row, users, hosts, 'payments')).toBe(false);
    // A server named after its database is still found by its exporter's job (in its id).
    const titled = dbRow({ id: 'redis~eu-1~demo~redis-exporter-redis-exporter:9121', name: 'valkey-cart:6379' });
    expect(matchesDbSearch(titled, [], [], 'redis-exporter')).toBe(true);
    expect(matchesDbSearch(titled, [], [], 'valkey-cart')).toBe(true);
  });

  it('formats numbers and places', () => {
    expect(formatConnections(dbRow({}))).toBe('40 of 100');
    expect(formatConnections(dbRow({ maxConnections: undefined }))).toBe('40');
    expect(formatConnections(dbRow({ connections: undefined }))).toBe('–');
    expect(connectionRatio(dbRow({}))).toBe(0.4);
    expect(formatBytes(1536 * 1024 * 1024)).toBe('1.5 GiB');
    expect(formatUs(35)).toBe('35µs');
    expect(formatUs(1500)).toBe('1.5ms');
    expect(formatShare(0.125)).toBe('13%');
    expect(formatShare(0.042)).toBe('4.2%');
    expect(whereText(dbRow({}))).toBe('east · prod · ns monitoring');
  });

  it('builds server links and statement params', () => {
    expect(databaseServerHref('redis~east~shop~cache', { from: 'now-6h', to: 'now', environment: '' })).toBe(
      '/a/nais-apm-app/databases/redis~east~shop~cache?from=now-6h&to=now'
    );
    expect(serverTitleOfId('mysql~east~monitoring~orders-db')).toBe('MySQL orders-db (east)');
    expect(serverTitleOfId('postgres~_~shop~orders-pg')).toBe('PostgreSQL orders-pg');
    // The id's name part is the exporter's job and address; the server's title names the database.
    expect(serverTitleOfId('postgres~eu-1~demo~postgres-exporter-postgres-exporter:9187', 'orders-db:5432')).toBe(
      'PostgreSQL orders-db:5432 (eu-1)'
    );
    expect(parseStatementParam(statementParam('shop', 'abcdef0123'))).toEqual({ schema: 'shop', digest: 'abcdef0123' });
    expect(parseStatementParam('shop:not-a-digest')).toBeNull();
    // A Postgres queryid is a signed integer.
    expect(parseStatementParam(statementParam('orders', '-1852780054188001108'))).toEqual({
      schema: 'orders',
      digest: '-1852780054188001108',
    });
    expect(parseStatementParam(null)).toBeNull();
  });
});
