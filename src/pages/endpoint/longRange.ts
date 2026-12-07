import { useMemo } from 'react';
import { EndpointDetailResponse, EndpointKind, ServiceEndpointRow } from '../../api/client';
import { otel } from '../../otelconfig';
import { useCapabilities } from '../../utils/capabilities';
import { usePluginDatasources, usePluginLabelOverrides } from '../../utils/datasources';
import { spanMetricsMatcher } from './weekComparison';

/**
 * Long windows. TraceQL metrics read every raw span in the window: tens of seconds for a day
 * or more, and nothing past Tempo's trace retention. Over windows longer than LONG_RANGE_MS the
 * pages read span metrics instead (the counts and latency histograms Tempo's metrics-generator
 * writes from every span), from the metrics datasource: the backend for the tables
 * (pkg/plugin/longrange.go), these queries for the charts.
 */

/** Windows longer than this read span metrics (longRangeThreshold in the backend). */
export const LONG_RANGE_MS = 6 * 3600_000;

export function isLongRange(fromMs: number, toMs: number): boolean {
  return toMs - fromMs > LONG_RANGE_MS;
}

/** What the charts of a long window read: metric names and the matchers (no braces). */
export interface SpanMetricsCharts {
  metricsUid: string;
  calls: string;
  /** The latency histogram's buckets, and its sum (the time spent). */
  buckets: string;
  sums: string;
  /** ' / 1000' when the histogram is in milliseconds, else ''. */
  toSeconds: string;
  /** The page's requests: the service's server and consumer spans, or one endpoint's. */
  requests: string;
  /** Every request of the service: what the time share is relative to. */
  serviceRequests: string;
  /** The service's calls out: its client and producer spans. */
  callsOut: string;
  /** The page shows one endpoint: span metrics cannot tell which calls are inside its requests. */
  endpoint: boolean;
}

export interface PromChartQuery {
  refId: string;
  expr: string;
  range: true;
  instant: false;
}

function prom(refId: string, expr: string): PromChartQuery {
  return { refId, expr, range: true, instant: false };
}

function tag(expr: string, label: string, value: string): string {
  return `label_replace(${expr}, "${label}", "${value}", "", "")`;
}

/** The label the time share's per-peer series carry, so a peer with no labels is not the total. */
export const PEER_MARKER = 'apm_peer';

/** Span metrics' labels naming a downstream group. */
export const SPAN_METRIC_PEER_LABELS: [string, string, string] = [
  otel.labels.dbSystem,
  otel.labels.serverAddress,
  otel.labels.messagingSystem,
];

const PERCENTILES = ['0.5', '0.75', '0.9', '0.95', '0.99'];

