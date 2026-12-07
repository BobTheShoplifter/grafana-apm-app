import { useMemo } from 'react';
import { FieldColorModeId, Labels } from '@grafana/data';
import { FieldConfigOverridesBuilder, SceneDataQuery, SceneQueryRunner } from '@grafana/scenes';
import { GraphDrawStyle, StackingMode, VisibilityMode } from '@grafana/schema';
import { FieldConfig as TimeSeriesFieldConfig } from '@grafana/schema/dist/esm/raw/composable/timeseries/panelcfg/x/TimeSeriesPanelCfg_types.gen';
import { EndpointKind } from '../../api/client';
import { otel } from '../../otelconfig';
import { useCapabilities } from '../../utils/capabilities';
import { usePluginDatasources, usePluginLabelOverrides } from '../../utils/datasources';
import { sanitizeLabelValue } from '../../utils/sanitize';

/**
 * "Same time last week" on the summary charts. Tempo's TraceQL metrics reach back at most 7
 * days, so the week-old line comes from span metrics (`offset 7d`). Span metrics count the same
 * requests as the TraceQL bars within a few percent, so the request and error lines go straight
 * onto those charts. Their percentiles are estimates from coarser buckets and can sit 5-30%
 * away from Tempo's, so the latency chart compares span metrics with span metrics: p95 now and
 * p95 a week earlier, both from the same buckets.
 */

/** The label the comparison queries put on their series. */
export const COMPARE_LABEL = 'apm_compare';

export const COMPARISON_NAMES: Record<string, string> = {
  requests: 'Requests last week',
  errors: 'Errors last week',
  p95: 'p95, span metrics',
  p95_last_week: 'p95 last week, span metrics',
};

/** Added to the descriptions of the charts that carry the comparison. */
export const REQUESTS_COMPARISON_NOTE =
  ' Dashed lines: the same time a week earlier, from span metrics (which count the same requests within a few percent).';
export const LATENCY_COMPARISON_NOTE =
  ' Purple lines: p95 from span metrics, now and a week earlier (dashed). Compare those two with each other: span metrics percentiles are estimates from coarser buckets.';

export interface WeekComparison {
  metricsUid: string;
  /** Requests and errors per second a week earlier (series "requests" and "errors"). */
  requests: string;
  /** p95 in seconds from span metrics, now ("p95") and a week earlier ("p95_last_week"). */
  latency: string;
  /** Only the week-earlier p95, for a latency chart that is span metrics itself. */
  latencyLastWeek: string;
}

export interface WeekComparisonInput {
  namespace: string;
  service: string;
  /** The endpoint's span name; empty for every request of the service. */
  name?: string;
  kind?: EndpointKind;
  environment?: string;
  callsMetric: string;
  durationMetric: string;
  /** 'ms' or 's'. */
  durationUnit?: string;
  serviceNameLabel?: string;
  serviceNamespaceLabel?: string;
  deploymentEnvLabel?: string;
}

/**
 * The span-metrics matcher for the requests a page shows (no braces): the service's server and
 * consumer spans, or one endpoint's; with spanKinds, the service's spans of those kinds (its
 * calls out: client and producer). Null when the service name cannot go into PromQL safely.
 */
export function spanMetricsMatcher(input: WeekComparisonInput, spanKinds?: string[]): string | null {
  const service = sanitizeLabelValue(input.service);
  if (!service) {
    return null;
  }
  const l = otel.labels;
  const parts = [`${input.serviceNameLabel || l.serviceName}="${service}"`];
  if (input.namespace) {
    const ns = sanitizeLabelValue(input.namespace);
    if (!ns) {
      return null;
    }
    parts.push(`${input.serviceNamespaceLabel || l.serviceNamespace}="${ns}"`);
  }
  if (spanKinds) {
    parts.push(`${l.spanKind}=~"${spanKinds.join('|')}"`);
  } else if (input.name) {
    const kind = input.kind === 'consumer' ? otel.spanKinds.consumer : otel.spanKinds.server;
    // JSON string escaping is valid PromQL string escaping.
    parts.push(`${l.spanName}=${JSON.stringify(input.name)}`, `${l.spanKind}="${kind}"`);
  } else {
    parts.push(`${l.spanKind}=~"${otel.spanKinds.server}|${otel.spanKinds.consumer}"`);
  }
  const envs = (input.environment ?? '')
    .split(',')
    .map((e) => sanitizeLabelValue(e.trim()))
    .filter(Boolean);
  if (envs.length > 0) {
    const label = input.deploymentEnvLabel || l.deploymentEnv;
    parts.push(envs.length === 1 ? `${label}="${envs[0]}"` : `${label}=~"${envs.join('|')}"`);
  }
  return parts.join(', ');
}

function tagged(expr: string, name: string): string {
  return `label_replace(${expr}, "${COMPARE_LABEL}", "${name}", "", "")`;
}

