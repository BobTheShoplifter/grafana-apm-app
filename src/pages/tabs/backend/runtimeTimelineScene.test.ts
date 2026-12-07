import { SceneCSSGridLayout, SceneDataLayerSet, VizPanel } from '@grafana/scenes';
import { RuntimeTimelineResponse } from '../../../api/client';
import { DeployMarkersLayer, LayeredDataNode } from '../../endpoint/deployMarkers';
import { buildTimelineScene, chartSpecs, otherRestarts, seriesByMetric, timelineCharts } from './runtimeTimelineScene';

jest.mock('../../../api/client', () => ({
  getDeploys: jest.fn().mockResolvedValue({ deploys: [] }),
}));

const t = (i: number) => 1_700_000_000 + i * 30;

const nodeResp: RuntimeTimelineResponse = {
  from: t(0),
  to: t(3),
  step: 30,
  runtime: 'nodejs',
  series: [
    {
      metric: 'eventLoopDelayP99',
      points: [
        [t(1), 0.012],
        [t(2), 0.3],
      ],
    },
    { metric: 'gcPause', label: 'major', points: [[t(1), 0.01]] },
    { metric: 'gcPause', label: 'minor', points: [[t(1), 0.002]] },
    { metric: 'heapUsed', points: [[t(1), 1e8]] },
    { metric: 'heapLimit', points: [[t(1), 2e9]] },
    { metric: 'cpuUsedMax', points: [[t(1), 0.4]] },
    { metric: 'cpuLimit', points: [[t(1), 2]] },
    { metric: 'memoryLimit', points: [[t(1), 1e9]] },
    {
      metric: 'restarts',
      points: [
        [t(1), 0],
        [t(2), 3],
      ],
    },
    { metric: 'oomKills', points: [[t(2), 1]] },
    { metric: 'pods', points: [[t(1), 2]] },
    { metric: 'hpaCurrent', points: [[t(1), 3]] },
    { metric: 'hpaMax', points: [[t(1), 6]] },
  ],
};

describe('runtime timeline charts', () => {
  it('splits restarts into OOM kills and the rest', () => {
    expect(
      otherRestarts(
        [
          [1, 0],
          [2, 3],
          [3, 1],
        ],
        [[2, 1]]
      )
    ).toEqual([
      [1, 0],
      [2, 2],
      [3, 1],
    ]);
  });

  it('prefers the autoscaler replicas over counted pods', () => {
    const by = seriesByMetric(nodeResp);
    expect(by.get('replicas')?.[0].points).toEqual([[t(1), 3]]);
    expect(by.get('otherRestarts')?.[0].points).toEqual([
      [t(1), 0],
      [t(2), 2],
    ]);
    const noHpa = seriesByMetric({ ...nodeResp, series: [{ metric: 'pods', points: [[t(1), 2]] }] });
    expect(noHpa.get('replicas')?.[0].points).toEqual([[t(1), 2]]);
  });

  it('shows only the charts with data, in page order', () => {
    const charts = timelineCharts(nodeResp);
    expect(charts.map((c) => c.spec.id)).toEqual(['eventLoopDelay', 'gcPause', 'heap', 'cpu', 'restarts', 'replicas']);
    // Memory has a limit but no usage: no chart.
    const gc = charts.find((c) => c.spec.id === 'gcPause')!;
    expect(gc.frames.map((f) => f.fields[1].config.displayName)).toEqual(['major', 'minor']);
    const heap = charts.find((c) => c.spec.id === 'heap')!;
    expect(heap.frames.map((f) => f.fields[1].config.displayName)).toEqual(['Used, largest pod', 'Limit']);
    expect(heap.frames[0].fields[0].values).toEqual([t(1) * 1000]);
    const restarts = charts.find((c) => c.spec.id === 'restarts')!;
    expect(restarts.frames.map((f) => f.fields[1].config.displayName)).toEqual(['OOM kills', 'Other restarts']);
  });

  it('names the heap for the runtime', () => {
    expect(chartSpecs('go').find((c) => c.id === 'heap')?.series[1].name).toBe('From the OS');
    expect(chartSpecs('jvm').find((c) => c.id === 'heap')?.series[1].name).toBe('Allocated');
  });

  it('has no charts for an empty answer', () => {
    expect(timelineCharts({ from: 0, to: 0, step: 30, series: [] })).toEqual([]);
  });

  it('builds one scene per group, with deploy markers', () => {
    const charts = timelineCharts(nodeResp);
    const ref = { namespace: 'shop', service: 'checkout' };
    const runtime = buildTimelineScene(charts, 'runtime', 'now-1h', 'now', 30, ref)!;
    const infra = buildTimelineScene(charts, 'infrastructure', 'now-1h', 'now', 30, ref)!;
    const titles = (s: typeof runtime) =>
      (s.state.body as SceneCSSGridLayout).state.children.map((c) => (c as VizPanel).state.title);
    expect(titles(runtime)).toEqual(['Event loop delay', 'GC pause time', 'Heap']);
    expect(titles(infra)).toEqual(['CPU (cores)', 'Restarts and OOM kills', 'Replicas']);
    expect((runtime.state.$data as SceneDataLayerSet).state.layers[0]).toBeInstanceOf(DeployMarkersLayer);
    const firstPanel = (runtime.state.body as SceneCSSGridLayout).state.children[0] as VizPanel;
    // Static data that still picks up the deploy markers.
    expect(firstPanel.state.$data).toBeInstanceOf(LayeredDataNode);
    expect(buildTimelineScene([], 'runtime', 'now-1h', 'now', 30, ref)).toBeNull();
  });
});