/** RegExp-escaped, PromQL-quoted alternation of exact names. */
function namesRegex(names: string[]): string {
  return JSON.stringify(names.map((n) => n.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'));
}

/**
 * The summary charts' queries over span metrics, shaped like the TraceQL ones so the same
 * naming applies: errors tagged status="error", percentiles tagged with p, the time share's
 * total without peer labels. Pure, for tests.
 */
export function longRangeSummaryQueries(c: SpanMetricsCharts) {
  const status = otel.labels.statusCode;
  const err = `${status}="${otel.statusCodes.error}"`;
  const rate = (metric: string, matcher: string) => `rate(${metric}{${matcher}}[$__rate_interval])`;
  const peers = SPAN_METRIC_PEER_LABELS.join(', ');
  return {
    requests: [
      prom('A', `sum(${rate(c.calls, `${c.requests}, ${status}!="${otel.statusCodes.error}"`)})`),
      prom('B', tag(`sum(${rate(c.calls, `${c.requests}, ${err}`)})`, 'status', 'error')),
    ],
    errorsByCode: [prom('A', `sum by (${otel.labels.httpStatusCode}) (${rate(c.calls, `${c.requests}, ${err}`)})`)],
    latency: PERCENTILES.map((p, i) =>
      prom(
        String.fromCharCode(65 + i),
        tag(
          `histogram_quantile(${p}, sum by (${otel.labels.le}) (${rate(c.buckets, c.requests)}))${c.toSeconds}`,
          'p',
          p
        )
      )
    ),
    share: [
      prom('A', `sum(${rate(c.sums, c.serviceRequests)})`),
      prom('B', tag(`sum by (${peers}) (${rate(c.sums, c.callsOut)})`, PEER_MARKER, '1')),
    ],
  };
}

/** The version charts' queries over span metrics. Pure, for tests. */
export function longRangeVersionQueries(c: SpanMetricsCharts) {
  const v = otel.labels.serviceVersion;
  const rate = (metric: string, matcher: string) => `rate(${metric}{${matcher}}[$__rate_interval])`;
  return {
    requests: [prom('A', `sum by (${v}) (${rate(c.calls, c.requests)})`)],
    p95: [
      prom(
        'A',
        `histogram_quantile(0.95, sum by (${v}, ${otel.labels.le}) (${rate(c.buckets, c.requests)}))${c.toSeconds}`
      ),
    ],
    errors: [
      prom(
        'A',
        `sum by (${v}) (${rate(c.calls, `${c.requests}, ${otel.labels.statusCode}="${otel.statusCodes.error}"`)})`
      ),
    ],
  };
}

/**
 * The top-endpoints charts' queries over span metrics, for the endpoints the table already
 * ranked over the window (the busiest, the slowest, the most failing): one series each instead
 * of one per span name, which runs to thousands for some services. Pure, for tests.
 */
export function longRangeTopEndpointQueries(
  c: SpanMetricsCharts,
  top: { requests: string[]; slowest: string[]; errors: string[] }
) {
  const n = otel.labels.spanName;
  const rate = (metric: string, matcher: string) => `rate(${metric}{${matcher}}[$__rate_interval])`;
  const only = (names: string[]) => `${c.requests}, ${n}=~${namesRegex(names.length ? names : [''])}`;
  return {
    requests: [prom('A', `sum by (${n}) (${rate(c.calls, only(top.requests))})`)],
    p95: [
      prom(
        'A',
        `histogram_quantile(0.95, sum by (${n}, ${otel.labels.le}) (${rate(c.buckets, only(top.slowest))}))${c.toSeconds}`
      ),
    ],
    errors: [
      prom(
        'A',
        `sum by (${n}) (${rate(c.calls, `${only(top.errors)}, ${otel.labels.statusCode}="${otel.statusCodes.error}"`)})`
      ),
    ],
  };
}

/** The endpoints the top-endpoints charts show over a long window: the table's top 5 of each. */
export function topEndpointNames(rows: ServiceEndpointRow[], n = 5) {
  const top = (score: (r: ServiceEndpointRow) => number) =>
    rows
      .filter((r) => score(r) > 0)
      .sort((a, b) => score(b) - score(a))
      .slice(0, n)
      .map((r) => r.name);
  return { requests: top((r) => r.requests), slowest: top((r) => r.p95Ms), errors: top((r) => r.errors) };
}

/**
 * The span metrics for a page's charts, once capabilities are known (`ready`): undefined when
 * there are no span metrics or no metrics datasource (the charts then stay on TraceQL).
 */
export function useSpanMetricsCharts(opts: {
  namespace: string;
  service: string;
  environment?: string;
  name?: string;
  kind?: EndpointKind;
}): { ready: boolean; charts?: SpanMetricsCharts } {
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
    const base = {
      namespace,
      service,
      environment,
      callsMetric: sm.callsMetric,
      durationMetric: sm.durationMetric,
      serviceNameLabel: labels.serviceNameLabel,
      serviceNamespaceLabel: labels.serviceNamespaceLabel,
      deploymentEnvLabel: labels.deploymentEnvLabel,
    };
    const requests = spanMetricsMatcher({ ...base, name, kind });
    const serviceRequests = spanMetricsMatcher(base);
    const callsOut = spanMetricsMatcher(base, [otel.spanKinds.client, otel.spanKinds.producer]);
    if (!requests || !serviceRequests || !callsOut) {
      return { ready: true };
    }
    return {
      ready: true,
      charts: {
        metricsUid,
        calls: sm.callsMetric,
        buckets: sm.durationMetric,
        sums: sm.durationMetric.replace(/_bucket$/, '_sum'),
        toSeconds: sm.durationUnit === 'ms' ? ' / 1000' : '',
        requests,
        serviceRequests,
        callsOut,
        endpoint: !!name,
      },
    };
  }, [loading, sm, metricsUid, labels, namespace, service, environment, name, kind]);
}

const SECTION_NAMES: Record<string, string> = {
  callers: 'callers',
  'calls out': 'calls out',
  'error groups': 'error details',
  'span summary': 'span summary',
};

function joinWords(words: string[]): string {
  if (words.length <= 1) {
    return words.join('');
  }
  return `${words.slice(0, -1).join(', ')} and ${words[words.length - 1]}`;
}

function hours(ms: number): string {
  const h = ms / 3600_000;
  return h >= 1 ? `${Math.round(h)} h` : `${Math.max(1, Math.round(ms / 60_000))} min`;
}

/**
 * The one line a page shows when its numbers come from span metrics: their resolution, and
 * which parts still come from the traces and over how much of the window. Null for TraceQL
 * answers. Pure, for tests.
 */
export function spanMetricsNote(d: EndpointDetailResponse | null | undefined, fromMs: number): string | null {
  if (!d || d.source !== 'spanmetrics') {
    return null;
  }
  const step = (d.metricsStepMs ?? 0) >= 86400_000 ? 'daily' : 'hourly';
  let note = `From span metrics (every request, ${step} totals).`;
  const parts = joinWords([...(d.traceSections ?? []).map((s) => SECTION_NAMES[s] ?? s), 'traces']);
  const label = parts.charAt(0).toUpperCase() + parts.slice(1);
  if (!d.traceFrom || !d.traceTo) {
    note += ` ${label}: none, traces are not kept this far back.`;
  } else if (d.traceFrom > fromMs + 60_000) {
    note += ` ${label}: last ${hours(d.traceTo - d.traceFrom)}.`;
  }
  return note;
}
