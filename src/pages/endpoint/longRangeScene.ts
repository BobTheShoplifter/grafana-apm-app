import { DataFrame, FieldType, dateTimeFormat } from '@grafana/data';
import {
  EmbeddedScene,
  PanelBuilders,
  SceneDataNode,
  SceneFlexItem,
  SceneFlexLayout,
  SceneTimeRange,
  VizPanel,
  behaviors,
} from '@grafana/scenes';
import { BarGaugeDisplayMode, DashboardCursorSync, StackingMode, VizOrientation } from '@grafana/schema';
import { ChartSeries, EndpointPeer, LastWeekTimeline, SpanMetricsTimeline } from '../../api/client';
import { LayeredDataNode } from './deployMarkers';
import {
  STATUS_CHART_NOTE,
  bars,
  fixedColor,
  paletteColor,
  percentileName,
  rollingShareFrames,
  shareWindowNote,
} from './endpointScene';
import { chartFrames, seriesFrame, timelineData } from './longRange';
import { statusCodeName } from './statusCodes';
import { COMPARISON_NAMES, withComparisonStyle } from './weekComparison';

/**
 * The summary, version and top-endpoint charts of a span-metric answer, drawn from the timeline
 * the overview returns with its numbers: no queries of their own, so a cold page load reads
 * every series once. The same charts as the TraceQL ones, per span-metric step.
 *
 * A page builds each scene once and then hands every new answer to its update function, which
 * puts the new frames into the scene's data nodes: a new time range does not unmount and
 * remount the charts, and while the next answer is on its way the charts keep the previous one
 * with Grafana's loading bar (`loading`).
 */

export interface LongRangeSceneInput {
  timeline: SpanMetricsTimeline;
  service: string;
  from: string;
  to: string;
  /** What the requests are: "this endpoint" (default) or "the service". */
  subject?: string;
  /** Set when span metrics carry the status code (or the version) only from then (ms). */
  statusCodesFrom?: number;
  versionsFrom?: number;
  /**
   * The page is one endpoint's. Its call-time chart then shows the endpoint's own calls out, from
   * its traces (calls), not the whole service's span metrics.
   */
  endpointPage?: boolean;
  /** The endpoint's calls out, from its traces over from..to (ms): the page's trace window. */
  calls?: { peers: EndpointPeer[]; from?: number; to?: number };
  /** The same window a week earlier, for the dashed lines (summary only). */
  lastWeek?: LastWeekTimeline;
  /** A new window's answer is on its way: the panels show their loading bar over these frames. */
  loading?: boolean;
}

const MS = 0.001;

/** What one panel shows: its frames and, when they depend on the answer, its title and text. */
interface PanelContent {
  frames: DataFrame[];
  title?: string;
  description?: string;
}

/** A scene's panels' contents, by panel. */
type SceneContent = Record<string, PanelContent>;

/** The data node of each panel of a scene built here, by panel. */
const sceneNodes = new WeakMap<EmbeddedScene, Map<string, SceneDataNode>>();

/**
 * Builds a panel's data node and registers it under its name. LayeredDataNode, so the deploy
 * markers of the scene's data layers show on static frames too.
 */
function nodeFor(nodes: Map<string, SceneDataNode>, name: string, input: LongRangeSceneInput, c: PanelContent) {
  const node = new LayeredDataNode({ data: timelineData(input.timeline, c.frames, input.loading) });
  nodes.set(name, node);
  return node;
}

function scene(input: LongRangeSceneInput, body: SceneFlexLayout, nodes: Map<string, SceneDataNode>): EmbeddedScene {
  const s = new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from: input.from, to: input.to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body,
  });
  sceneNodes.set(s, nodes);
  return s;
}

/**
 * Puts a new answer into a scene built here: every panel's frames (keeping the deploy markers
 * its data node has), titles and descriptions that changed, and once the answer is current the
 * scene's time range. Returns false for a scene not built here.
 */
