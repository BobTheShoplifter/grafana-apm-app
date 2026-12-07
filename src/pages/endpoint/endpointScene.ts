import { DataFrame, Field, FieldColorModeId, FieldType, Labels } from '@grafana/data';
import {
  CustomTransformOperator,
  EmbeddedScene,
  PanelBuilders,
  SceneDataProvider,
  SceneDataTransformer,
  SceneFlexItem,
  SceneFlexLayout,
  SceneQueryRunner,
  SceneTimeRange,
  behaviors,
} from '@grafana/scenes';
import { DashboardCursorSync, GraphDrawStyle, StackingMode } from '@grafana/schema';
import { map } from 'rxjs';
import { traceDrawerData } from '../../components/TraceDrawer/traceDrawerData';
import { EndpointKind } from '../../api/client';
import {
  LATENCY_COMPARISON_NOTE,
  REQUESTS_COMPARISON_NOTE,
  WeekComparison,
  addWeekComparison,
  comparisonName,
  withComparisonStyle,
} from './weekComparison';

/**
 * The endpoint page's charts. Every one is a TraceQL metrics query on the traces datasource,
 * so it counts every span in the window (not a sample): requests and errors, latency
 * percentiles, the share of time spent in each downstream call, and the same per deployed
 * version. The backend (endpointdetail.go) builds the same selectors for the tables.
 */

/** TraceQL string literal. */
export function traceQLString(s: string): string {
  return `"${s.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\n/g, '\\n')}"`;
}

export interface EndpointSelectors {
  /** Any span of the service (no braces). */
  svc: string;
  /** The endpoint's own spans (no braces). */
  ep: string;
}

export function endpointSelectors(
  namespace: string,
  service: string,
  name: string,
  kind: EndpointKind
): EndpointSelectors {
  let svc = `resource.service.name=${traceQLString(service)}`;
  if (namespace) {
    svc += ` && resource.service.namespace=${traceQLString(namespace)}`;
  }
  return { svc, ep: `${svc} && span:name=${traceQLString(name)} && span:kind=${kind}` };
}

/** Every request a service answers (its server and consumer spans), for the service overview. */
export function serviceSelectors(namespace: string, service: string): EndpointSelectors {
  const { svc } = endpointSelectors(namespace, service, '', 'server');
  return { svc, ep: `${svc} && (span:kind=server || span:kind=consumer)` };
}

/** The service's own calls out of a request. */
export function outboundSelector(sel: EndpointSelectors, extra = ''): string {
  return `{${sel.svc} && (span:kind=client || span:kind=producer)${extra ? ` && ${extra}` : ''}}`;
}

/** Label value as the Tempo datasource returns it: maybe quoted, "nil" when absent. */
export function labelValue(labels: Labels | undefined, key: string): string {
  const raw = labels?.[key] ?? '';
  const v = raw.length >= 2 && raw.startsWith('"') && raw.endsWith('"') ? raw.slice(1, -1) : raw;
  return v === 'nil' ? '' : v;
}

/** One downstream group's name, as the backend's peerIdentity names it. */
export function peerName(dbSystem: string, address: string, messaging: string): string {
  if (dbSystem) {
    return address ? `${dbSystem} · ${address}` : dbSystem;
  }
  if (messaging) {
    return address ? `${messaging} · ${address}` : messaging;
  }
  return address || 'unknown host';
}

function valueField(frame: DataFrame): Field | undefined {
  return frame.fields.find((f) => f.type === FieldType.number);
}

function timeField(frame: DataFrame): Field | undefined {
  return frame.fields.find((f) => f.type === FieldType.time);
}

/** Names each series from its labels. */
export function nameSeries(
  frames: DataFrame[],
  name: (labels: Labels | undefined, frame: DataFrame) => string
): DataFrame[] {
  return frames.map((frame) => ({
    ...frame,
    fields: frame.fields.map((f) =>
      f.type === FieldType.number ? { ...f, config: { ...f.config, displayName: name(f.labels, frame) } } : f
    ),
  }));
}

const named =
  (name: (labels: Labels | undefined, frame: DataFrame) => string): CustomTransformOperator =>
  () =>
  (source) =>
    source.pipe(map((frames) => nameSeries(frames, name)));

/** "0.95" → "p95". */
export function percentileName(p: string): string {
  const n = Number(p);
  if (!isFinite(n)) {
    return p || 'value';
  }
  return `p${Math.round(n * 1000) / 10}`.replace(/\.0$/, '');
}

