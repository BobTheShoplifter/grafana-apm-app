import { DataFrame, LoadingState, PanelData, dateTime } from '@grafana/data';
import {
  EmbeddedScene,
  PanelBuilders,
  SceneDataNode,
  SceneFlexItem,
  SceneFlexLayout,
  SceneTimeRange,
  behaviors,
} from '@grafana/scenes';
import { DashboardCursorSync } from '@grafana/schema';
import { DBPanel, DBTimeline } from '../../api/databases';
import { seriesFrame } from '../endpoint/longRange';

/**
 * A database server's (or a statement's) charts, drawn from the timeline its answer carries
 * (no queries of their own): one panel per chart the backend sends, three to a row. Built once
 * per page, then each new answer goes into the panels' data nodes, so a new time range does not
 * remount the charts.
 */

export interface DbSceneInput {
  timeline: DBTimeline;
  from: string;
  to: string;
  /** A new window's answer is on its way: the panels keep these frames with a loading bar. */
  loading?: boolean;
  /** Charts per row. */
  perRow?: number;
}

/** A panel's frames. Pure, for tests. */
export function panelFrames(t: DBTimeline, p: DBPanel): DataFrame[] {
  return p.series
    .filter((s) => s.values.some((v) => v !== null && v !== undefined))
    .map((s) => seriesFrame(t.times, s.name, s.values));
}

function panelData(t: DBTimeline, series: DataFrame[], loading = false): PanelData {
  const from = t.times[0] ?? 0;
  const last = t.times.length - 1;
  const to = last >= 0 ? t.times[last] + (t.seconds[last] ?? 0) * 1000 : from;
  return {
    series,
    state: loading ? LoadingState.Loading : LoadingState.Done,
    timeRange: { from: dateTime(from), to: dateTime(to), raw: { from: dateTime(from), to: dateTime(to) } },
  };
}

/** The Grafana unit of a panel's unit. */
export function grafanaUnit(unit: string): string {
  switch (unit) {
    case 'ops':
      return 'ops';
    case 'µs':
      return 'µs';
    case 'ms':
    case 's':
    case 'bytes':
    case 'percent':
      return unit;
    default:
      return 'short';
  }
}

const sceneNodes = new WeakMap<EmbeddedScene, Map<string, SceneDataNode>>();

/** The scene's identity: the panels it draws (a server with a replication panel is another scene). */
export function sceneKey(t: DBTimeline): string {
  return t.panels.map((p) => p.key).join(',');
}

export function buildDbScene(input: DbSceneInput): EmbeddedScene {
  const t = input.timeline;
  const nodes = new Map<string, SceneDataNode>();
  const perRow = input.perRow ?? 3;
  const items = t.panels.map((p) => {
    const node = new SceneDataNode({ data: panelData(t, panelFrames(t, p), input.loading) });
    nodes.set(p.key, node);
    const panel = PanelBuilders.timeseries()
      .setTitle(p.title)
      .setDescription(p.description)
      .setData(node)
      .setUnit(grafanaUnit(p.unit))
      .setNoValue(p.noValue ?? 'No data in the window')
      .setCustomFieldConfig('fillOpacity', 8)
      .setCustomFieldConfig('spanNulls', false);
    if (p.unit === 'percent') {
      panel.setMax(100);
    }
    return new SceneFlexItem({ height: 200, minWidth: 260, body: panel.build() });
  });
  const rows: SceneFlexLayout[] = [];
  for (let i = 0; i < items.length; i += perRow) {
    rows.push(new SceneFlexLayout({ direction: 'row', children: items.slice(i, i + perRow) }));
  }
  const scene = new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from: input.from, to: input.to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body: new SceneFlexLayout({ direction: 'column', children: rows }),
  });
  sceneNodes.set(scene, nodes);
  return scene;
}

/** Puts a new answer into a scene built by buildDbScene (the same panels). */
export function updateDbScene(scene: EmbeddedScene, input: DbSceneInput): void {
  const nodes = sceneNodes.get(scene);
  if (!nodes) {
    return;
  }
  const t = input.timeline;
  for (const p of t.panels) {
    nodes.get(p.key)?.setState({ data: panelData(t, panelFrames(t, p), input.loading) });
  }
  const range = scene.state.$timeRange;
  if (!input.loading && range instanceof SceneTimeRange) {
    const value = new SceneTimeRange({ from: input.from, to: input.to }).state.value;
    range.setState({ from: input.from, to: input.to, value });
  }
}