/** The two comparison queries; pure, for tests. Null when the page's requests cannot be matched. */
export function weekComparisonQueries(
  input: WeekComparisonInput
): { requests: string; latency: string; latencyLastWeek: string } | null {
  const m = spanMetricsMatcher(input);
  if (!m || !input.callsMetric || !input.durationMetric) {
    return null;
  }
  const errors = `${m}, ${otel.labels.statusCode}="${otel.statusCodes.error}"`;
  const calls = (matcher: string) => `sum(rate(${input.callsMetric}{${matcher}}[$__rate_interval] offset 7d))`;
  const perSecond = input.durationUnit === 'ms' ? ' / 1000' : '';
  const p95 = (offset: string) =>
    `histogram_quantile(0.95, sum by (${otel.labels.le}) (rate(${input.durationMetric}{${m}}[$__rate_interval]${offset})))${perSecond}`;
  return {
    requests: `${tagged(calls(m), 'requests')} or ${tagged(calls(errors), 'errors')}`,
    latency: `${tagged(p95(''), 'p95')} or ${tagged(p95(' offset 7d'), 'p95_last_week')}`,
    latencyLastWeek: tagged(p95(' offset 7d'), 'p95_last_week'),
  };
}

/** A comparison series' display name, or undefined for the chart's own series. */
export function comparisonName(labels: Labels | undefined): string | undefined {
  const v = labels?.[COMPARE_LABEL];
  return v ? (COMPARISON_NAMES[v] ?? v) : undefined;
}

const MIXED_DATASOURCE = { type: 'mixed', uid: '-- Mixed --' };

/**
 * Adds the comparison query to a summary chart's (not yet active) query runner: the runner
 * becomes a mixed one, each Tempo query keeping the runner's datasource.
 */
export function addWeekComparison(
  runner: SceneQueryRunner,
  comparison: WeekComparison | undefined,
  which: 'requests' | 'latency' | 'latencyLastWeek'
): SceneQueryRunner {
  if (!comparison) {
    return runner;
  }
  const own = runner.state.datasource;
  const week: SceneDataQuery = {
    refId: 'WEEK',
    datasource: { uid: comparison.metricsUid, type: 'prometheus' },
    expr: comparison[which],
    range: true,
    instant: false,
  };
  runner.setState({
    datasource: MIXED_DATASOURCE,
    queries: [...runner.state.queries.map((q) => ({ ...q, datasource: q.datasource ?? own })), week],
  });
  return runner;
}

/** Styles the comparison series: lines (also on a bar chart), not stacked, dashed for last week. */
export function withComparisonStyle(
  b: FieldConfigOverridesBuilder<TimeSeriesFieldConfig>
): FieldConfigOverridesBuilder<TimeSeriesFieldConfig> {
  const line = (name: string, color: string, dashed: boolean) =>
    b
      .matchFieldsWithName(name)
      .overrideColor({ mode: FieldColorModeId.Fixed, fixedColor: color })
      .overrideCustomFieldConfig('drawStyle', GraphDrawStyle.Line)
      .overrideCustomFieldConfig('lineWidth', dashed ? 2 : 1)
      .overrideCustomFieldConfig('fillOpacity', 0)
      .overrideCustomFieldConfig('showPoints', VisibilityMode.Never)
      .overrideCustomFieldConfig('stacking', { mode: StackingMode.None, group: 'A' })
      .overrideCustomFieldConfig('lineStyle', dashed ? { fill: 'dash', dash: [6, 4] } : { fill: 'solid' });
  line(COMPARISON_NAMES.requests, 'blue', true);
  line(COMPARISON_NAMES.errors, 'red', true);
  line(COMPARISON_NAMES.p95, 'purple', false);
  line(COMPARISON_NAMES.p95_last_week, 'purple', true);
  return b;
}

/**
 * The comparison for a page, once capabilities are known (`ready`): undefined when there are no
 * span metrics or no metrics datasource.
 */
export function useWeekComparison(opts: {
  namespace: string;
  service: string;
  environment?: string;
  name?: string;
  kind?: EndpointKind;
}): { ready: boolean; comparison?: WeekComparison } {
  const { caps, loading } = useCapabilities();
  const { metricsUid } = usePluginDatasources(opts.environment || undefined);
  const labels = usePluginLabelOverrides();
  const { namespace, service, environment, name, kind } = opts;
  const sm = caps?.spanMetrics;
  return useMemo(() => {
    if (loading) {
      return { ready: false };
    }
    if (!sm?.detected || !sm.callsMetric || !sm.durationMetric || !metricsUid) {
      return { ready: true };
    }
    const q = weekComparisonQueries({
      namespace,
      service,
      name,
      kind,
      environment,
      callsMetric: sm.callsMetric,
      durationMetric: sm.durationMetric,
      durationUnit: sm.durationUnit,
      serviceNameLabel: labels.serviceNameLabel,
      serviceNamespaceLabel: labels.serviceNamespaceLabel,
      deploymentEnvLabel: labels.deploymentEnvLabel,
    });
    return q ? { ready: true, comparison: { metricsUid, ...q } } : { ready: true };
  }, [loading, sm, metricsUid, labels, namespace, service, environment, name, kind]);
}
