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
  errors: number;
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

// ---- N+1 query-pattern scan (issue #119 Phase 3) ----

export type NPlusOneMode = 'traceql' | 'unavailable';

export interface NPlusOneFinding {
  /** Normalized statement fingerprint — never a raw literal (PII-safe). */
  statement: string;
  dbSystem: string;
  /** db.sql.table when the driver populates it; often empty. */
  table?: string;
  /** How many times this normalized statement ran in the one request. */
  repeatCount: number;
  /** Root span / route the request entered through. */
  endpoint: string;
  /** DB spans observed in the trace (a bounded sample). */
  totalDbSpans: number;
  /** The offending trace, for the drill-down link. */
  traceId: string;
  /** Per-system remediation hint (JOIN/batch, MGET/pipeline, $in, …). */
  remediation: string;
}

export interface NPlusOneResponse {
  mode: NPlusOneMode;
  findings: NPlusOneFinding[];
  /** Candidate traces the scan inspected. */
  scannedTraces: number;
  /** True when the candidate-trace scan limit was hit. */
  truncated: boolean;
  /** Effective (possibly clamped) window scanned, in seconds. */
  windowSeconds: number;
  /** Per-trace repeat count that qualifies a finding. */
  threshold: number;
  note?: string;
}

/**
 * On-demand N+1 query-pattern scan for a service, from a bounded, cached Tempo
 * trace search on the backend. Triggered explicitly (a "Scan for N+1" action),
 * never continuously — the backend owns the Tempo cost bounds, normalization,
 * and the cache.
 */
export async function scanNPlusOne(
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
