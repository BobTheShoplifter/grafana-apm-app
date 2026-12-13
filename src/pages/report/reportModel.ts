import type { ChangeFlag } from '../../api/changes';
import type { ReportNumbers, ReportService, ReportState, WeeklyReport } from '../../api/weeklyReport';
import { PLUGIN_BASE_URL } from '../../constants';
import { formatMs } from '../endpoint/format';

// Pure helpers for the weekly report page: dates, deltas, chip labels and links.

const DAY_MS = 86_400_000;

/** A UTC date as YYYY-MM-DD. */
export function isoDay(ms: number): string {
  return new Date(ms).toISOString().slice(0, 10);
}

/** The latest full day (UTC): the default week's last day. */
export function latestFullDay(nowMs: number = Date.now()): string {
  return isoDay(Math.floor(nowMs / DAY_MS) * DAY_MS - DAY_MS);
}

/** A week's last day moved by whole weeks, never past the latest full day. */
export function shiftWeek(week: string, weeks: number, nowMs: number = Date.now()): string {
  const day = Date.parse(`${week}T00:00:00Z`);
  const latest = latestFullDay(nowMs);
  if (!Number.isFinite(day)) {
    return latest;
  }
  const next = isoDay(day + weeks * 7 * DAY_MS);
  return next > latest ? latest : next;
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

/** "Dec 3" (UTC). */
export function shortDay(ms: number): string {
  const d = new Date(ms);
  return `${MONTHS[d.getUTCMonth()]} ${d.getUTCDate()}`;
}

/** "Dec 3, 14:00" (UTC). */
export function shortDayHour(ms: number): string {
  const d = new Date(ms);
  return `${shortDay(ms)}, ${String(d.getUTCHours()).padStart(2, '0')}:${String(d.getUTCMinutes()).padStart(2, '0')}`;
}

/** What the report compares: "Dec 3 – Dec 9 vs Nov 26 – Dec 2 (UTC)". */
export function periodLabel(r: Pick<WeeklyReport, 'period' | 'from' | 'to' | 'previousFrom' | 'previousTo'>): string {
  if (r.period === '24h') {
    return `${shortDayHour(r.from)} – ${shortDayHour(r.to)} vs the same hours a week earlier (UTC)`;
  }
  // `to` is the midnight after the last day.
  return `${shortDay(r.from)} – ${shortDay(r.to - DAY_MS)} vs ${shortDay(r.previousFrom)} – ${shortDay(r.previousTo - DAY_MS)} (UTC)`;
}

/** Request counts like the backend's: "950", "1.2k", "665k", "1.2M". */
export function formatCount(n: number): string {
  const v = Math.round(n);
  if (v >= 1e6) {
    return `${(v / 1e6).toFixed(1)}M`;
  }
  if (v >= 1e4) {
    return `${Math.round(v / 1e3)}k`;
  }
  if (v >= 1e3) {
    return `${(v / 1e3).toFixed(1)}k`;
  }
  return String(v);
}

/** An error rate in %: "<0.1%" for a sliver, "0%" for none. */
export function formatPct(p: number): string {
  if (p > 0 && p < 0.1) {
    return '<0.1%';
  }
  return p === 0 ? '0%' : `${p.toFixed(1)}%`;
}

/** A percentile, "≥ 4.10s" at the histogram's highest finite bucket. */
export function formatPercentile(ms: number, capMs?: number): string {
  return capMs && ms >= capMs ? `≥ ${formatMs(capMs)}` : formatMs(ms);
}

/** The error budget used: "42%". */
export function formatBudget(used: number): string {
  return `${Math.round(used * 100)}%`;
}

export type Trend = 'worse' | 'better' | 'flat';

export interface Delta {
  text: string;
  trend: Trend;
}

/** Requests against last week: "+12%". More or fewer requests is neither good nor bad. */
export function requestsDelta(cur: ReportNumbers, prev: ReportNumbers): Delta | null {
  if (prev.requests <= 0) {
    return null;
  }
  const pct = ((cur.requests - prev.requests) / prev.requests) * 100;
  return { text: Math.abs(pct) < 0.5 ? '±0%' : `${pct > 0 ? '+' : '−'}${Math.abs(Math.round(pct))}%`, trend: 'flat' };
}

/** The error rate against last week, in points: "+1.6 pts". */
export function errorRateDelta(cur: ReportNumbers, prev: ReportNumbers): Delta | null {
  if (prev.requests <= 0) {
    return null;
  }
  const d = cur.errorRate - prev.errorRate;
  if (Math.abs(d) < 0.05) {
    return { text: '±0 pts', trend: 'flat' };
  }
  return { text: `${d > 0 ? '+' : '−'}${Math.abs(d).toFixed(1)} pts`, trend: d > 0 ? 'worse' : 'better' };
}

/** A percentile against last week: "×2.3" when it grew, "−40%" when it fell. */
export function latencyDelta(cur: number, prev: number): Delta | null {
  if (prev <= 0 || cur <= 0) {
    return null;
  }
  const ratio = cur / prev;
  if (Math.abs(ratio - 1) < 0.05) {
    return { text: '±0%', trend: 'flat' };
  }
  if (ratio > 1) {
    return { text: ratio >= 1.5 ? `×${ratio.toFixed(1)}` : `+${Math.round((ratio - 1) * 100)}%`, trend: 'worse' };
  }
  return { text: `−${Math.round((1 - ratio) * 100)}%`, trend: 'better' };
}

export const STATE_LABELS: Record<ReportState, string> = {
  regressed: 'Regressed',
  new: 'New',
  improved: 'Improved',
  steady: 'Steady',
  quiet: 'Quiet',
};

/**
 * A flag as a short chip: "p95 ×3.1", "errors +4.2 pts", "requests −60%", "new error". An
 * improvement reads the other way: "p95 3.1× faster", "errors −4.2 pts".
 */
export function flagChip(f: ChangeFlag): string {
  const where = f.scope === 'endpoint' ? 'endpoint ' : '';
  switch (f.kind) {
    case 'latency':
      if (f.previous > 0 && f.current >= f.previous) {
        return `${where}p95 ×${(f.current / f.previous).toFixed(1)}`;
      }
      if (f.current > 0 && f.current < f.previous) {
        return `${where}p95 ${(f.previous / f.current).toFixed(1)}× faster`;
      }
      return `${where}p95`;
    case 'errors': {
      const pts = f.current - f.previous;
      return `${where}errors ${pts < 0 ? '−' : '+'}${Math.abs(pts).toFixed(1)} pts`;
    }
    case 'traffic': {
      if (f.previous <= 0) {
        return 'requests';
      }
      const pct = Math.round(((f.current - f.previous) / f.previous) * 100);
      return pct >= 100
        ? `requests ×${(f.current / f.previous).toFixed(1)}`
        : `requests ${pct > 0 ? '+' : '−'}${Math.abs(pct)}%`;
    }
    default:
      return 'new error';
  }
}

/** Whether a service's card opens with its details (endpoints, error types, deploys). */
export function opensExpanded(s: ReportService, single: boolean): boolean {
  return single || s.state === 'regressed';
}

/** The service's page, with the environment. */
export function serviceHref(namespace: string, service: string, environment?: string): string {
  const q = environment ? `?environment=${encodeURIComponent(environment)}` : '';
  return `${PLUGIN_BASE_URL}/services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}${q}`;
}

/** An endpoint's page over the report's period, so it opens on the same numbers. */
export function endpointHref(
  namespace: string,
  service: string,
  name: string,
  kind: string,
  fromMs: number,
  toMs: number,
  environment?: string
): string {
  const q = new URLSearchParams({ name, kind, from: String(fromMs), to: String(toMs) });
  if (environment) {
    q.set('environment', environment);
  }
  return `${PLUGIN_BASE_URL}/services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}/endpoint?${q.toString()}`;
}

/** A weekly report page (a namespace's or a service's), keeping the period, environment and target. */
export function reportHref(
  namespace: string,
  service: string | undefined,
  params: { period?: string; week?: string; environment?: string; slo?: string }
): string {
  const ns = encodeURIComponent(namespace || '_');
  const base = service
    ? `${PLUGIN_BASE_URL}/services/${ns}/${encodeURIComponent(service)}/weekly-report`
    : `${PLUGIN_BASE_URL}/namespaces/${ns}/weekly-report`;
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v) {
      q.set(k, v);
    }
  }
  const s = q.toString();
  return s ? `${base}?${s}` : base;
}