function series(frame: DataFrame): Map<number, number> {
  const out = new Map<number, number>();
  const t = timeField(frame);
  const v = valueField(frame);
  if (!t || !v) {
    return out;
  }
  for (let i = 0; i < frame.length; i++) {
    const ts = Number(t.values[i]);
    const val = Number(v.values[i]);
    if (isFinite(ts) && isFinite(val)) {
      out.set(ts, (out.get(ts) ?? 0) + val);
    }
  }
  return out;
}

/** Labels the downstream-time query groups by; the total-time series carries none of them. */
const PEER_LABELS = ['span.db.system', 'span.server.address', 'span.messaging.system'];

/** Is this an error-rate series? The error queries group by status, the others do not. */
export function isErrorSeries(labels: Labels | undefined): boolean {
  return labelValue(labels, 'status') === 'error';
}

/** Latency series: a quantile carries its `p` label, the max series none. */
export function latencyName(labels: Labels | undefined): string {
  const p = labelValue(labels, 'p');
  return p ? percentileName(p) : 'max';
}

/**
 * Turns "total time in the endpoint" and "time in each downstream group" (the series that
 * carry the peer labels; the Tempo datasource does not keep refIds) into percentages per bucket: one series per downstream group plus the service's own time
 * ("self"), which is what is left. Calls made in parallel can add up to more than the
 * endpoint; then the groups are scaled to 100% and self is 0. Pure, for tests.
 */
export function timeShareFrames(frames: DataFrame[], selfName: string): DataFrame[] {
  const totals = new Map<number, number>();
  const groups = new Map<string, Map<number, number>>();
  for (const frame of frames) {
    const v = valueField(frame);
    if (!v) {
      continue;
    }
    if (!PEER_LABELS.some((k) => v.labels && k in v.labels)) {
      series(frame).forEach((val, ts) => totals.set(ts, (totals.get(ts) ?? 0) + val));
    } else {
      const name = peerName(
        labelValue(v.labels, 'span.db.system'),
        labelValue(v.labels, 'span.server.address'),
        labelValue(v.labels, 'span.messaging.system')
      );
      const g = groups.get(name) ?? new Map<number, number>();
      series(frame).forEach((val, ts) => g.set(ts, (g.get(ts) ?? 0) + val));
      groups.set(name, g);
    }
  }
  const times = Array.from(totals.keys()).sort((a, b) => a - b);
  const build = (name: string, values: number[]): DataFrame => ({
    name,
    refId: 'share',
    length: times.length,
    fields: [
      { name: 'Time', type: FieldType.time, config: {}, values: times },
      { name: 'Value', type: FieldType.number, config: { displayName: name, unit: 'percent' }, values },
    ],
  });
  const selfValues: number[] = [];
  const groupValues = new Map<string, number[]>();
  groups.forEach((_, name) => groupValues.set(name, []));
  for (const ts of times) {
    const total = totals.get(ts) ?? 0;
    let calls = 0;
    groups.forEach((g) => (calls += g.get(ts) ?? 0));
    const whole = Math.max(total, calls);
    selfValues.push(whole > 0 ? ((total - Math.min(calls, total)) / whole) * 100 : 0);
    groups.forEach((g, name) => groupValues.get(name)!.push(whole > 0 ? ((g.get(ts) ?? 0) / whole) * 100 : 0));
  }
  const out = [build(selfName, selfValues)];
  Array.from(groupValues.entries())
    .sort((a, b) => b[1].reduce((s, v) => s + v, 0) - a[1].reduce((s, v) => s + v, 0))
    .forEach(([name, values]) => out.push(build(name, values)));
  return out;
}

/**
 * Keeps the n series with the largest total (or mean, for latency) over the whole window.
 * TraceQL's topk picks per bucket, so the set drifts over time and a "top 5" chart shows
 * many more than 5 series. Pure, for tests.
 */
export function topSeries(frames: DataFrame[], n: number, by: 'sum' | 'mean' = 'sum'): DataFrame[] {
  const score = (frame: DataFrame) => {
    const values = Array.from(series(frame).values());
    const sum = values.reduce((s, v) => s + v, 0);
    return by === 'mean' ? (values.length ? sum / values.length : 0) : sum;
  };
  return frames
    .map((frame) => ({ frame, score: score(frame) }))
    .sort((a, b) => b.score - a.score)
    .slice(0, n)
    .map((x) => x.frame);
}

export const keepTop =
  (n: number, by: 'sum' | 'mean' = 'sum'): CustomTransformOperator =>
  () =>
  (source) =>
    source.pipe(map((frames) => topSeries(frames, n, by)));

const timeShare =
  (selfName: string): CustomTransformOperator =>
  () =>
  (source) =>
    source.pipe(map((frames) => timeShareFrames(frames, selfName)));

