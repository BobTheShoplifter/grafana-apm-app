import { FieldConfigOverridesBuilder, SceneQueryRunner } from '@grafana/scenes';
import { FieldConfig as TimeSeriesFieldConfig } from '@grafana/schema/dist/esm/raw/composable/timeseries/panelcfg/x/TimeSeriesPanelCfg_types.gen';
import {
  COMPARE_LABEL,
  addWeekComparison,
  comparisonName,
  spanMetricsMatcher,
  weekComparisonQueries,
  withComparisonStyle,
} from './weekComparison';

const base = {
  namespace: 'shop',
  service: 'checkout',
  callsMetric: 'traces_spanmetrics_calls_total',
  durationMetric: 'traces_spanmetrics_latency_bucket',
  durationUnit: 's',
};

describe('spanMetricsMatcher', () => {
  it('matches every request of a service', () => {
    expect(spanMetricsMatcher(base)).toBe(
      'service_name="checkout", service_namespace="shop", span_kind=~"SPAN_KIND_SERVER|SPAN_KIND_CONSUMER"'
    );
  });

  it('matches one endpoint, with the label overrides and the environment', () => {
    expect(
      spanMetricsMatcher({
        ...base,
        namespace: '',
        name: 'GET /a "b"',
        kind: 'consumer',
        environment: 'prod,prod-eu',
        serviceNameLabel: 'service',
        deploymentEnvLabel: 'deployment_environment',
      })
    ).toBe(
      'service="checkout", span_name="GET /a \\"b\\"", span_kind="SPAN_KIND_CONSUMER", deployment_environment=~"prod|prod-eu"'
    );
  });

  it('refuses a service name that cannot go into PromQL', () => {
    expect(spanMetricsMatcher({ ...base, service: 'a"}' })).toBeNull();
    expect(weekComparisonQueries({ ...base, service: 'a"}' })).toBeNull();
    expect(weekComparisonQueries({ ...base, callsMetric: '' })).toBeNull();
  });
});

describe('weekComparisonQueries', () => {
  it('asks for last week only for requests, and both weeks from span metrics for p95', () => {
    const q = weekComparisonQueries(base)!;
    const m = 'service_name="checkout", service_namespace="shop", span_kind=~"SPAN_KIND_SERVER|SPAN_KIND_CONSUMER"';
    expect(q.requests).toBe(
      `label_replace(sum(rate(traces_spanmetrics_calls_total{${m}}[$__rate_interval] offset 7d)), "${COMPARE_LABEL}", "requests", "", "")` +
        ` or label_replace(sum(rate(traces_spanmetrics_calls_total{${m}, status_code="STATUS_CODE_ERROR"}[$__rate_interval] offset 7d)), "${COMPARE_LABEL}", "errors", "", "")`
    );
    expect(q.latency).toBe(
      `label_replace(histogram_quantile(0.95, sum by (le) (rate(traces_spanmetrics_latency_bucket{${m}}[$__rate_interval]))), "${COMPARE_LABEL}", "p95", "", "")` +
        ` or label_replace(histogram_quantile(0.95, sum by (le) (rate(traces_spanmetrics_latency_bucket{${m}}[$__rate_interval] offset 7d))), "${COMPARE_LABEL}", "p95_last_week", "", "")`
    );
  });

  it('has a last-week-only p95 for charts that are span metrics themselves', () => {
    const q = weekComparisonQueries(base)!;
    expect(q.latencyLastWeek).toContain('offset 7d');
    expect(q.latencyLastWeek).toContain('"p95_last_week"');
    expect(q.latencyLastWeek).not.toContain('"p95"');
  });

  it('matches the calls out of the service when given span kinds', () => {
    expect(spanMetricsMatcher({ ...base, name: 'GET /a' }, ['SPAN_KIND_CLIENT', 'SPAN_KIND_PRODUCER'])).toBe(
      'service_name="checkout", service_namespace="shop", span_kind=~"SPAN_KIND_CLIENT|SPAN_KIND_PRODUCER"'
    );
  });

  it('converts a millisecond histogram to seconds', () => {
    const q = weekComparisonQueries({ ...base, durationUnit: 'ms' })!;
    expect(q.latency.match(/\) \/ 1000, "apm_compare"/g)).toHaveLength(2);
  });
});

describe('comparison series', () => {
  it('names the comparison series and leaves the rest alone', () => {
    expect(comparisonName({ [COMPARE_LABEL]: 'requests' })).toBe('Requests last week');
    expect(comparisonName({ [COMPARE_LABEL]: 'p95_last_week' })).toBe('p95 last week, span metrics');
    expect(comparisonName({ p: '0.95' })).toBeUndefined();
    expect(comparisonName(undefined)).toBeUndefined();
  });

  it('turns a Tempo runner into a mixed one with the comparison query', () => {
    const runner = new SceneQueryRunner({
      datasource: { uid: 'tempo-uid', type: 'tempo' },
      queries: [{ refId: 'A', query: '{} | rate()' }],
    });
    addWeekComparison(
      runner,
      { metricsUid: 'mimir-uid', requests: 'REQ', latency: 'LAT', latencyLastWeek: 'LW' },
      'latency'
    );
    expect(runner.state.datasource).toEqual({ type: 'mixed', uid: '-- Mixed --' });
    expect(runner.state.queries).toEqual([
      { refId: 'A', query: '{} | rate()', datasource: { uid: 'tempo-uid', type: 'tempo' } },
      { refId: 'WEEK', datasource: { uid: 'mimir-uid', type: 'prometheus' }, expr: 'LAT', range: true, instant: false },
    ]);
  });

  it('leaves the runner alone without a comparison', () => {
    const runner = new SceneQueryRunner({ datasource: { uid: 't', type: 'tempo' }, queries: [{ refId: 'A' }] });
    addWeekComparison(runner, undefined, 'requests');
    expect(runner.state.datasource).toEqual({ uid: 't', type: 'tempo' });
    expect(runner.state.queries).toHaveLength(1);
  });

  it('draws last week dashed and unstacked', () => {
    const b = new FieldConfigOverridesBuilder<TimeSeriesFieldConfig>();
    const overrides = withComparisonStyle(b).build();
    const lastWeek = overrides.find((o) => o.matcher.options === 'Requests last week')!;
    const props = Object.fromEntries(lastWeek.properties.map((p) => [p.id, p.value]));
    expect(props['custom.lineStyle']).toEqual({ fill: 'dash', dash: [6, 4] });
    expect(props['custom.stacking']).toEqual({ mode: 'none', group: 'A' });
    expect(props['custom.drawStyle']).toBe('line');
    const now = overrides.find((o) => o.matcher.options === 'p95, span metrics')!;
    expect(Object.fromEntries(now.properties.map((p) => [p.id, p.value]))['custom.lineStyle']).toEqual({
      fill: 'solid',
    });
  });
});
