import { DataFrame, FieldType, dateTimeFormat } from '@grafana/data';
import {
  EmbeddedScene,
  PanelBuilders,
  SceneDataNode,
  SceneFlexItem,
  SceneFlexLayout,
  SceneTimeRange,
  behaviors,
} from '@grafana/scenes';
import { BarGaugeDisplayMode, DashboardCursorSync, StackingMode, VizOrientation } from '@grafana/schema';
import { ChartSeries, EndpointPeer, SpanMetricsTimeline } from '../../api/client';
import { bars, fixedColor, paletteColor, percentileName, rollingShareFrames, shareWindowNote } from './endpointScene';
import { chartFrames, seriesFrame, timelineData } from './longRange';

/**
 * The summary, version and top-endpoint charts of a long window, drawn from the timeline the
 * overview returns with its numbers (span metrics): no queries of their own, so a cold page
 * load reads every series once. The same charts as the TraceQL ones, per span-metric step.
 */

export interface LongRangeSceneInput {
  timeline: SpanMetricsTimeline;
  service: string;
  from: string;
  to: string;
  /** What the requests are: "this endpoint" (default) or "the service". */
  subject?: string;
  /** Set when span metrics carry the HTTP status code (or the version) only from then (ms). */
  statusCodesFrom?: number;
  versionsFrom?: number;
  /**
   * The page is one endpoint's. Its call-time chart then shows the endpoint's own calls out, from
   * its traces (calls), not the whole service's span metrics.
   */
  endpointPage?: boolean;
  /** The endpoint's calls out, from its traces over from..to (ms): the page's trace window. */
  calls?: { peers: EndpointPeer[]; from?: number; to?: number };
}

const MS = 0.001;

function data(t: SpanMetricsTimeline, frames: DataFrame[]) {
  return new SceneDataNode({ data: timelineData(t, frames) });
}

function scene(from: string, to: string, body: SceneFlexLayout): EmbeddedScene {
  return new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from, to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body,
  });
}

const row = (children: SceneFlexItem[]) => new SceneFlexLayout({ direction: 'row', children });

/** " (since 7 Dec 23:00)" when a label covers only part of the window. */
export function sinceNote(ms?: number): string {
  return ms ? ` (since ${dateTimeFormat(ms, { format: 'D MMM HH:mm' })})` : '';
}

/**
 * Each peer's rolling share of all the time the service spends in calls out (no "self": span
 * metrics cannot tell calls inside requests from a background job's). Pure, for tests.
 */
export function callShareFrames(t: SpanMetricsTimeline): DataFrame[] {
  const groups = new Map<string, Map<number, number>>();
  for (const s of t.callTime) {
    const g = new Map<number, number>();
    s.values.forEach((v, i) => g.set(t.times[i], v ?? 0));
    groups.set(s.name, g);
  }
  const stepMs = Math.max(0, ...t.seconds) * 1000;
  return rollingShareFrames(t.times, null, groups, stepMs);
}

/** At most this many calls out in the endpoint's call-time chart. */
const CALL_BARS = 10;

/**
 * An endpoint's calls out as bars: each one's share of the endpoint's request time over the
 * trace window, largest first, at most CALL_BARS. One single-value field per call, so the bar
 * gauge labels each with its name. Pure, for tests.
 */
export function endpointCallFrames(peers: EndpointPeer[]): DataFrame[] {
  const top = peers
    .filter((p) => p.timeShare > 0)
    .sort((a, b) => b.timeShare - a.timeShare || a.name.localeCompare(b.name))
    .slice(0, CALL_BARS);
  if (top.length === 0) {
    return [];
  }
  return [
    {
      name: 'calls',
      refId: 'calls',
      length: 1,
      fields: top.map((p) => ({
        name: p.name,
        type: FieldType.number,
        config: { displayName: p.name },
        values: [p.timeShare * 100],
      })),
    },
  ];
}

