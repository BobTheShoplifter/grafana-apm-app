import { DBServerRow } from '../../api/databases';

/** A server row for tests, MySQL by default. */
export function dbRow(over: Partial<DBServerRow>): DBServerRow {
  return {
    id: 'mysql~east~monitoring~orders-db',
    kind: 'mysql',
    name: 'orders-db',
    namespace: 'monitoring',
    scope: 'east',
    environment: 'prod',
    members: [{ name: 'orders-db', instances: ['10.0.0.1:9104'], up: true, reporting: true }],
    up: true,
    states: [],
    throughput: 120,
    throughputUnit: 'queries/s',
    throughputSeries: [100, 140],
    latencyMs: 0.8,
    latencyLabel: 'Avg statement',
    connections: 40,
    maxConnections: 100,
    connectionsLabel: 'Connections',
    stats: [],
    ...over,
  };
}
