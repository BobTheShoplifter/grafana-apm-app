import { DataFrame, LoadingState, PanelData, dateTime } from '@grafana/data';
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
import { DashboardCursorSync, GraphDrawStyle, VisibilityMode } from '@grafana/schema';
import { QueueTimeline } from '../../api/queues';
import { seriesFrame } from '../endpoint/longRange';
import { percentileName } from '../endpoint/endpointScene';

/**
 * A queue page's charts, drawn from the timeline its answer carries (no queries of their own):
 * published against processed messages, the broker's backlog and consumers, the time in queue
 * from sampled traces and the consumers' processing time. Built once per queue, then each new
 * answer goes into the panels' data nodes, so a new time range does not remount the charts.
 */

export interface QueueSceneInput {
  timeline: QueueTimeline;
  from: string;
  to: string;
  /** A new window's answer is on its way: the panels keep these frames with a loading bar. */
  loading?: boolean;
  /** What the sampled traces covered, for the time-in-queue panel's description. */
  sampleNote?: string;
}

export type QueuePanel = 'rates' | 'backlog' | 'consumers' | 'timeInQueue' | 'processing';

const has = (values: Array<number | null>) => values.some((v) => v !== null && v !== undefined);

/** Each panel's frames. Pure, for tests. */
export function queueChartFrames(t: QueueTimeline): Record<QueuePanel, DataFrame[]> {
  const rates: DataFrame[] = [];
  if (has(t.publish)) {
    rates.push(seriesFrame(t.times, 'Published', t.publish));
  }
  if (t.process.some((v) => v > 0) || !has(t.publish)) {
    rates.push(seriesFrame(t.times, 'Processed', t.process));
  }
  if (t.processErrors.some((v) => v > 0)) {
    rates.push(seriesFrame(t.times, 'Failed', t.processErrors));
  }
  const backlog: DataFrame[] = [];
  if (has(t.ready)) {
    backlog.push(seriesFrame(t.times, 'Ready', t.ready));
  }
  if (has(t.unacked)) {
    backlog.push(seriesFrame(t.times, 'Unacknowledged', t.unacked));
  }
  const percentiles = (series: QueueTimeline['latency']) =>
    series.map((s) => seriesFrame(t.times, percentileName(s.name), s.values));
  return {
    rates,
    backlog,
    consumers: has(t.consumers) ? [seriesFrame(t.times, 'Consumers', t.consumers)] : [],
    timeInQueue: percentiles(t.timeInQueue),
    processing: percentiles(t.latency),
  };
}

function panelData(t: QueueTimeline, series: DataFrame[], loading = false): PanelData {
  const from = t.times[0] ?? 0;
  const last = t.times.length - 1;
  const to = last >= 0 ? t.times[last] + (t.seconds[last] ?? 0) * 1000 : from;
  return {
    series,
    state: loading ? LoadingState.Loading : LoadingState.Done,
    timeRange: { from: dateTime(from), to: dateTime(to), raw: { from: dateTime(from), to: dateTime(to) } },
  };
}

const sceneNodes = new WeakMap<EmbeddedScene, Map<QueuePanel, SceneDataNode>>();

const TIME_IN_QUEUE_TEXT =
  'From publish to a consumer starting on the message: producer/consumer span pairs in sampled traces, by when the message was published. Gaps are steps without a sampled message.';

export function buildQueueScene(input: QueueSceneInput): EmbeddedScene {
  const frames = queueChartFrames(input.timeline);
  const nodes = new Map<QueuePanel, SceneDataNode>();
  const node = (p: QueuePanel) => {
    const n = new SceneDataNode({ data: panelData(input.timeline, frames[p], input.loading) });
    nodes.set(p, n);
    return n;
  };
  const line = (p: QueuePanel, title: string, unit: string, noValue: string, description?: string) =>
    PanelBuilders.timeseries()
      .setTitle(title)
      .setDescription(description ?? '')
      .setData(node(p))
      .setUnit(unit)
      .setNoValue(noValue)
      .setCustomFieldConfig('fillOpacity', 8)
      .setCustomFieldConfig('spanNulls', false)
      .build();
  const timeInQueue = PanelBuilders.timeseries()
    .setTitle('Time in queue (sampled traces)')
    .setDescription(input.sampleNote ? `${TIME_IN_QUEUE_TEXT} ${input.sampleNote}` : TIME_IN_QUEUE_TEXT)
    .setData(node('timeInQueue'))
    .setUnit('ms')
    .setNoValue('No producer/consumer pair in the sampled traces')
    .setCustomFieldConfig('drawStyle', GraphDrawStyle.Line)
    .setCustomFieldConfig('showPoints', VisibilityMode.Always)
    .setCustomFieldConfig('pointSize', 4)
    .setCustomFieldConfig('spanNulls', false)
    .build();
  const row = (children: SceneFlexItem[]) => new SceneFlexLayout({ direction: 'row', children });
  const scene = new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from: input.from, to: input.to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body: new SceneFlexLayout({
      direction: 'column',
      children: [
        row([
          new SceneFlexItem({
            height: 220,
            minWidth: 320,
            body: line(
              'rates',
              'Published and processed',
              'short',
              'No messages in the window',
              'Messages per second: published by the producers, processed by the consumers, and the processing that failed (span metrics, every message).'
            ),
          }),
          new SceneFlexItem({
            height: 220,
            minWidth: 260,
            body: line(
              'backlog',
              'Backlog',
              'short',
              'No broker metrics for this queue',
              "Messages waiting (ready) and delivered but not yet acknowledged, at the end of each step, from the broker's metrics."
            ),
          }),
          new SceneFlexItem({
            height: 220,
            minWidth: 200,
            width: '22%',
            body: line(
              'consumers',
              'Consumers',
              'short',
              'No broker metrics for this queue',
              "Consumers attached to the queue, from the broker's metrics."
            ),
          }),
        ]),
        row([
          new SceneFlexItem({ height: 220, minWidth: 320, body: timeInQueue }),
          new SceneFlexItem({
            height: 220,
            minWidth: 320,
            body: line(
              'processing',
              'Processing time',
              'ms',
              'No consumer spans in the window',
              "The consumers' processing time per message, p50 and p95 (span metrics, every message)."
            ),
          }),
        ]),
      ],
    }),
  });
  sceneNodes.set(scene, nodes);
  return scene;
}

/** Puts a new answer into a scene built by buildQueueScene. */
export function updateQueueScene(scene: EmbeddedScene, input: QueueSceneInput): void {
  const nodes = sceneNodes.get(scene);
  if (!nodes) {
    return;
  }
  const frames = queueChartFrames(input.timeline);
  for (const [p, n] of nodes) {
    n.setState({ data: panelData(input.timeline, frames[p], input.loading) });
    const panel = n.parent;
    if (p === 'timeInQueue' && panel instanceof VizPanel && input.sampleNote) {
      const description = `${TIME_IN_QUEUE_TEXT} ${input.sampleNote}`;
      if (panel.state.description !== description) {
        panel.setState({ description });
      }
    }
  }
  const range = scene.state.$timeRange;
  if (!input.loading && range instanceof SceneTimeRange) {
    const value = new SceneTimeRange({ from: input.from, to: input.to }).state.value;
    range.setState({ from: input.from, to: input.to, value });
  }
}
