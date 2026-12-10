import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';
import type { ChangeFlag } from './changes';

// The weekly report: what got worse or better for a namespace's services (or one service) this
// week against the week before. Computed by the backend from span metrics (every request), with
// new error types from the traces when asked for. Fetch helpers mirror client.ts (module-private
// there), as changes.ts does.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

export type ReportPeriod = 'week' | '24h';
export type ReportState = 'regressed' | 'new' | 'improved' | 'steady' | 'quiet';

/** A service's requests in one period. Error rate in %, latencies in ms. */
export interface ReportNumbers {
  requests: number;
  errors: number;
  rate: number;
  errorRate: number;
  p95Ms: number;
  p99Ms: number;
  hasLatency: boolean;
}

export interface ReportEndpoint {
  service: string;
  name: string;
  kind: 'server' | 'consumer';
  requests: number;
  previousRequests: number;
  errorRate: number;
  previousErrorRate: number;
  p95Ms: number;
  previousP95Ms: number;
  hasP95: boolean;
  latencyChanged: boolean;
  errorsChanged: boolean;
  /** Crosses the change flags' endpoint thresholds. */
  significant: boolean;
}

export interface ReportVersion {
  version: string;
  /** Start of the first step the version served in (unix ms). */
  firstSeen: number;
}

export interface ReportDeploys {
  count: number;
  versions: ReportVersion[];
  /** False when the service's spans carry no version. */
  known: boolean;
}

/** The share of the error budget (1 - target) the failed requests used: 1 is all of it. */
export interface ReportBudget {
  target: number;
  used: number;
  previousUsed: number;
  enoughData: boolean;
  previousEnoughData: boolean;
}

export interface ReportErrorType {
  service: string;
  type: string;
  count: number;
  /** The hour it first occurred (unix ms). */
  firstSeen: number;
}

export interface ReportService {
  name: string;
  namespace: string;
  state: ReportState;
  current: ReportNumbers;
  previous: ReportNumbers;
  /** A percentile at the histogram's highest finite bucket is at least that. */
  latencyCapMs?: number;
  /** Regressions, most important first. */
  flags: ChangeFlag[];
  improvements: ChangeFlag[];
  endpoints: ReportEndpoint[];
  improvedEndpoints: ReportEndpoint[];
  deploys: ReportDeploys;
  budget: ReportBudget;
  newErrorTypes: ReportErrorType[];
  note?: string;
}

export interface ReportSummary {
  services: number;
  regressed: number;
  new: number;
  improved: number;
  steady: number;
  quiet: number;
  deploys: number;
  newErrorTypes: number;
  overBudget: number;
}

export interface ReportErrorTypes {
  /** False when the traces do not reach far enough before the period: nothing is called new. */
  checked: boolean;
  historyFrom?: number;
  total: number;
  note?: string;
  failed?: boolean;
  tookMs: number;
}

export interface WeeklyReport {
  namespace: string;
  service?: string;
  environment?: string;
  period: ReportPeriod;
  /** The week's last day (YYYY-MM-DD, UTC). */
  weekEnding?: string;
  /** Unix ms. */
  from: number;
  to: number;
  previousFrom: number;
  previousTo: number;
  sloTarget: number;
  summary: ReportSummary;
  /** Most important regression first; quiet services last. */
  services: ReportService[];
  /** The biggest endpoint regressions of the whole report. */
  endpoints: ReportEndpoint[];
  latencyIncluded: boolean;
  /** False when span metrics cover clearly less of last week: shown, not compared. */
  compared: boolean;
  coverage: number;
  previousCoverage: number;
  /** Present when the error types were asked for. */
  errorTypes?: ReportErrorTypes;
  notes: string[];
  incomplete?: string[];
  generatedAt: number;
}

export interface ReportQuery {
  namespace: string;
  /** One service instead of the whole namespace. */
  service?: string;
  period: ReportPeriod;
  /** The week's last day (YYYY-MM-DD, UTC); omitted, yesterday. */
  week?: string;
  environment?: string;
  slo: number;
  /** Read the latency buckets (the slow part of a cold read). */
  latency: boolean;
  /** Add new error types from the traces. */
  errors: boolean;
  tracesUid?: string;
}

/** The report's resource path and query, shared by the JSON and Markdown fetches. Pure. */
export function reportRequest(q: ReportQuery, format?: 'markdown'): { path: string; params: URLSearchParams } {
  const ns = encodeURIComponent(q.namespace || '_');
  const path = q.service
    ? `/services/${ns}/${encodeURIComponent(q.service)}/weekly-report`
    : `/namespaces/${ns}/weekly-report`;
  const params = new URLSearchParams();
  if (q.period === '24h') {
    params.set('period', '24h');
  } else if (q.week) {
    params.set('week', q.week);
  }
  if (q.environment) {
    params.set('environment', q.environment);
  }
  params.set('slo', String(q.slo));
  if (!q.latency) {
    params.set('latency', 'skip');
  }
  if (q.errors) {
    params.set('errors', 'include');
  }
  if (q.tracesUid && (q.errors || format)) {
    params.set('tracesUid', q.tracesUid);
  }
  if (format) {
    params.set('format', format);
  }
  return { path, params };
}

export async function getWeeklyReport(q: ReportQuery): Promise<WeeklyReport> {
  const { path, params } = reportRequest(q);
  const resp = await lastValueFrom(
    getBackendSrv().fetch<WeeklyReport>({ url: `${BASE_URL}${path}?${params.toString()}`, method: 'GET' })
  );
  return resp.data;
}

/** The whole report (new error types included) as compact Markdown, for pasting elsewhere. */
export async function getWeeklyReportMarkdown(q: ReportQuery): Promise<string> {
  const { path, params } = reportRequest(q, 'markdown');
  const resp = await lastValueFrom(
    getBackendSrv().fetch<string>({
      url: `${BASE_URL}${path}?${params.toString()}`,
      method: 'GET',
      responseType: 'text',
    })
  );
  return resp.data;
}
