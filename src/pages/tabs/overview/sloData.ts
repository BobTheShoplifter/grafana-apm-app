/**
 * SLO / error-budget data layer for the Overview panel (M7).
 *
 * Grafana's managed SLO product is Cloud-only, so this is the OSS-niche
 * equivalent computed straight off the RED error ratio from span metrics. The
 * numbers are derived client-side from three queries:
 *
 *   - requests per day by status, as a RANGE query with a one-day step over the
 *     compliance window up to the last midnight (UTC). Past days never change,
 *     so the query frontend's results cache answers them after the first load.
 *     A 30-day INSTANT query is never cached and reads every sample of the
 *     window on each page view, which held the queriers for tens of seconds.
 *   - requests since midnight by status (a small instant query)
 *   - errorRatio1h : the current burn rate, as a multiple of the budget
 *
 * The window is labelled with the days that actually hold data: a metrics store
 * that keeps 14 days of data shows 14-day compliance, not 30.
 *
 * The SLO *target* only scales the budget divisor, so the queries do NOT depend
 * on it — changing the target selector re-computes instantly with no refetch.
 *
 * We query Mimir directly through Grafana's datasource-proxy resource route
 * (`/api/datasources/uid/<uid>/resources/api/v1/...`) rather than adding a
 * backend endpoint: the compliance window is independent of the page time
 * picker, so the existing `/health` summary (which follows the picker) can't
 * supply it, and a Scenes panel can't surface three scalars as a budget bar +
 * burn multiple.
 */

import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import { otel } from '../../../otelconfig';
import { LabelOverrides } from '../../../types/plugin';
import { sanitizeLabelValue } from '../../../utils/sanitize';
import pluginJson from '../../../plugin.json';

/** Selectable SLO targets, matching the panel's RadioButtonGroup. */
export const SLO_TARGETS = [0.99, 0.995, 0.999, 0.9999] as const;
export const DEFAULT_SLO_TARGET = 0.999;

/**
 * Minimum total requests over the window for a compliance ratio to be meaningful.
 * Even a 99% target needs ~100 requests before a single error moves the number,
 * so 1000 is a conservative floor below which we degrade to "not enough data".
 */
export const MIN_SLO_SAMPLES = 1000;

/** The longest compliance window asked for, in days (today counts as one). */
export const SLO_WINDOW_DAYS = 30;

const DAY_SEC = 86400;

export interface SloRawMetrics {
  /** Error ratio over the window (0..1), or null when the window has no traffic. */
  errorRatio: number | null;
  /** Total requests over the window, for the data-sufficiency guard. */
  total: number | null;
  /** Days the window covers, from the first day with traffic to today; null without traffic. */
  windowDays: number | null;
  /** Error ratio over the trailing 1h (0..1), or null when 1h has no traffic. */
  errorRatio1h: number | null;
}

/** One `sum by (status_code)` series: [unix seconds, requests] points. */
export interface StatusSeries {
  status: string;
  points: Array<[number, number]>;
}

export type SloStatus = 'healthy' | 'warning' | 'critical' | 'unknown';

export interface SloComputed {
  /** False when the 30d window has too little traffic for a meaningful ratio. */
  enoughData: boolean;
  /** 30d compliance as a percentage (e.g. 99.97), or null when not enough data. */
  compliancePct: number | null;
  /** Remaining error budget as a percentage; may be negative when overspent. */
  budgetRemainingPct: number | null;
  /** Current burn rate over 1h as a multiple of the budget, or null. */
  burnRate1h: number | null;
  /** Traffic-light status derived from the remaining budget. */
  status: SloStatus;
}

/**
 * Build the PromQL label selector for a service, mirroring buildServiceScene's
 * svcFilter (service_name [+ service_namespace] [+ deployment env]) and its label
 * overrides: with the built-in names, a deployment whose span metrics say `service`
 * matched nothing and the error budget never had data. Multiple comma-separated
 * environments become a regex matcher, like the backend's envMatcher.
 */
