import type { ChangeFlag } from '../../api/changes';
import { ReportNumbers, reportRequest } from '../../api/weeklyReport';
import {
  endpointHref,
  errorRateDelta,
  flagChip,
  formatCount,
  formatPct,
  formatPercentile,
  latencyDelta,
  latestFullDay,
  periodLabel,
  reportHref,
  requestsDelta,
  shiftWeek,
} from './reportModel';

const NOW = Date.parse('2026-12-10T09:41:00Z');

function numbers(over: Partial<ReportNumbers>): ReportNumbers {
  return { requests: 1000, errors: 0, rate: 0, errorRate: 0, p95Ms: 0, p99Ms: 0, hasLatency: true, ...over };
}

function flag(over: Partial<ChangeFlag>): ChangeFlag {
  return {
    kind: 'latency',
    scope: 'service',
    baseline: 'last_week',
    severity: 'warning',
    title: '',
    detail: '',
    current: 0,
    previous: 0,
    ...over,
  };
}

describe('report dates', () => {
  it('ends the default week yesterday (UTC)', () => {
    expect(latestFullDay(NOW)).toBe('2026-12-09');
  });

  it('moves by whole weeks and never past yesterday', () => {
    expect(shiftWeek('2026-12-09', -1, NOW)).toBe('2026-12-02');
    expect(shiftWeek('2026-12-02', 1, NOW)).toBe('2026-12-09');
    expect(shiftWeek('2026-12-05', 1, NOW)).toBe('2026-12-09');
    expect(shiftWeek('garbage', -1, NOW)).toBe('2026-12-09');
  });

  it('names both periods', () => {
    const to = Date.parse('2026-12-10T00:00:00Z');
    const week = 7 * 86_400_000;
    expect(
      periodLabel({ period: 'week', from: to - week, to, previousFrom: to - 2 * week, previousTo: to - week })
    ).toBe('Dec 3 – Dec 9 vs Nov 26 – Dec 2 (UTC)');
    const end = Date.parse('2026-12-10T09:40:00Z');
    expect(periodLabel({ period: '24h', from: end - 86_400_000, to: end, previousFrom: 0, previousTo: 0 })).toBe(
      'Dec 9, 09:40 – Dec 10, 09:40 vs the same hours a week earlier (UTC)'
    );
  });
});

describe('report numbers', () => {
  it('formats counts like the backend', () => {
    expect([950, 1234, 66_528, 1_210_000].map(formatCount)).toEqual(['950', '1.2k', '67k', '1.2M']);
  });

  it('formats error rates and capped percentiles', () => {
    expect([0, 0.05, 2.46].map(formatPct)).toEqual(['0%', '<0.1%', '2.5%']);
    expect(formatPercentile(1000, 1000)).toBe('≥ 1.00s');
    expect(formatPercentile(820, 1000)).toBe('820ms');
  });

  it('says how each number moved, and which way is worse', () => {
    expect(requestsDelta(numbers({ requests: 1100 }), numbers({ requests: 1000 }))).toEqual({
      text: '+10%',
      trend: 'flat',
    });
    expect(requestsDelta(numbers({}), numbers({ requests: 0 }))).toBeNull();
    expect(errorRateDelta(numbers({ errorRate: 2.5 }), numbers({ errorRate: 0.4 }))).toEqual({
      text: '+2.1 pts',
      trend: 'worse',
    });
    expect(errorRateDelta(numbers({ errorRate: 0.4 }), numbers({ errorRate: 2.5 }))?.trend).toBe('better');
    expect(latencyDelta(820, 260)).toEqual({ text: '×3.2', trend: 'worse' });
    expect(latencyDelta(300, 260)).toEqual({ text: '+15%', trend: 'worse' });
    expect(latencyDelta(130, 260)).toEqual({ text: '−50%', trend: 'better' });
    expect(latencyDelta(261, 260)?.trend).toBe('flat');
  });

  it('turns flags into short chips', () => {
    expect(flagChip(flag({ kind: 'latency', current: 820, previous: 260 }))).toBe('p95 ×3.2');
    expect(flagChip(flag({ kind: 'latency', scope: 'endpoint', current: 400, previous: 100 }))).toBe(
      'endpoint p95 ×4.0'
    );
    expect(flagChip(flag({ kind: 'errors', current: 4.5, previous: 0.3 }))).toBe('errors +4.2 pts');
    expect(flagChip(flag({ kind: 'traffic', current: 400, previous: 1000 }))).toBe('requests −60%');
    expect(flagChip(flag({ kind: 'traffic', current: 3000, previous: 1000 }))).toBe('requests ×3.0');
    expect(flagChip(flag({ kind: 'new_error' }))).toBe('new error');
  });

  it('turns improvements into chips that read as improvements', () => {
    expect(flagChip(flag({ kind: 'errors', severity: 'info', current: 0.4, previous: 6.2 }))).toBe('errors −5.8 pts');
    expect(flagChip(flag({ kind: 'latency', severity: 'info', current: 100, previous: 320 }))).toBe('p95 3.2× faster');
  });
});

describe('report links', () => {
  it('links a namespace or a service report, keeping the choices', () => {
    expect(reportHref('shop', undefined, {})).toBe('/a/nais-apm-app/namespaces/shop/weekly-report');
    expect(reportHref('shop', 'orders', { week: '2026-12-02', environment: 'prod', period: undefined })).toBe(
      '/a/nais-apm-app/services/shop/orders/weekly-report?week=2026-12-02&environment=prod'
    );
    expect(reportHref('', 'orders', { period: '24h' })).toBe(
      '/a/nais-apm-app/services/_/orders/weekly-report?period=24h'
    );
  });

  it('opens an endpoint over the report period', () => {
    expect(endpointHref('shop', 'orders', 'POST /orders', 'server', 1, 2, 'prod')).toBe(
      '/a/nais-apm-app/services/shop/orders/endpoint?name=POST+%2Forders&kind=server&from=1&to=2&environment=prod'
    );
  });

  it('asks the API for exactly what the page needs', () => {
    const base = {
      namespace: 'shop',
      period: 'week' as const,
      slo: 0.999,
      latency: false,
      errors: false,
      tracesUid: 'tempo',
    };
    const fast = reportRequest(base);
    expect(fast.path).toBe('/namespaces/shop/weekly-report');
    expect(fast.params.toString()).toBe('slo=0.999&latency=skip');
    const full = reportRequest({
      ...base,
      service: 'orders',
      week: '2026-12-02',
      latency: true,
      errors: true,
      environment: 'prod',
    });
    expect(full.path).toBe('/services/shop/orders/weekly-report');
    expect(full.params.toString()).toBe('week=2026-12-02&environment=prod&slo=0.999&errors=include&tracesUid=tempo');
    const md = reportRequest({ ...base, period: '24h', week: '2026-12-02', latency: true }, 'markdown');
    expect(md.params.toString()).toBe('period=24h&slo=0.999&tracesUid=tempo&format=markdown');
  });
});
