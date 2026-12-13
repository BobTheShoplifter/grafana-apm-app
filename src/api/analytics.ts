import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

// Log-pattern and trace-breakdown analytics. The fetch/param helpers mirror
// client.ts (they are module-private there); kept local to avoid widening
// client.ts's exported surface.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

/** Encode namespace for URL path segments, using '_' as placeholder for empty. */
function nsParam(namespace: string): string {
  return encodeURIComponent(namespace || '_');
}

async function fetchResource<T>(path: string, params?: Record<string, string>): Promise<T> {
  const url = params ? `${BASE_URL}${path}?${new URLSearchParams(params).toString()}` : `${BASE_URL}${path}`;
  const response = await lastValueFrom(getBackendSrv().fetch<T>({ url, method: 'GET' }));
  return response.data;
}

/** Convert millisecond timestamps to the seconds-based params the backend expects. */
function timeParams(from: number, to: number): Record<string, string> {
  return { from: String(Math.floor(from / 1000)), to: String(Math.floor(to / 1000)) };
}

// ---- Log patterns ----

export type LogPatternsMode = 'serverPatterns' | 'sampled' | 'unavailable';

export interface LogPattern {
  /** Clustered template (server mode) or normalized message title (sampled mode). */
  pattern: string;
  level: string;
  count: number;
  /** Representative raw line — sampled mode only; empty for server mode. */
  sample: string;
  firstSeenMs: number;
  lastSeenMs: number;
  /** Only appeared in the current window, not the preceding one (server mode). */
  isNew: boolean;
  /** Longest stable token — seeds the log search filter on click. */
  filterLiteral: string;
}

export interface LogPatternsResponse {
  mode: LogPatternsMode;
  patterns: LogPattern[];
  note?: string;
}

export async function getLogPatterns(
  namespace: string,
  service: string,
  from: number,
  to: number,
  lokiUid: string,
  environment?: string
): Promise<LogPatternsResponse> {
  return fetchResource<LogPatternsResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/logs/patterns`,
    {
      ...timeParams(from, to),
      lokiUid,
      ...(environment ? { environment } : {}),
    }
  );
}

// ---- Trace breakdown ----

export type TraceBreakdownMode = 'traceql' | 'spanmetrics' | 'unavailable';

export interface TraceBreakdownRow {
  value: string;
  rate: number;
  errorRate: number;
  p95Ms: number;
  p99Ms: number;
}

export interface TraceBreakdownResponse {
  mode: TraceBreakdownMode;
  dimension: string;
  /** Group-by dimensions that carry data for this service. */
  dimensions: string[];
  rows: TraceBreakdownRow[];
  note?: string;
  /**
   * The columns whose queries did not answer ("rate", "errors", "p95", "p99"): they read 0 but
   * are unknown. Absent when everything answered.
   */
  incomplete?: string[];
}

export async function getTraceBreakdown(
  namespace: string,
  service: string,
  from: number,
  to: number,
  tracesUid: string,
  dimension: string
): Promise<TraceBreakdownResponse> {
  return fetchResource<TraceBreakdownResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/traces/breakdown`,
    {
      ...timeParams(from, to),
      tracesUid,
      dimension,
    }
  );
}

// ---- Top database queries (issue #119 Phase 2) ----

export type TopQueriesMode = 'traceql' | 'unavailable';

export interface TopQuery {
  /** Normalized statement — literals replaced by ?, never raw (PII-safe). Empty when not recorded. */
  statement: string;
  dbSystem: string;
  /** Calls, and how many of them failed. */
  count: number;
  errors: number;
  totalTimeMs: number;
  avgTimeMs: number;
  p95Ms: number;
  /** Fraction (0..1) of the service's database time spent in this statement. */
  timeShare: number;
  /** TraceQL search for the spans that ran this statement. */
  traceQL?: string;
}

export interface TopQueriesResponse {
  mode: TopQueriesMode;
  /** The busiest statements by total time. */
  queries: TopQuery[];
  /** Database spans counted (every span in the window) and the time they took. */
  spans: number;
  totalTimeMs: number;
  /** Distinct statements in the window (queries keeps the top ones). */
  statements: number;
  windowSeconds: number;
  note?: string;
  /** Numbers Tempo did not answer for: they read 0 but are unknown. */
  incomplete?: string[];
}

/**
 * The service's database statements by total time, counted over every database client
 * span in the window (TraceQL metrics). Statements are normalized on the backend.
 */
