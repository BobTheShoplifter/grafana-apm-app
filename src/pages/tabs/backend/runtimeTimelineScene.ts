import { DataFrame, FieldColorModeId, FieldType, LoadingState } from '@grafana/data';
import { EmbeddedScene, PanelBuilders, SceneCSSGridLayout, SceneTimeRange, VizPanel, behaviors } from '@grafana/scenes';
import { DashboardCursorSync, GraphDrawStyle, StackingMode } from '@grafana/schema';
import { RuntimeTimelineResponse, RuntimeTimelineSeries } from '../../../api/client';
import { DeployRef, LayeredDataNode, withDeployMarkers } from '../../endpoint/deployMarkers';

/**
 * The Backend tab's runtime and infrastructure charts, from one /runtime/timeline response:
 * the runtime (event loop, GC, heap) and the containers (CPU, throttling, memory, restarts,
 * replicas) on the same time axis as the service summary, with deploy markers.
 */

export type ChartGroup = 'runtime' | 'infrastructure';

type SeriesRole = 'limit' | 'request';

interface SeriesSpec {
  metric: string;
  name: string;
  role?: SeriesRole;
}

export interface ChartSpec {
  id: string;
  group: ChartGroup;
  title: string;
  description: string;
  unit: string;
  series: SeriesSpec[];
  /** Name a split metric's series by their label (the GC kind). */
  split?: string;
  draw?: 'lines' | 'stacked' | 'bars';
  min?: number;
  max?: number;
  decimals?: number;
}

export interface TimelineChart {
  spec: ChartSpec;
  frames: DataFrame[];
}

const LIMIT = 'Limit';
const REQUEST = 'Request';

/** The charts, in page order. Names depend on the runtime where the metrics differ. */
export function chartSpecs(runtime?: string): ChartSpec[] {
  const allocated = runtime === 'go' ? 'From the OS' : 'Allocated';
  return [
    {
      id: 'eventLoopDelay',
      group: 'runtime',
      title: 'Event loop delay',
      description:
        'How long work waited for the event loop: the p99 on the slowest pod in each interval. A blocked loop delays every request on that pod.',
      unit: 's',
      series: [{ metric: 'eventLoopDelayP99', name: 'p99, slowest pod' }],
      min: 0,
    },
    {
      id: 'eventLoopUtilization',
      group: 'runtime',
      title: 'Event loop utilization',
      description: 'Share of time the event loop was busy. Near 100% the process cannot keep up.',
      unit: 'percentunit',
      series: [
        { metric: 'eventLoopUtilizationMax', name: 'Busiest pod' },
        { metric: 'eventLoopUtilization', name: 'Average pod' },
      ],
      min: 0,
      max: 1,
    },
    {
      id: 'gcPause',
      group: 'runtime',
      title: 'GC pause time',
      description: 'Share of time paused for garbage collection, average per pod, by kind of collection.',
      unit: 'percentunit',
      series: [{ metric: 'gcPause', name: 'GC' }],
      split: 'gcPause',
      draw: 'stacked',
      min: 0,
    },
    {
      id: 'heap',
      group: 'runtime',
      title: 'Heap',
      description: 'Heap used on the largest pod, against the heap the runtime allocated and its limit.',
      unit: 'bytes',
      series: [
        { metric: 'heapUsed', name: 'Used, largest pod' },
        { metric: 'heapCommitted', name: allocated },
        { metric: 'heapLimit', name: LIMIT, role: 'limit' },
      ],
      min: 0,
    },
    {
      id: 'cpu',
      group: 'infrastructure',
      title: 'CPU (cores)',
      description: 'CPU used per pod, against the container request and limit.',
      unit: 'none',
      series: [
        { metric: 'cpuUsedMax', name: 'Busiest pod' },
        { metric: 'cpuUsed', name: 'Average pod' },
        { metric: 'cpuRequest', name: REQUEST, role: 'request' },
        { metric: 'cpuLimit', name: LIMIT, role: 'limit' },
      ],
      min: 0,
    },
    {
      id: 'cpuThrottling',
      group: 'infrastructure',
      title: 'CPU throttling',
      description:
        'Share of CPU periods in which the container hit its CPU limit and had to wait. Throttling adds latency even when average CPU looks low.',
      unit: 'percentunit',
      series: [
        { metric: 'cpuThrottledMax', name: 'Most throttled pod' },
        { metric: 'cpuThrottled', name: 'All pods' },
      ],
      min: 0,
    },
    {
      id: 'memory',
      group: 'infrastructure',
      title: 'Memory',
      description:
        'Working set: the memory counted against the container limit. A container that reaches the limit is OOM killed.',
      unit: 'bytes',
      series: [
        { metric: 'memoryUsedMax', name: 'Largest pod' },
        { metric: 'memoryUsed', name: 'Average pod' },
        { metric: 'memoryRequest', name: REQUEST, role: 'request' },
        { metric: 'memoryLimit', name: LIMIT, role: 'limit' },
      ],
      min: 0,
    },
    {
      id: 'restarts',
      group: 'infrastructure',
      title: 'Restarts and OOM kills',
      description: 'Container restarts in each interval. OOM kills are restarts after the container ran out of memory.',
      unit: 'none',
      series: [
        { metric: 'oomKills', name: 'OOM kills' },
        { metric: 'otherRestarts', name: 'Other restarts' },
      ],
      draw: 'bars',
      min: 0,
      decimals: 0,
    },
    {
      id: 'replicas',
      group: 'infrastructure',
      title: 'Replicas',
      description: "Pods running, against the autoscaler's minimum and maximum.",
      unit: 'none',
      series: [
        { metric: 'replicas', name: 'Replicas' },
        { metric: 'hpaMin', name: 'Autoscaler min', role: 'request' },
        { metric: 'hpaMax', name: 'Autoscaler max', role: 'limit' },
      ],
      min: 0,
      decimals: 0,
    },
  ];
}

