import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';
import { MySQLStatementStats, ServerStat } from './analytics';

// The Databases page and a database server's page (pkg/plugin/dbfleet*.go). The fetch/param
// helpers mirror client.ts (module-private there), as queues.ts does.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

async function fetchResource<T>(path: string, params?: Record<string, string>): Promise<T> {
  const url = params ? `${BASE_URL}${path}?${new URLSearchParams(params).toString()}` : `${BASE_URL}${path}`;
  const response = await lastValueFrom(getBackendSrv().fetch<T>({ url, method: 'GET' }));
  return response.data;
}

function timeParams(from: number, to: number): Record<string, string> {
  return { from: String(Math.floor(from / 1000)), to: String(Math.floor(to / 1000)) };
}

function withEnv(params: Record<string, string>, environment?: string): Record<string, string> {
  return environment ? { ...params, environment } : params;
}

export type DBKind = 'mysql' | 'redis' | 'postgres';
export type DBSeverity = 'critical' | 'warning' | 'info';
export type DBStateKind =
  | 'down'
  | 'not-reporting'
  | 'busy'
  | 'locks'
  | 'replica-lagging'
  | 'replication-stopped'
  | 'near-max-connections'
  | 'evicting'
  | 'near-max-memory'
  | 'ambiguous';

/** One instance of a database server (an exporter target). */
export interface DBMember {
  /** The pod (the workload's name for a Deployment's pods), else the target's address. */
  name: string;
  instances: string[];
  /** primary or replica, when the exporter says. */
  role?: string;
  /** The exporter reached the database at the window's end; reporting: it reported then. */
  up: boolean;
  reporting: boolean;
  lastSeenMs?: number;
}

export interface DBState {
  kind: DBStateKind | string;
  severity: DBSeverity;
  detail: string;
}

/** One database server on the Databases page. */
export interface DBServerRow {
  /** kind~scope~namespace~name: the server's id in URLs. */
  id: string;
  kind: DBKind | string;
  /** The exporter it is read from: mysqld_exporter, redis_exporter, CloudNativePG, postgres_exporter. */
  source?: string;
  name: string;
  namespace?: string;
  /** The Kubernetes cluster (or other topology label) its series carry. */
  scope?: string;
  /** The one environment the services where it runs report; absent when unknown. */
  environment?: string;
  version?: string;
  members: DBMember[];
  up: boolean;
  states: DBState[];
  /** Per second over the window: queries, commands or transactions (throughputUnit). */
  throughput?: number;
  throughputUnit: string;
  /** Per step of the response's times. */
  throughputSeries: Array<number | null>;
  /** The main latency figure (latencyLabel). */
  latencyMs?: number;
  latencyLabel: string;
  /** Peak connections (clients, backends) in the window against the limit. */
  connections?: number;
  maxConnections?: number;
  connectionsLabel: string;
  stats: ServerStat[];
  /** The metrics cannot tell this server from another of the same name: no numbers. */
  ambiguous?: boolean;
  note?: string;
}

export interface DatabasesResponse {
  servers: DBServerRow[];
  times: number[];
  seconds: number[];
  stepMs: number;
  unknownEnvironment?: number;
  note?: string;
  incomplete?: string[];
}

/** A service's calls to a database host over the window (span metrics). */
export interface DBServiceCall {
  service: string;
  namespace?: string;
  environment?: string;
  calls: number;
  errors: number;
  rate: number;
  p95Ms?: number;
}

/** A database host the services call and the server it is tied to. */
export interface DBHostTie {
  address: string;
  system: string;
  /** Where the callers run (Kubernetes cluster, and the namespace a short name resolves in). */
  scope?: string;
  serverId?: string;
  /** The tied server's title, as the Databases page names it. */
  serverName?: string;
  matchedBy?: string;
  reason?: string;
  services: DBServiceCall[];
}

export interface DBTiesResponse {
  hosts: DBHostTie[];
  /** The hour (unix ms) MySQL statement evidence was read over. */
  tieFrom?: number;
  tieTo?: number;
  source: 'spanmetrics' | 'traces';
  note?: string;
  incomplete?: string[];
}

export interface DBSeries {
  name: string;
  values: Array<number | null>;
}

/** One chart of a server's page. */
export interface DBPanel {
  key: string;
  title: string;
  unit: string;
  description: string;
  noValue?: string;
  series: DBSeries[];
}

export interface DBTimeline {
  times: number[];
  seconds: number[];
  stepMs: number;
  panels: DBPanel[];
}

export interface DBRedisCommand {
  command: string;
  calls: number;
  rate: number;
  avgUs: number;
  p50Us?: number;
  p99Us?: number;
  failed?: number;
  /** Part (0..1) of the server's command time. */
  share: number;
}

export interface DBRedisKeyspace {
  db: string;
  keys: number;
  expiring: number;
  avgTtlSec?: number;
}

export interface DBPostgresDatabase {
  name: string;
  sizeBytes: number;
  commits: number;
  rollbacks: number;
  deadlocks: number;
  cacheHitPct?: number;
  tempBytes?: number;
  transactionsPerSec: number;
}