export async function getTopQueries(
  namespace: string,
  service: string,
  from: number,
  to: number,
  tracesUid: string
): Promise<TopQueriesResponse> {
  return fetchResource<TopQueriesResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/database/queries`,
    {
      ...timeParams(from, to),
      tracesUid,
    }
  );
}

// ---- Error tracking (errors grouped by stack trace) ----

export interface ErrorTrackingGroup {
  fingerprint: string;
  /** "exception": recorded with an exception event; "status": a failed request or call without one. */
  kind: 'exception' | 'status';
  type: string;
  /** Newest message, normalized (numbers, ids, emails and URLs replaced). */
  message?: string;
  /** The span the error was recorded on, its kind, and the host a failed call went to. */
  where: string;
  spanKind?: string;
  peer?: string;
  /** HTTP status of the request it failed. */
  statusCode?: string;
  /** Top in-app stack frames, innermost first: "function (file)". */
  frames?: string[];
  /** The same frames with their lines, from the busiest stack variant. */
  stack?: ErrorStackFrame[];
  /** The service.version that recorded that variant: the code the frames link to. */
  stackVersion?: string;
  count: number;
  buckets: number[];
  /** Unix ms. First seen looks back up to 7 days before the window. */
  firstSeen: number;
  /** True when the group was already there when the lookback starts. */
  firstSeenBeyond?: boolean;
  lastSeen: number;
  /** First appeared after the latest version started serving. */
  new: boolean;
  versions?: string[];
  /** Requests it happened in, most frequent first (from the newest traces). */
  endpoints?: string[];
  traceId?: string;
  spanId?: string;
}

/** One parsed stack frame (pkg/plugin/fingerprint StackFrame). */
export interface ErrorStackFrame {
  function?: string;
  /** The path as the runtime wrote it. */
  file?: string;
  /** 0 or absent when the stack trace does not say. */
  line?: number;
  inApp: boolean;
}

export interface ErrorDeploy {
  version: string;
  /** Unix ms the version started serving; 0 when that was before the version lookback. */
  at: number;
  previous?: string;
}

export interface ErrorTrackingResponse {
  mode: 'traceql' | 'unavailable';
  note?: string;
  groups: ErrorTrackingGroup[];
  /** Errors in the window, every group together. */
  errors: number;
  /** Groups in the window; `groups` lists the largest of them. */
  groupCount?: number;
  bucketMs: number;
  lookbackFrom: number;
  deploy?: ErrorDeploy;
  incomplete?: string[];
}

/** The service's errors grouped by stack trace, from every error span in the window. */
export async function getServiceErrors(
  namespace: string,
  service: string,
  from: number,
  to: number,
  tracesUid: string
): Promise<ErrorTrackingResponse> {
  return fetchResource<ErrorTrackingResponse>(`/services/${nsParam(namespace)}/${encodeURIComponent(service)}/errors`, {
    ...timeParams(from, to),
    tracesUid,
  });
}

// ---- N+1 patterns (issue #119 Phase 3) ----

export type NPlusOneMode = 'traceql' | 'unavailable';

/** Where the repeated calls sit in an example request's code. */
export interface NPlusOneWhere {
  /** The span the loop runs in (code.namespace.code.function, else its name). */
  function?: string;
  /** What it calls on each pass; empty when it runs the statement itself. */
  calls?: string;
  iterations?: number;
  /** Runs of the statement the loop made, of `of` in the example request. */
  repeats: number;
  of: number;
  /** The loop is the request's own span (no function spans in between). */
  inHandler?: boolean;
  /** No single loop: where the runs come from. */
  spread?: Array<{ function: string; count: number }>;
  spanId?: string;
}

export interface NPlusOneExample {
  /** 32 hex characters. */
  traceId: string;
  /** The request's own entry span. */
  spanId?: string;
  repeats: number;
  timeMs: number;
  durationMs: number;
  startMs: number;
}

/** One repeated statement in one endpoint's requests. */
export interface NPlusOnePattern {
  /** The service's own entry span: server or consumer span name, or a scheduled job's root. */
  endpoint: string;
  endpointKind: 'server' | 'consumer' | 'job' | string;
  dbSystem: string;
  /** Normalized statement, or the command of a key-value store — never a raw literal. */
  statement: string;
  /** Requests that ran it at least `threshold` times, of the endpoint's requests (0 = unknown). */
  requests: number;
  endpointRequests?: number;
  medianRepeats: number;
  maxRepeats: number;
  /** Time the repeated calls take per affected request (median) and their share of it (0..1). */
  medianTimeMs: number;
  medianShare: number;
  /** Over every affected request: the sort key. */
  totalTimeMs: number;
  where?: NPlusOneWhere;
  examples: NPlusOneExample[];
  remediation: string;
}

export interface NPlusOneResponse {
  mode: NPlusOneMode;
  patterns: NPlusOnePattern[];
  /** Requests the service served in the scanned window (0 = unknown); every one was checked. */
  requests: number;
  affectedRequests: number;
  /** Repeat groups that ran outside any request (work that outlived its request). */
  unattributed: number;
  /** A search hit its trace limit: the counts are a lower bound. */
  truncated: boolean;
  /** The scanned window, Unix ms. */
  from: number;
  to: number;
  windowSeconds: number;
  threshold: number;
  note?: string;
  incomplete?: string[];
}

/**
 * The service's N+1 patterns: every request of the last hour of the window checked for a
 * statement run at least `threshold` times. Kept on the backend, so a second caller (the
 * Database tab and the Backend tab) reads the same answer.
 */
export async function getNPlusOne(
  namespace: string,
  service: string,
  from: number,
  to: number,
  tracesUid: string
): Promise<NPlusOneResponse> {
  return fetchResource<NPlusOneResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/database/nplusone`,
    {
      ...timeParams(from, to),
      tracesUid,
    }
  );
}