function frame(name: string, points: Array<[number, number]>): DataFrame {
  return {
    name,
    length: points.length,
    fields: [
      { name: 'Time', type: FieldType.time, config: {}, values: points.map((p) => p[0] * 1000) },
      { name: 'Value', type: FieldType.number, config: { displayName: name }, values: points.map((p) => p[1]) },
    ],
  };
}

/** Restarts other than OOM kills, per interval (OOM kills are a subset of restarts). */
export function otherRestarts(
  restarts: Array<[number, number]>,
  ooms: Array<[number, number]>
): Array<[number, number]> {
  const oomAt = new Map(ooms.map(([t, v]) => [t, v]));
  return restarts.map(([t, v]) => [t, Math.max(0, v - (oomAt.get(t) ?? 0))]);
}

/**
 * The series the charts read, by key: the response's own, plus otherRestarts (restarts less OOM
 * kills) and replicas (the autoscaler's current replicas, else the running pods).
 */
export function seriesByMetric(resp: RuntimeTimelineResponse): Map<string, RuntimeTimelineSeries[]> {
  const by = new Map<string, RuntimeTimelineSeries[]>();
  for (const s of resp.series ?? []) {
    by.set(s.metric, [...(by.get(s.metric) ?? []), s]);
  }
  const first = (k: string) => by.get(k)?.[0];
  const restarts = first('restarts');
  if (restarts) {
    by.set('otherRestarts', [
      { metric: 'otherRestarts', points: otherRestarts(restarts.points, first('oomKills')?.points ?? []) },
    ]);
    if (!by.has('oomKills')) {
      by.set('oomKills', [{ metric: 'oomKills', points: restarts.points.map(([t]) => [t, 0]) }]);
    }
  }
  const replicas = first('hpaCurrent') ?? first('pods');
  if (replicas) {
    by.set('replicas', [{ ...replicas, metric: 'replicas' }]);
  }
  return by;
}