export interface DBServerDetailResponse {
  found: boolean;
  server?: DBServerRow;
  timeline: DBTimeline;
  commands?: DBRedisCommand[];
  keyspaces?: DBRedisKeyspace[];
  databases?: DBPostgresDatabase[];
  note?: string;
  incomplete?: string[];
}

/**
 * One statement a server ran in the window, from every client: a MySQL digest, or a Postgres
 * queryid (schema is then the database, digest the queryid).
 */
export interface DBStatementRow extends MySQLStatementStats {
  totalTimeMs: number;
  /** Part (0..1) of the time of every digest the exporter reports. */
  timeShare: number;
  rowsExaminedPerReturned: number;
  /** The exporter cut the digest text. */
  truncated?: boolean;
  /** Postgres: rows returned or changed per call. */
  rowsPerCall?: number;
  /** Postgres: the roles that ran it. */
  roles?: string[];
  /** Postgres (CloudNativePG): the part (0..1) of block reads served by shared buffers. */
  cacheHitShare?: number;
  /** Postgres (CloudNativePG): blocks read outside shared buffers per call. */
  blocksReadPerCall?: number;
  /** Postgres (postgres_exporter): block I/O time per call; 0 unless Postgres tracks I/O timing. */
  ioTimeMsPerCall?: number;
}

export interface DBStatementsResponse {
  /** The server's database: mysql (digests) or postgres (queryids). */
  kind?: 'mysql' | 'postgres' | string;
  statements: DBStatementRow[];
  digests: number;
  totalTimeMs: number;
  digestTextLimit?: number;
  windowSeconds: number;
  note?: string;
  incomplete?: string[];
}

export interface DBStatementService {
  service: string;
  namespace?: string;
  /** Calls in the tie hour, from traces. */
  calls: number;
  traceQL?: string;
}

export interface DBStatementServicesResponse {
  statements: Array<{ schema: string; digest: string; services: DBStatementService[] }>;
  matched: number;
  ambiguous: number;
  unmatched: number;
  tieFrom?: number;
  tieTo?: number;
  hosts: string[];
  note?: string;
  incomplete?: string[];
}

export interface DBStatementDetailResponse {
  found: boolean;
  statement?: DBStatementRow;
  timeline: DBTimeline;
  note?: string;
  incomplete?: string[];
}

export interface DBTableRow {
  schema: string;
  table: string;
  waitSeconds: number;
  share: number;
  fetch: number;
  insert: number;
  update: number;
  delete: number;
}

export interface DBUnusedIndex {
  schema: string;
  table: string;
  index: string;
  tableIdle: boolean;
}

export interface DBTablesResponse {
  tables: DBTableRow[];
  /** null when the window is too short or the data cannot tell (unusedNote). */
  unusedIndexes: DBUnusedIndex[] | null;
  unusedTotal: number;
  unusedNote?: string;
  windowSeconds: number;
  incomplete?: string[];
}

const serverPath = (id: string) => `/databases/${encodeURIComponent(id)}`;

/** Every database server the exporters report. */
export function getDatabases(from: number, to: number, environment?: string): Promise<DatabasesResponse> {
  return fetchResource<DatabasesResponse>('/databases', withEnv(timeParams(from, to), environment));
}

/** Which services use which server. */
export function getDatabaseTies(
  from: number,
  to: number,
  tracesUid: string,
  environment?: string
): Promise<DBTiesResponse> {
  return fetchResource<DBTiesResponse>('/databases/ties', withEnv({ ...timeParams(from, to), tracesUid }, environment));
}

export function getDatabaseServer(
  id: string,
  from: number,
  to: number,
  environment?: string
): Promise<DBServerDetailResponse> {
  return fetchResource<DBServerDetailResponse>(serverPath(id), withEnv(timeParams(from, to), environment));
}

export function getDatabaseStatements(
  id: string,
  from: number,
  to: number,
  environment?: string
): Promise<DBStatementsResponse> {
  return fetchResource<DBStatementsResponse>(
    `${serverPath(id)}/statements`,
    withEnv(timeParams(from, to), environment)
  );
}

export function getDatabaseStatementServices(
  id: string,
  from: number,
  to: number,
  tracesUid: string,
  environment?: string
): Promise<DBStatementServicesResponse> {
  return fetchResource<DBStatementServicesResponse>(
    `${serverPath(id)}/statements/services`,
    withEnv({ ...timeParams(from, to), tracesUid }, environment)
  );
}

export function getDatabaseStatement(
  id: string,
  schema: string,
  digest: string,
  from: number,
  to: number,
  environment?: string
): Promise<DBStatementDetailResponse> {
  return fetchResource<DBStatementDetailResponse>(
    `${serverPath(id)}/statement`,
    withEnv({ ...timeParams(from, to), schema, digest }, environment)
  );
}

export function getDatabaseTables(
  id: string,
  from: number,
  to: number,
  environment?: string
): Promise<DBTablesResponse> {
  return fetchResource<DBTablesResponse>(`${serverPath(id)}/tables`, withEnv(timeParams(from, to), environment));
}