// ---- Database servers ----

export interface DatabaseHost {
  system: string;
  address: string;
  namespaces?: string[];
  /** The app's side, from its client spans. */
  calls: number;
  errors: number;
  p95Ms: number;
  /** Why no server could be tied to the host. */
  reason?: string;
}

export interface ServerStat {
  key: string;
  label: string;
  value: number;
  unit: 'count' | 'percent' | 'ms' | 's' | 'bytes' | 'ops' | 'text' | string;
  text?: string;
  status?: '' | 'warn' | 'bad';
  help?: string;
}

export interface RedisCommandStat {
  command: string;
  calls: number;
  clientCalls: number;
  avgUs: number;
  p99Us?: number;
  failed?: number;
}

export interface DatabaseServer {
  host: DatabaseHost;
  kind: 'mysql' | 'redis' | 'postgres' | string;
  target: string;
  labels: Record<string, string>;
  /** How the server was tied to the host. */
  matchedBy: string;
  up: boolean;
  stats: ServerStat[];
  commands?: RedisCommandStat[];
  /** The server's id on the Databases page. */
  serverId?: string;
}

export interface StatementFlag {
  kind: 'full_scan' | 'examine_ratio' | 'tmp_disk' | 'lock_wait' | 'sort_merge' | 'errors' | string;
  text: string;
}

/** MySQL's own numbers for one of the service's statements (matched to exactly one digest). */
export interface MySQLStatementStats {
  statement: string;
  dbSystem: string;
  schema: string;
  digest: string;
  /** Calls on the server from every client. */
  calls: number;
  avgLatencyMs: number;
  rowsExaminedPerCall: number;
  rowsSentPerCall: number;
  rowsAffectedPerCall: number;
  noIndexShare: number;
  tmpDiskTables: number;
  tmpTables: number;
  sortMergePasses: number;
  lockTimeMsPerCall: number;
  cpuTimeMsPerCall: number;
  errors: number;
  flags?: StatementFlag[];
}

export interface DatabaseServersResponse {
  mode: 'ok' | 'unavailable';
  servers: DatabaseServer[];
  unmatched: DatabaseHost[];
  statements: MySQLStatementStats[];
  ambiguousStatements: number;
  unmatchedStatements: number;
  /** Where the exporter cuts digest texts (0 when nothing looks cut). */
  digestTextLimit?: number;
  windowSeconds: number;
  note?: string;
  incomplete?: string[];
}

/** The database servers the service talks to, from their exporters, tied to its hosts. */
export async function getDatabaseServers(
  namespace: string,
  service: string,
  from: number,
  to: number,
  tracesUid: string,
  environment?: string
): Promise<DatabaseServersResponse> {
  return fetchResource<DatabaseServersResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/database/servers`,
    {
      ...timeParams(from, to),
      tracesUid,
      ...(environment ? { environment } : {}),
    }
  );
}