function updateScene(s: EmbeddedScene, input: LongRangeSceneInput, content: SceneContent): boolean {
  const nodes = sceneNodes.get(s);
  if (!nodes) {
    return false;
  }
  for (const [name, c] of Object.entries(content)) {
    const node = nodes.get(name);
    if (!node) {
      continue;
    }
    node.setState({
      data: { ...timelineData(input.timeline, c.frames, input.loading), annotations: node.state.data.annotations },
    });
    const panel = node.parent;
    if (panel instanceof VizPanel) {
      const next: { title?: string; description?: string } = {};
      if (c.title !== undefined && c.title !== panel.state.title) {
        next.title = c.title;
      }
      if (c.description !== undefined && c.description !== panel.state.description) {
        next.description = c.description;
      }
      if (next.title !== undefined || next.description !== undefined) {
        panel.setState(next);
      }
    }
  }
  const range = s.state.$timeRange;
  if (!input.loading && range instanceof SceneTimeRange) {
    const value = new SceneTimeRange({ from: input.from, to: input.to }).state.value;
    range.setState({ from: input.from, to: input.to, value });
  }
  return true;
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

/**
 * The dashed "same time last week" lines on this week's buckets: every request and the failed
 * ones (per second), and p95 (seconds). Last week's buckets are matched to this week's by start
 * time, so an answer for another window draws nothing. Pure, for tests.
 */
export function lastWeekFrames(
  t: SpanMetricsTimeline,
  lw: LastWeekTimeline | undefined
): { requests: DataFrame[]; latency: DataFrame[] } {
  if (!lw || lw.failed || !(lw.coverage > 0)) {
    return { requests: [], latency: [] };
  }
  const at = new Map(lw.times.map((ts, i) => [ts, i]));
  const pick = (values: Array<number | null>, scale = 1) =>
    t.times.map((ts) => {
      const i = at.get(ts);
      const v = i === undefined ? null : values[i];
      return v === null || v === undefined ? null : v * scale;
    });
  const requests = pick(lw.requests);
  if (requests.every((v) => v === null)) {
    return { requests: [], latency: [] };
  }
  return {
    requests: [
      seriesFrame(t.times, COMPARISON_NAMES.requests, requests),
      seriesFrame(t.times, COMPARISON_NAMES.errors, pick(lw.errors)),
    ],
    latency: [seriesFrame(t.times, COMPARISON_NAMES.p95_last_week, pick(lw.p95, MS))],
  };
}

const LAST_WEEK_REQUESTS = ' Dashed lines: the same time a week earlier, from the same span metrics.';
const LAST_WEEK_LATENCY = ' Purple dashed line: p95 the same time a week earlier.';

function summaryContent(input: LongRangeSceneInput): SceneContent {
  const { timeline: t, service, subject = 'this endpoint', statusCodesFrom, endpointPage, calls } = input;
  const week = lastWeekFrames(t, input.lastWeek);
  const hasWeek = week.requests.length > 0;
  const stepMs = Math.max(0, ...t.seconds) * 1000;
  const covered = Boolean(calls?.from && calls?.to);
  const content: SceneContent = {
    requests: {
      frames: [
        seriesFrame(t.times, 'Requests', t.requests),
        seriesFrame(t.times, 'Errors', t.errors, { status: 'error' }),
        ...week.requests,
      ],
      description: `Every request to ${subject} per interval, counted from span metrics.${hasWeek ? LAST_WEEK_REQUESTS : ''}`,
    },
    byCode: {
      // The backend names the series (statusName in statuscodes.go); "" is no status code.
      frames: chartFrames(t.times, t.errorsByStatus, 1, (n) => n || statusCodeName('')),
      title: `Errors by status code${sinceNote(statusCodesFrom)}`,
      description: statusCodesFrom
        ? `${STATUS_CHART_NOTE} Span metrics carry the status code from ${dateTimeFormat(statusCodesFrom)} on, so this chart starts then.`
        : `${STATUS_CHART_NOTE} From span metrics.`,
    },
    latency: {
      frames: [...chartFrames(t.times, t.latency, MS, percentileName), ...week.latency],
      description: `p50 to p99 of every request per interval, estimated from span metrics' latency buckets (they keep no maximum).${
        hasWeek ? LAST_WEEK_LATENCY : ''
      }`,
    },
  };
  if (endpointPage) {
    content.calls = {
      frames: covered ? endpointCallFrames(calls!.peers) : [],
      title: `Share of its time in calls out${covered ? sinceNote(calls!.from) : ''}`,
      description: covered
        ? `The share of this endpoint's request time spent in each call it makes, from its traces since ${dateTimeFormat(
            calls!.from!
          )}: the part of the window the traces still cover. Calls that run in parallel can add up to more than 100%. The calls-out table has the same numbers.`
        : "From the endpoint's traces, which do not cover this window.",
    };
  } else {
    content.share = {
      frames: callShareFrames(t),
      description: `How the time ${service} spends in calls out splits between what it calls: every client and producer span of the service, background jobs included, since span metrics cannot tell which calls happen inside requests. ${shareWindowNote(
        undefined,
        stepMs
      )}`,
    };
  }
  return content;
}

/** Requests and errors, errors by status code, latency percentiles, share of call time. */
export function buildLongSummaryScene(input: LongRangeSceneInput): EmbeddedScene {
  const c = summaryContent(input);
  const nodes = new Map<string, SceneDataNode>();
  const endpointPage = Boolean(input.endpointPage);
  return scene(
    input,
    new SceneFlexLayout({
      direction: 'column',
      children: [
        row([
          new SceneFlexItem({
            height: 230,
            body: bars()
              .setTitle('Requests and errors')
              .setDescription(c.requests.description!)
              .setData(nodeFor(nodes, 'requests', input, c.requests))
              .setUnit('reqps')
              .setOverrides((b) =>
                withComparisonStyle(
                  b
                    .matchFieldsWithName('Requests')
                    .overrideColor(fixedColor('blue'))
                    .matchFieldsWithName('Errors')
                    .overrideColor(fixedColor('red'))
                )
              )
              .build(),
          }),
          new SceneFlexItem({
            height: 230,
            body: bars()
              .setTitle(c.byCode.title!)
              .setDescription(c.byCode.description!)
              .setData(nodeFor(nodes, 'byCode', input, c.byCode))
              .setUnit('reqps')
              .setColor(paletteColor)
              .setNoValue(
                input.statusCodesFrom
                  ? 'No failed requests since span metrics carry the status code'
                  : 'No failed requests'
              )
              .build(),
          }),
        ]),
        row([
          new SceneFlexItem({
            height: 250,
            body: PanelBuilders.timeseries()
              .setTitle('Latency')
              .setDescription(c.latency.description!)
              .setData(nodeFor(nodes, 'latency', input, c.latency))
              .setUnit('s')
              .setCustomFieldConfig('fillOpacity', 0)
              .setOverrides((b) => withComparisonStyle(b))
              .build(),
          }),
          new SceneFlexItem({
            height: 250,
            body: endpointPage
              ? PanelBuilders.bargauge()
                  .setTitle(c.calls!.title!)
                  .setDescription(c.calls!.description!)
                  .setData(nodeFor(nodes, 'calls', input, c.calls!))
                  .setUnit('percent')
                  .setMin(0)
                  .setMax(100)
                  .setDecimals(1)
                  .setColor(fixedColor('blue'))
                  .setOption('orientation', VizOrientation.Horizontal)
                  .setOption('displayMode', BarGaugeDisplayMode.Basic)
                  .setOption('showUnfilled', true)
                  .setOption('reduceOptions', { values: false, calcs: ['lastNotNull'], fields: '' })
                  .setNoValue('No calls out in its traces')
                  .build()
              : PanelBuilders.timeseries()
                  .setTitle('Share of call time (incl. background jobs)')
                  .setDescription(c.share!.description!)
                  .setData(nodeFor(nodes, 'share', input, c.share!))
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
    }),
    nodes
  );
}

/** Puts a new answer into a scene buildLongSummaryScene built (false for any other scene). */
export function updateLongSummaryScene(s: EmbeddedScene, input: LongRangeSceneInput): boolean {
  return updateScene(s, input, summaryContent(input));
}

function versionContent({ timeline: t, versionsFrom }: LongRangeSceneInput): SceneContent {
  const since = sinceNote(versionsFrom);
  return {
    requests: {
      frames: chartFrames(t.times, t.versionRequests),
      title: `Requests by version${since}`,
      description: versionsFrom
        ? `From span metrics, which carry the version from ${dateTimeFormat(versionsFrom)} on.`
        : 'From span metrics.',
    },
    p95: { frames: chartFrames(t.times, t.versionP95, MS), title: `p95 latency by version${since}` },
    errors: { frames: chartFrames(t.times, t.versionErrors), title: `Errors by version${since}` },
  };
}

/** Requests, p95 latency and errors per deployed version. */
export function buildLongVersionScene(input: LongRangeSceneInput): EmbeddedScene {
  const c = versionContent(input);
  const nodes = new Map<string, SceneDataNode>();
  const item = (body: VizPanel) => new SceneFlexItem({ height: 220, body });
  return scene(
    input,
    row([
      item(
        bars()
          .setTitle(c.requests.title!)
          .setDescription(c.requests.description!)
          .setData(nodeFor(nodes, 'requests', input, c.requests))
          .setUnit('reqps')
          .setColor(paletteColor)
          .build()
      ),
      item(
        PanelBuilders.timeseries()
          .setTitle(c.p95.title!)
          .setData(nodeFor(nodes, 'p95', input, c.p95))
          .setUnit('s')
          .setColor(paletteColor)
          .build()
      ),
      item(
        bars()
          .setTitle(c.errors.title!)
          .setData(nodeFor(nodes, 'errors', input, c.errors))
          .setUnit('reqps')
          .setColor(paletteColor)
          .build()
      ),
    ]),
    nodes
  );
}

/** Puts a new answer into a scene buildLongVersionScene built (false for any other scene). */
export function updateLongVersionScene(s: EmbeddedScene, input: LongRangeSceneInput): boolean {
  return updateScene(s, input, versionContent(input));
}

function topContent({ timeline: t }: LongRangeSceneInput): SceneContent {
  const frames = (s: ChartSeries[] | undefined, scale = 1) => chartFrames(t.times, s ?? [], scale);
  return {
    requests: { frames: frames(t.topRequests) },
    p95: { frames: frames(t.topP95, MS) },
    errors: { frames: frames(t.topErrors) },
  };
}

/** Requests, p95 latency and errors of the endpoints the overview's table ranks first. */
export function buildLongTopEndpointsScene(input: LongRangeSceneInput): EmbeddedScene {
  const c = topContent(input);
  const nodes = new Map<string, SceneDataNode>();
  return scene(
    input,
    row([
      new SceneFlexItem({
        height: 220,
        body: bars()
          .setTitle('Requests (top 5)')
          .setData(nodeFor(nodes, 'requests', input, c.requests))
          .setUnit('reqps')
          .setColor(paletteColor)
          .build(),
      }),
      new SceneFlexItem({
        height: 220,
        body: PanelBuilders.timeseries()
          .setTitle('p95 latency (top 5 slowest)')
          .setData(nodeFor(nodes, 'p95', input, c.p95))
          .setUnit('s')
          .setColor(paletteColor)
          .build(),
      }),
      new SceneFlexItem({
        height: 220,
        body: bars()
          .setTitle('Errors (top 5)')
          .setData(nodeFor(nodes, 'errors', input, c.errors))
          .setUnit('reqps')
          .setColor(paletteColor)
          .build(),
      }),
    ]),
    nodes
  );
}

/** Puts a new answer into a scene buildLongTopEndpointsScene built (false for any other scene). */
export function updateLongTopEndpointsScene(s: EmbeddedScene, input: LongRangeSceneInput): boolean {
  return updateScene(s, input, topContent(input));
}