function tempoQuery(refId: string, query: string) {
  return { refId, queryType: 'traceql', query, metricsQueryType: 'range' };
}

function runner(
  tracesUid: string,
  queries: Array<ReturnType<typeof tempoQuery>>,
  maxDataPoints = 120
): SceneQueryRunner {
  return new SceneQueryRunner({
    datasource: { uid: tracesUid, type: 'tempo' },
    maxDataPoints,
    queries,
  });
}

function transformed($data: SceneDataProvider, operators: CustomTransformOperator[]): SceneDataProvider {
  return traceDrawerData(new SceneDataTransformer({ $data, transformations: operators }));
}

function bars() {
  return PanelBuilders.timeseries()
    .setCustomFieldConfig('drawStyle', GraphDrawStyle.Bars)
    .setCustomFieldConfig('fillOpacity', 85)
    .setCustomFieldConfig('lineWidth', 0)
    .setCustomFieldConfig('stacking', { mode: StackingMode.Normal, group: 'A' });
}

const fixedColor = (fixedColor: string) => ({ mode: FieldColorModeId.Fixed, fixedColor });
const paletteColor = { mode: FieldColorModeId.PaletteClassic };

export interface EndpointSceneInput {
  sel: EndpointSelectors;
  tracesUid: string;
  service: string;
  from: string;
  to: string;
  /** What the requests are: "this endpoint" (default) or "the service". */
  subject?: string;
  /** Lines for the same time a week earlier, from span metrics (weekComparison.ts). */
  comparison?: WeekComparison;
}

/** Requests and errors, errors by status code, latency percentiles, % of time spent. */
export function buildSummaryScene({
  sel,
  tracesUid,
  service,
  from,
  to,
  subject = 'this endpoint',
  comparison,
}: EndpointSceneInput): EmbeddedScene {
  const r = `{${sel.ep}}`;
  const rErr = `{${sel.ep} && status=error}`;

  const requests = runner(tracesUid, [
    tempoQuery('A', `{${sel.ep} && status!=error} | rate()`),
    tempoQuery('B', `${rErr} | rate() by (status)`),
  ]);
  addWeekComparison(requests, comparison, 'requests');
  const errorsByCode = runner(tracesUid, [tempoQuery('A', `${rErr} | rate() by (span.http.response.status_code)`)]);
  const latency = runner(tracesUid, [
    tempoQuery('A', `${r} | quantile_over_time(span:duration, .5, .75, .9, .95, .99)`),
    tempoQuery('B', `${r} | max_over_time(span:duration)`),
  ]);
  addWeekComparison(latency, comparison, 'latency');
  const share = runner(
    tracesUid,
    [
      tempoQuery('A', `${r} | sum_over_time(span:duration)`),
      tempoQuery(
        'B',
        `${r} >> ${outboundSelector(sel)} | sum_over_time(span:duration) by (span.db.system, span.server.address, span.messaging.system)`
      ),
    ],
    60
  );

  const row = (children: SceneFlexItem[]) => new SceneFlexLayout({ direction: 'row', children });

  return new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from, to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body: new SceneFlexLayout({
      direction: 'column',
      children: [
        row([
          new SceneFlexItem({
            height: 230,
            body: bars()
              .setTitle('Requests and errors')
              .setDescription(
                `Every request to ${subject}, counted from all spans in the window.${comparison ? REQUESTS_COMPARISON_NOTE : ''}`
              )
              .setData(
                transformed(requests, [named((l) => comparisonName(l) ?? (isErrorSeries(l) ? 'Errors' : 'Requests'))])
              )
              .setUnit('reqps')
              .setOverrides((b) =>
                withComparisonStyle(b)
                  .matchFieldsWithName('Requests')
                  .overrideColor(fixedColor('blue'))
                  .matchFieldsWithName('Errors')
                  .overrideColor(fixedColor('red'))
              )
              .build(),
          }),
          new SceneFlexItem({
            height: 230,
            body: bars()
              .setTitle('Errors by status code')
              .setData(
                transformed(errorsByCode, [
                  named((l) => labelValue(l, 'span.http.response.status_code') || 'no status code'),
                ])
              )
              .setUnit('reqps')
              .setColor(paletteColor)
              .build(),
          }),
        ]),
        row([
          new SceneFlexItem({
            height: 250,
            body: PanelBuilders.timeseries()
              .setTitle('Latency')
              .setDescription(
                `Percentiles of every request in each interval, and the slowest one (max).${comparison ? LATENCY_COMPARISON_NOTE : ''}`
              )
              .setData(transformed(latency, [named((l) => comparisonName(l) ?? latencyName(l))]))
              .setUnit('s')
              .setCustomFieldConfig('fillOpacity', 0)
              .setOverrides((b) =>
                withComparisonStyle(b)
                  .matchFieldsWithName('max')
                  .overrideCustomFieldConfig('lineStyle', { fill: 'dash', dash: [4, 4] })
              )
              .build(),
          }),
          new SceneFlexItem({
            height: 250,
            body: PanelBuilders.timeseries()
              .setTitle('% of time spent')
              .setDescription(
                `How each request's time splits between ${service} itself and the calls it makes (databases, caches, HTTP, queues).`
              )
              .setData(new SceneDataTransformer({ $data: share, transformations: [timeShare(service)] }))
              .setUnit('percent')
              .setMin(0)
              .setMax(100)
              .setCustomFieldConfig('fillOpacity', 70)
              .setCustomFieldConfig('lineWidth', 0)
              .setCustomFieldConfig('stacking', { mode: StackingMode.Normal, group: 'A' })
              .setOverrides((b) => b.matchFieldsWithName(service).overrideColor(fixedColor('blue')))
              .build(),
          }),
        ]),
      ],
    }),
  });
}