export function sloSelector(
  service: string,
  namespace: string,
  environment?: string,
  labels: Pick<LabelOverrides, 'serviceNameLabel' | 'serviceNamespaceLabel' | 'deploymentEnvLabel'> = {}
): string {
  const envLabel = labels.deploymentEnvLabel || otel.labels.deploymentEnv;
  let sel = `${labels.serviceNameLabel || otel.labels.serviceName}="${sanitizeLabelValue(service)}"`;
  if (namespace) {
    sel += `, ${labels.serviceNamespaceLabel || otel.labels.serviceNamespace}="${sanitizeLabelValue(namespace)}"`;
  }
  if (environment) {
    const envs = environment
      .split(',')
      .map((e) => sanitizeLabelValue(e.trim()))
      .filter(Boolean);
    if (envs.length === 1) {
      sel += `, ${envLabel}="${envs[0]}"`;
    } else if (envs.length > 1) {
      sel += `, ${envLabel}=~"${envs.join('|')}"`;
    }
  }
  return sel;
}

/** Error ratio over `window`; `or vector(0)` keeps a zero-error window a real 0. */
function errorRatioExpr(calls: string, selector: string, window: string): string {
  const err = `${selector}, ${otel.labels.statusCode}="${otel.statusCodes.error}"`;
  return `(sum(rate(${calls}{${err}}[${window}])) or vector(0)) / sum(rate(${calls}{${selector}}[${window}]))`;
}

interface PromVectorResponse {
  data?: { result?: Array<{ value?: [number, string] }> };
}

/**
 * Run one Prometheus instant query through the datasource proxy and return the
 * scalar value, or null when the result is empty / non-numeric.
 */
export async function promInstant(uid: string, query: string, timeSec: number): Promise<number | null> {
  const params = new URLSearchParams({ query, time: String(timeSec) });
  const resp = await lastValueFrom(
    getBackendSrv().fetch<PromVectorResponse>({
      url: `/api/datasources/uid/${encodeURIComponent(uid)}/resources/api/v1/query?${params.toString()}`,
      method: 'GET',
    })
  );
  const raw = resp.data?.data?.result?.[0]?.value?.[1];
  if (raw === undefined) {
    return null;
  }
  const n = Number(raw);
  return Number.isFinite(n) ? n : null;
}

interface PromSeriesResponse {
  data?: {
    result?: Array<{
      metric?: Record<string, string>;
      value?: [number, string];
      values?: Array<[number, string]>;
    }>;
  };
}

/** Run a query through the datasource proxy and return its series by status code. */
async function promByStatus(uid: string, path: string, params: Record<string, string>): Promise<StatusSeries[]> {
  const qs = new URLSearchParams(params);
  const resp = await lastValueFrom(
    getBackendSrv().fetch<PromSeriesResponse>({
      url: `/api/datasources/uid/${encodeURIComponent(uid)}/resources/api/v1/${path}?${qs.toString()}`,
      method: 'GET',
    })
  );
  return (resp.data?.data?.result ?? []).map((r) => {
    const raw = r.values ?? (r.value ? [r.value] : []);
    const points = raw.map(([t, v]): [number, number] => [Number(t), Number(v)]).filter(([, v]) => Number.isFinite(v));
    return { status: r.metric?.[otel.labels.statusCode] ?? '', points };
  });
}

/**
 * Sum daily request counts (each point counts the day before it) plus today's,
 * into the window's error ratio, total and the days it covers. Pure.
 */
export function sloFromDays(
  days: StatusSeries[],
  today: StatusSeries[],
  nowSec: number
): Pick<SloRawMetrics, 'errorRatio' | 'total' | 'windowDays'> {
  const isError = (s: StatusSeries) => s.status === otel.statusCodes.error;
  let total = 0;
  let errors = 0;
  let firstDayEnd = Infinity;
  for (const s of days) {
    for (const [t, v] of s.points) {
      total += v;
      if (isError(s)) {
        errors += v;
      }
      if (v > 0) {
        firstDayEnd = Math.min(firstDayEnd, t);
      }
    }
  }
  const midnight = Math.floor(nowSec / DAY_SEC) * DAY_SEC;
  for (const s of today) {
    for (const [, v] of s.points) {
      total += v;
      if (isError(s)) {
        errors += v;
      }
      if (v > 0) {
        firstDayEnd = Math.min(firstDayEnd, midnight + DAY_SEC);
      }
    }
  }
  if (total <= 0 || !Number.isFinite(firstDayEnd)) {
    return { errorRatio: null, total: total > 0 ? total : null, windowDays: null };
  }
  const windowStart = firstDayEnd - DAY_SEC;
  const windowDays = Math.min(SLO_WINDOW_DAYS, Math.max(1, Math.ceil((nowSec - windowStart) / DAY_SEC)));
  return { errorRatio: errors / total, total, windowDays };
}