/** The charts that have data, with their frames. Pure, for tests. */
export function timelineCharts(resp: RuntimeTimelineResponse): TimelineChart[] {
  const by = seriesByMetric(resp);
  const out: TimelineChart[] = [];
  for (const spec of chartSpecs(resp.runtime)) {
    const frames: DataFrame[] = [];
    for (const s of spec.series) {
      for (const series of by.get(s.metric) ?? []) {
        const name = spec.split ? series.label || s.name : s.name;
        frames.push(frame(name, series.points));
      }
    }
    // A chart needs a series of its own, not only limits and requests.
    const own = spec.series.filter((s) => !s.role).some((s) => (by.get(s.metric) ?? []).length > 0);
    if (own && frames.length > 0) {
      out.push({ spec, frames });
    }
  }
  return out;
}

const fixedColor = (fixedColor: string) => ({ mode: FieldColorModeId.Fixed, fixedColor });

function chartPanel({ spec, frames }: TimelineChart, timeRange: SceneTimeRange, stepSeconds: number): VizPanel {
  let b = PanelBuilders.timeseries()
    .setTitle(spec.title)
    .setDescription(spec.description)
    .setUnit(spec.unit)
    .setData(
      new LayeredDataNode({ data: { state: LoadingState.Done, series: frames, timeRange: timeRange.state.value } })
    )
    .setCustomFieldConfig('fillOpacity', 0)
    // Intervals without data (no pods) stay gaps instead of being joined up.
    .setCustomFieldConfig('insertNulls', stepSeconds * 1000 * 2);
  if (spec.min !== undefined) {
    b = b.setMin(spec.min);
  }
  if (spec.max !== undefined) {
    b = b.setMax(spec.max);
  }
  if (spec.decimals !== undefined) {
    b = b.setDecimals(spec.decimals);
  }
  if (spec.draw === 'bars') {
    b = b
      .setCustomFieldConfig('drawStyle', GraphDrawStyle.Bars)
      .setCustomFieldConfig('fillOpacity', 85)
      .setCustomFieldConfig('lineWidth', 0)
      .setCustomFieldConfig('stacking', { mode: StackingMode.Normal, group: 'A' })
      .setCustomFieldConfig('insertNulls', false);
  }
  if (spec.draw === 'stacked') {
    b = b
      .setCustomFieldConfig('fillOpacity', 40)
      .setCustomFieldConfig('stacking', { mode: StackingMode.Normal, group: 'A' });
  }
  const limits = spec.series.filter((s) => s.role === 'limit').map((s) => s.name);
  const requests = spec.series.filter((s) => s.role === 'request').map((s) => s.name);
  b = b.setOverrides((o) => {
    for (const name of limits) {
      o.matchFieldsWithName(name)
        .overrideColor(fixedColor('red'))
        .overrideCustomFieldConfig('lineStyle', { fill: 'dash', dash: [10, 10] });
    }
    for (const name of requests) {
      o.matchFieldsWithName(name)
        .overrideColor(fixedColor('text'))
        .overrideCustomFieldConfig('lineStyle', { fill: 'dash', dash: [4, 6] });
    }
    if (spec.id === 'restarts') {
      o.matchFieldsWithName('OOM kills')
        .overrideColor(fixedColor('red'))
        .matchFieldsWithName('Other restarts')
        .overrideColor(fixedColor('orange'));
    }
  });
  return b.build();
}

/**
 * One group of charts as a scene, on the page's time range, with deploy markers. Null when
 * the group has no chart.
 */
export function buildTimelineScene(
  charts: TimelineChart[],
  group: ChartGroup,
  from: string,
  to: string,
  stepSeconds: number,
  deploys: DeployRef
): EmbeddedScene | null {
  const mine = charts.filter((c) => c.spec.group === group);
  if (mine.length === 0) {
    return null;
  }
  const $timeRange = new SceneTimeRange({ from, to });
  const scene = new EmbeddedScene({
    $timeRange,
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body: new SceneCSSGridLayout({
      templateColumns: 'repeat(auto-fill, minmax(340px, 1fr))',
      autoRows: '220px',
      rowGap: 1,
      columnGap: 1,
      children: mine.map((c) => chartPanel(c, $timeRange, stepSeconds)),
    }),
  });
  return withDeployMarkers(scene, deploys);
}
