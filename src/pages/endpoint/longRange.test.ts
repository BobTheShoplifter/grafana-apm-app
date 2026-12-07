import { SceneQueryRunner, sceneGraph } from '@grafana/scenes';
import { EndpointDetailResponse, ServiceEndpointRow } from '../../api/client';
import { buildSummaryScene, buildTopEndpointsScene, buildVersionScene, serviceSelectors } from './endpointScene';
import {
  LONG_RANGE_MS,
  SpanMetricsCharts,
  isLongRange,
  longRangeSummaryQueries,
  longRangeTopEndpointQueries,
  longRangeVersionQueries,
  spanMetricsNote,
  topEndpointNames,
} from './longRange';
import { formatLatency } from './format';

const charts: SpanMetricsCharts = {
  metricsUid: 'mimir',
  calls: 'traces_spanmetrics_calls_total',
  buckets: 'traces_spanmetrics_latency_bucket',
  sums: 'traces_spanmetrics_latency_sum',
  toSeconds: '',
  requests: 'service_name="api", span_kind=~"SPAN_KIND_SERVER|SPAN_KIND_CONSUMER"',
  serviceRequests: 'service_name="api", span_kind=~"SPAN_KIND_SERVER|SPAN_KIND_CONSUMER"',
  callsOut: 'service_name="api", span_kind=~"SPAN_KIND_CLIENT|SPAN_KIND_PRODUCER"',
  endpoint: false,
};

describe('long windows', () => {
  it('starts past 6 hours', () => {
    expect(isLongRange(0, LONG_RANGE_MS)).toBe(false);
    expect(isLongRange(0, LONG_RANGE_MS + 1000)).toBe(true);
  });

  it('asks span metrics the questions the TraceQL charts ask', () => {
    const q = longRangeSummaryQueries(charts);
    expect(q.requests.map((x) => x.expr)).toEqual([
      `sum(rate(traces_spanmetrics_calls_total{${charts.requests}, status_code!="STATUS_CODE_ERROR"}[$__rate_interval]))`,
      `label_replace(sum(rate(traces_spanmetrics_calls_total{${charts.requests}, status_code="STATUS_CODE_ERROR"}[$__rate_interval])), "status", "error", "", "")`,
    ]);
    expect(q.errorsByCode[0].expr).toContain('sum by (http_response_status_code)');
    expect(q.latency.map((x) => x.expr.match(/"p", "([\d.]+)"/)?.[1])).toEqual(['0.5', '0.75', '0.9', '0.95', '0.99']);
    expect(q.latency[0].expr).toContain('histogram_quantile(0.5, sum by (le) (rate(traces_spanmetrics_latency_bucket{');
    // Time in calls out by peer against all request time, both from the duration sums.
    expect(q.share[0].expr).toBe(
      `sum(rate(traces_spanmetrics_latency_sum{${charts.serviceRequests}}[$__rate_interval]))`
    );
    expect(q.share[1].expr).toBe(
      `label_replace(sum by (db_system, server_address, messaging_system) (rate(traces_spanmetrics_latency_sum{${charts.callsOut}}[$__rate_interval])), "apm_peer", "1", "", "")`
    );
    expect(q.requests.every((x) => x.range && !x.instant)).toBe(true);
    const ms = longRangeSummaryQueries({ ...charts, toSeconds: ' / 1000' });
    expect(ms.latency[0].expr).toContain(')) / 1000, "p"');
    expect(longRangeVersionQueries(charts).p95[0].expr).toContain('sum by (service_version, le)');
  });

  it('charts only the endpoints the table ranks first, names escaped', () => {
    const q = longRangeTopEndpointQueries(charts, { requests: ['GET /a.b', 'x|y'], slowest: ['GET /"q"'], errors: [] });
    expect(q.requests[0].expr).toContain('span_name=~"GET /a\\\\.b|x\\\\|y"');
    expect(q.p95[0].expr).toContain('span_name=~"GET /\\"q\\""');
    expect(q.errors[0].expr).toContain('span_name=~""');
  });

  it('picks the top endpoints from the table', () => {
    const row = (name: string, requests: number, p95Ms: number, errors: number): ServiceEndpointRow => ({
      name,
      kind: 'server',
      requests,
      rate: 0,
      errors,
      errorRate: 0,
      p50Ms: 0,
      p95Ms,
      p99Ms: 0,
      totalSec: 0,
    });
    const top = topEndpointNames([row('a', 10, 5, 0), row('b', 30, 1, 2), row('c', 20, 9, 1)], 2);
    expect(top).toEqual({ requests: ['b', 'c'], slowest: ['c', 'a'], errors: ['b', 'c'] });
  });

  it('sends a long window to the metrics datasource only', () => {
    const input = { sel: serviceSelectors('', 'api'), tracesUid: 'tempo', service: 'api', from: 'now-7d', to: 'now' };
    const datasources = (scene: Parameters<typeof sceneGraph.findAllObjects>[0]) =>
      sceneGraph
        .findAllObjects(scene, (o) => o instanceof SceneQueryRunner)
        .map((r) => (r as SceneQueryRunner).state.datasource?.type);
    const top = { requests: ['a'], slowest: ['a'], errors: [] };
    for (const scene of [
      buildSummaryScene({ ...input, spanMetrics: charts, windowMs: 7 * 86400_000 }),
      buildVersionScene({ ...input, spanMetrics: charts }),
      buildTopEndpointsScene({ ...input, spanMetrics: charts }, top),
    ]) {
      const types = datasources(scene);
      expect(types.length).toBeGreaterThan(0);
      expect(types.every((t) => t === 'prometheus')).toBe(true);
    }
    // A short window stays on Tempo.
    expect(datasources(buildSummaryScene(input)).every((t) => t === 'tempo')).toBe(true);
  });
});

describe('spanMetricsNote', () => {
  const base = { mode: 'traceql', source: 'spanmetrics', metricsStepMs: 3600_000 } as EndpointDetailResponse;
  const day = 86400_000;
  const to = 30 * day;

  it('says nothing for TraceQL answers', () => {
    expect(spanMetricsNote({ ...base, source: 'traceql' }, 0)).toBeNull();
    expect(spanMetricsNote(undefined, 0)).toBeNull();
  });

  it('names the resolution and the part the traces cover', () => {
    expect(spanMetricsNote({ ...base, traceFrom: to - day, traceTo: to }, to - 7 * day)).toBe(
      'From span metrics (every request, hourly totals). Traces: last 24 h.'
    );
    expect(
      spanMetricsNote(
        {
          ...base,
          metricsStepMs: day,
          traceFrom: to - day,
          traceTo: to,
          traceSections: ['callers', 'calls out', 'error groups', 'span summary'],
        },
        0
      )
    ).toBe(
      'From span metrics (every request, daily totals). Callers, calls out, error details, span summary and traces: last 24 h.'
    );
  });

  it('says when the traces cover all of it, or none', () => {
    expect(spanMetricsNote({ ...base, traceFrom: to - 12 * 3600_000, traceTo: to }, to - 12 * 3600_000)).toBe(
      'From span metrics (every request, hourly totals).'
    );
    expect(spanMetricsNote(base, 0)).toBe(
      'From span metrics (every request, hourly totals). Traces: none, traces are not kept this far back.'
    );
  });

  it('marks a percentile at the top latency bucket as a lower bound', () => {
    expect(formatLatency(4100, 4100)).toBe('≥ 4.10s');
    expect(formatLatency(12.5, 4100)).toBe('12.5ms');
    expect(formatLatency(4100)).toBe('4.10s');
  });
});