/** Fetch the raw metrics the panel needs (compliance, sufficiency, window, burn). */
export async function fetchSloMetrics(
  uid: string,
  calls: string,
  selector: string,
  nowMs: number = Date.now()
): Promise<SloRawMetrics> {
  const nowSec = Math.floor(nowMs / 1000);
  const midnight = Math.floor(nowSec / DAY_SEC) * DAY_SEC;
  // Points at each midnight count the day before; with today that is SLO_WINDOW_DAYS days.
  const firstPoint = midnight - (SLO_WINDOW_DAYS - 2) * DAY_SEC;
  const sinceMidnight = Math.max(60, nowSec - midnight);
  const byStatus = (range: string) => `sum by (${otel.labels.statusCode}) (increase(${calls}{${selector}}[${range}]))`;
  const [days, today, errorRatio1h] = await Promise.all([
    promByStatus(uid, 'query_range', {
      query: byStatus('1d'),
      start: String(firstPoint),
      end: String(midnight),
      step: String(DAY_SEC),
    }),
    promByStatus(uid, 'query', { query: byStatus(`${sinceMidnight}s`), time: String(nowSec) }),
    promInstant(uid, errorRatioExpr(calls, selector, '1h'), nowSec),
  ]);
  return { ...sloFromDays(days, today, nowSec), errorRatio1h };
}

/**
 * Derive compliance, remaining budget, burn rate and status from the raw
 * metrics for a given SLO target. Pure — the whole target selector is just a
 * re-run of this function.
 */
export function computeSlo(raw: SloRawMetrics, target: number): SloComputed {
  const budget = 1 - target;
  const burnRate1h = raw.errorRatio1h === null || budget <= 0 ? null : raw.errorRatio1h / budget;

  const enoughData = raw.errorRatio !== null && raw.total !== null && raw.total >= MIN_SLO_SAMPLES && budget > 0;

  if (!enoughData) {
    return { enoughData: false, compliancePct: null, budgetRemainingPct: null, burnRate1h, status: 'unknown' };
  }

  const errorRatio = raw.errorRatio as number;
  const compliancePct = (1 - errorRatio) * 100;
  const consumed = errorRatio / budget; // fraction of the budget spent
  const budgetRemainingPct = (1 - consumed) * 100;

  const status: SloStatus = budgetRemainingPct > 50 ? 'healthy' : budgetRemainingPct > 20 ? 'warning' : 'critical';

  return { enoughData: true, compliancePct, budgetRemainingPct, burnRate1h, status };
}

/** Format an SLO target fraction as its percentage label ("99.9%"). */
export function formatSloTarget(target: number): string {
  const pct = Math.round(target * 1e7) / 1e5;
  return `${pct}%`;
}

export type BurnWindow = 'fast' | 'slow';

/**
 * Fetch the server-rendered burn-rate alert template URL for one window/tier.
 * Uses the same `/alert-templates/<kind>` resource as the other templates (the
 * query shape, detected calls metric and datasource UID all stay server-side);
 * the caller appends returnTo via buildAlertRuleUrl before navigating.
 */
export async function fetchSloBurnTemplateUrl(opts: {
  namespace?: string;
  service: string;
  environment?: string;
  target: number;
  window: BurnWindow;
}): Promise<string> {
  const params = new URLSearchParams({
    service: opts.service,
    window: opts.window,
    slo: String(opts.target),
  });
  if (opts.namespace) {
    params.set('namespace', opts.namespace);
  }
  if (opts.environment) {
    params.set('environment', opts.environment);
  }
  const resp = await lastValueFrom(
    getBackendSrv().fetch<{ url: string }>({
      url: `/api/plugins/${pluginJson.id}/resources/alert-templates/slo-burn-rate?${params.toString()}`,
      method: 'GET',
    })
  );
  return resp.data.url;
}