/** Requests and errors, errors by status code, latency percentiles, share of call time. */
export function buildLongSummaryScene({
  timeline: t,
  service,
  from,
  to,
  subject = 'this endpoint',
  statusCodesFrom,
  endpointPage,
  calls,
}: LongRangeSceneInput): EmbeddedScene {
  const requests = data(t, [
    seriesFrame(t.times, 'Requests', t.requests),
    seriesFrame(t.times, 'Errors', t.errors, { status: 'error' }),
  ]);
  const byCode = data(
    t,
    chartFrames(t.times, t.errorsByStatus, 1, (n) => n || 'no status code')
  );
  const latency = data(t, chartFrames(t.times, t.latency, MS, percentileName));
  const stepMs = Math.max(0, ...t.seconds) * 1000;
  const shareData = data(t, callShareFrames(t));
  return scene(
    from,
    to,
    new SceneFlexLayout({
      direction: 'column',
      children: [
        row([
          new SceneFlexItem({
            height: 230,
            body: bars()
              .setTitle('Requests and errors')
              .setDescription(`Every request to ${subject} per interval, counted from span metrics.`)
              .setData(requests)
              .setUnit('reqps')
              .setOverrides((b) =>
                b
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
              .setTitle(`Errors by status code${sinceNote(statusCodesFrom)}`)
              .setDescription(
                statusCodesFrom
                  ? `Span metrics carry the HTTP status code from ${dateTimeFormat(statusCodesFrom)} on, so this chart starts then.`
                  : 'Failed requests per second by HTTP status code, from span metrics.'
              )
              .setData(byCode)
              .setUnit('reqps')
              .setColor(paletteColor)
              .setNoValue(
                statusCodesFrom ? 'No failed requests since span metrics carry the status code' : 'No failed requests'
              )
              .build(),
          }),
        ]),
        row([
          new SceneFlexItem({
            height: 250,
            body: PanelBuilders.timeseries()
              .setTitle('Latency')
              .setDescription(
                "p50 to p99 of every request per interval, estimated from span metrics' latency buckets (they keep no maximum)."
              )
              .setData(latency)
              .setUnit('s')
              .setCustomFieldConfig('fillOpacity', 0)
              .build(),
          }),
          new SceneFlexItem({
            height: 250,
            body: endpointPage
              ? endpointCallsPanel(t, calls)
              : PanelBuilders.timeseries()
                  .setTitle('Share of call time (incl. background jobs)')
                  .setDescription(
                    `How the time ${service} spends in calls out splits between what it calls: every client and producer span of the service, background jobs included, since span metrics cannot tell which calls happen inside requests. ${shareWindowNote(undefined, stepMs)}`
                  )
                  .setData(shareData)
                  .setUnit('percent')
                  .setMin(0)
                  .setMax(100)
                  .setCustomFieldConfig('fillOpacity', 70)
                  .setCustomFieldConfig('lineWidth', 0)
                  .setCustomFieldConfig('stacking', { mode: StackingMode.Normal, group: 'A' })
                  .setNoValue('No calls out in span metrics')
                  .build(),
          }),
        ]),
      ],
    })
  );
}

/**
 * The endpoint's own calls out over the trace window. Span metrics cannot tell which calls
 * happen inside an endpoint's requests, so a long window's call time comes from the traces it
 * still covers (its end), like the calls-out table.
 */
function endpointCallsPanel(t: SpanMetricsTimeline, calls: LongRangeSceneInput['calls']) {
  const covered = Boolean(calls?.from && calls?.to);
  return PanelBuilders.bargauge()
    .setTitle(`Share of its time in calls out${covered ? sinceNote(calls!.from) : ''}`)
    .setDescription(
      covered
        ? `The share of this endpoint's request time spent in each call it makes, from its traces since ${dateTimeFormat(
            calls!.from!
          )}: the part of the window the traces still cover. Calls that run in parallel can add up to more than 100%. The calls-out table has the same numbers.`
        : "From the endpoint's traces, which do not cover this window."
    )
    .setData(data(t, covered ? endpointCallFrames(calls!.peers) : []))
    .setUnit('percent')
    .setMin(0)
    .setMax(100)
    .setDecimals(1)
    .setColor(fixedColor('blue'))
    .setOption('orientation', VizOrientation.Horizontal)
    .setOption('displayMode', BarGaugeDisplayMode.Basic)
    .setOption('showUnfilled', true)
    .setOption('reduceOptions', { values: false, calcs: ['lastNotNull'], fields: '' })
    .setNoValue(covered ? 'No calls out in its traces' : 'No traces cover this window')
    .build();
}

/** Requests, p95 latency and errors per deployed version. */
export function buildLongVersionScene({ timeline: t, from, to, versionsFrom }: LongRangeSceneInput): EmbeddedScene {
  const since = sinceNote(versionsFrom);
  const item = (body: ReturnType<ReturnType<typeof bars>['build']>) => new SceneFlexItem({ height: 220, body });
  return scene(
    from,
    to,
    row([
      item(
        bars()
          .setTitle(`Requests by version${since}`)
          .setDescription(
            versionsFrom
              ? `From span metrics, which carry the version from ${dateTimeFormat(versionsFrom)} on.`
              : 'From span metrics.'
          )
          .setData(data(t, chartFrames(t.times, t.versionRequests)))
          .setUnit('reqps')
          .setColor(paletteColor)
          .build()
      ),
      item(
        PanelBuilders.timeseries()
          .setTitle(`p95 latency by version${since}`)
          .setData(data(t, chartFrames(t.times, t.versionP95, MS)))
          .setUnit('s')
          .setColor(paletteColor)
          .build()
      ),
      item(
        bars()
          .setTitle(`Errors by version${since}`)
          .setData(data(t, chartFrames(t.times, t.versionErrors)))
          .setUnit('reqps')
          .setColor(paletteColor)
          .build()
      ),
    ])
  );
}

/** Requests, p95 latency and errors of the endpoints the overview's table ranks first. */
export function buildLongTopEndpointsScene({ timeline: t, from, to }: LongRangeSceneInput): EmbeddedScene {
  const frames = (s: ChartSeries[] | undefined, scale = 1) => chartFrames(t.times, s ?? [], scale);
  return scene(
    from,
    to,
    row([
      new SceneFlexItem({
        height: 220,
        body: bars()
          .setTitle('Requests (top 5)')
          .setData(data(t, frames(t.topRequests)))
          .setUnit('reqps')
          .setColor(paletteColor)
          .build(),
      }),
      new SceneFlexItem({
        height: 220,
        body: PanelBuilders.timeseries()
          .setTitle('p95 latency (top 5 slowest)')
          .setData(data(t, frames(t.topP95, MS)))
          .setUnit('s')
          .setColor(paletteColor)
          .build(),
      }),
      new SceneFlexItem({
        height: 220,
        body: bars()
          .setTitle('Errors (top 5)')
          .setData(data(t, frames(t.topErrors)))
          .setUnit('reqps')
          .setColor(paletteColor)
          .build(),
      }),
    ])
  );
}