/** Requests, p95 latency and errors per deployed version (resource service.version). */
export function buildVersionScene({ sel, tracesUid, from, to }: EndpointSceneInput): EmbeddedScene {
  const r = `{${sel.ep}}`;
  const byVersion = (l: Labels | undefined) => labelValue(l, 'resource.service.version') || 'unknown';
  const requests = runner(tracesUid, [tempoQuery('A', `${r} | rate() by (resource.service.version)`)]);
  const p95 = runner(tracesUid, [
    tempoQuery('A', `${r} | quantile_over_time(span:duration, .95) by (resource.service.version)`),
  ]);
  const errors = runner(tracesUid, [
    tempoQuery('A', `{${sel.ep} && status=error} | rate() by (resource.service.version)`),
  ]);
  return new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from, to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body: new SceneFlexLayout({
      direction: 'row',
      children: [
        new SceneFlexItem({
          height: 220,
          body: bars()
            .setTitle('Requests by version')
            .setData(transformed(requests, [named(byVersion)]))
            .setUnit('reqps')
            .setColor(paletteColor)
            .build(),
        }),
        new SceneFlexItem({
          height: 220,
          body: PanelBuilders.timeseries()
            .setTitle('p95 latency by version')
            .setData(transformed(p95, [named(byVersion)]))
            .setUnit('s')
            .setColor(paletteColor)
            .build(),
        }),
        new SceneFlexItem({
          height: 220,
          body: bars()
            .setTitle('Errors by version')
            .setData(transformed(errors, [named(byVersion)]))
            .setUnit('reqps')
            .setColor(paletteColor)
            .build(),
        }),
      ],
    }),
  });
}

/** Requests, p95 latency and errors for the busiest endpoints of a service (top 5 each). */
export function buildTopEndpointsScene({ sel, tracesUid, from, to }: EndpointSceneInput): EmbeddedScene {
  const r = `{${sel.ep}}`;
  const by = 'by (span:name)';
  const byName = (l: Labels | undefined) => labelValue(l, 'name') || 'unknown';
  const requests = runner(tracesUid, [tempoQuery('A', `${r} | rate() ${by}`)]);
  const p95 = runner(tracesUid, [tempoQuery('A', `${r} | quantile_over_time(span:duration, .95) ${by}`)]);
  const errors = runner(tracesUid, [tempoQuery('A', `{${sel.ep} && status=error} | rate() ${by}`)]);
  return new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from, to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body: new SceneFlexLayout({
      direction: 'row',
      children: [
        new SceneFlexItem({
          height: 220,
          body: bars()
            .setTitle('Requests (top 5)')
            .setData(transformed(requests, [keepTop(5), named(byName)]))
            .setUnit('reqps')
            .setColor(paletteColor)
            .build(),
        }),
        new SceneFlexItem({
          height: 220,
          body: PanelBuilders.timeseries()
            .setTitle('p95 latency (top 5 slowest)')
            .setData(transformed(p95, [keepTop(5, 'mean'), named(byName)]))
            .setUnit('s')
            .setColor(paletteColor)
            .build(),
        }),
        new SceneFlexItem({
          height: 220,
          body: bars()
            .setTitle('Errors (top 5)')
            .setData(transformed(errors, [keepTop(5), named(byName)]))
            .setUnit('reqps')
            .setColor(paletteColor)
            .build(),
        }),
      ],
    }),
  });
}
