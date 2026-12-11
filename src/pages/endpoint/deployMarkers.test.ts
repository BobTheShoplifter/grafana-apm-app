import { DataTopic, LoadingState, getDefaultTimeRange } from '@grafana/data';
import { EmbeddedScene, SceneDataLayerSet, SceneFlexLayout, SceneQueryRunner, SceneTimeRange } from '@grafana/scenes';
import { waitFor } from '@testing-library/react';
import { firstValueFrom, filter } from 'rxjs';
import { getDeploys } from '../../api/client';
import {
  clearDeployLoads,
  deployAnnotationFrame,
  deployText,
  DeployMarkersLayer,
  LayeredDataNode,
  loadDeploys,
  withDeployMarkers,
} from './deployMarkers';

jest.mock('../../api/faultyDeploys', () => ({
  ...jest.requireActual('../../api/faultyDeploys'),
  getFaultyDeploys: jest.fn().mockResolvedValue({ deploys: [], at: 0 }),
}));

jest.mock('../../api/client', () => ({
  getDeploys: jest.fn(),
}));

const deploys = [
  { time: 1_700_000_100, replicaSet: 'checkout-7d9f8', version: '1.4.3' },
  { time: 1_700_000_900, replicaSet: 'checkout-5c6b7' },
];

const ref = { namespace: 'shop', service: 'checkout' };

describe('deploy marker frames', () => {
  it('names the version and the ReplicaSet', () => {
    expect(deployText(deploys[0])).toBe('Deploy 1.4.3 (checkout-7d9f8)');
    expect(deployText(deploys[1])).toBe('Deploy checkout-5c6b7');
  });

  it('builds an annotation frame time series panels draw', () => {
    const frame = deployAnnotationFrame(deploys, '#abc');
    expect(frame.meta?.dataTopic).toBe(DataTopic.Annotations);
    expect(frame.length).toBe(2);
    const field = (name: string) => frame.fields.find((f) => f.name === name)?.values;
    expect(field('time')).toEqual([1_700_000_100_000, 1_700_000_900_000]);
    expect(field('text')).toEqual(['Deploy 1.4.3 (checkout-7d9f8)', 'Deploy checkout-5c6b7']);
    expect(field('color')).toEqual(['#abc', '#abc']);
    expect(field('isRegion')).toEqual([false, false]);
  });
});

describe('loadDeploys', () => {
  beforeEach(() => {
    clearDeployLoads();
    (getDeploys as jest.Mock).mockReset();
  });

  it('shares one request between the charts of a page', async () => {
    (getDeploys as jest.Mock).mockResolvedValue({ deploys });
    const a = loadDeploys(ref, 1_000_000, 4_600_000);
    const b = loadDeploys(ref, 1_000_010, 4_600_010);
    expect(await a).toEqual(deploys);
    expect(await b).toEqual(deploys);
    expect(getDeploys).toHaveBeenCalledTimes(1);
    expect(getDeploys).toHaveBeenCalledWith('shop', 'checkout', 1_000_000, 4_600_000);

    await loadDeploys({ ...ref, service: 'cart' }, 1_000_000, 4_600_000);
    expect(getDeploys).toHaveBeenCalledTimes(2);
  });

  it('marks nothing when the request fails, and tries again next time', async () => {
    (getDeploys as jest.Mock).mockRejectedValueOnce(new Error('down')).mockResolvedValueOnce({ deploys });
    expect(await loadDeploys(ref, 0, 60_000)).toEqual([]);
    expect(await loadDeploys(ref, 0, 60_000)).toEqual(deploys);
  });
});

describe('withDeployMarkers', () => {
  beforeEach(() => {
    clearDeployLoads();
    (getDeploys as jest.Mock).mockReset().mockResolvedValue({ deploys });
  });

  function scene() {
    const runner = new SceneQueryRunner({ datasource: { uid: 'tempo', type: 'tempo' }, queries: [] });
    const s = new EmbeddedScene({
      $timeRange: new SceneTimeRange({ from: '2023-11-14T22:00:00Z', to: '2023-11-14T23:00:00Z' }),
      body: new SceneFlexLayout({ children: [], $data: runner }),
    });
    return { s, runner };
  }

  it('adds a deploys layer to the scene', () => {
    const { s } = scene();
    expect(withDeployMarkers(s, ref)).toBe(s);
    const set = s.state.$data;
    expect(set).toBeInstanceOf(SceneDataLayerSet);
    expect((set as SceneDataLayerSet).state.layers[0]).toBeInstanceOf(DeployMarkersLayer);
  });

  it("puts the scene's rollouts on its charts' data as annotations", async () => {
    const { s, runner } = scene();
    withDeployMarkers(s, ref);
    const deactivateScene = s.activate();
    const deactivateRunner = runner.activate();
    try {
      await waitFor(() => expect(runner.state.data?.annotations).toHaveLength(1));
      const frame = runner.state.data!.annotations![0];
      expect(frame.fields.find((f) => f.name === 'text')?.values).toEqual([
        'Deploy 1.4.3 (checkout-7d9f8)',
        'Deploy checkout-5c6b7',
      ]);
      expect(getDeploys).toHaveBeenCalledWith(
        'shop',
        'checkout',
        Date.parse('2023-11-14T22:00:00Z'),
        Date.parse('2023-11-14T23:00:00Z')
      );
    } finally {
      deactivateRunner();
      deactivateScene();
    }
  });

  it('shows the markers on static chart data too', async () => {
    const node = new LayeredDataNode({
      data: { state: LoadingState.Done, series: [], timeRange: getDefaultTimeRange() },
    });
    const s = new EmbeddedScene({
      $timeRange: new SceneTimeRange({ from: '2023-11-14T22:00:00Z', to: '2023-11-14T23:00:00Z' }),
      body: new SceneFlexLayout({ children: [], $data: node }),
    });
    withDeployMarkers(s, ref);
    const deactivateScene = s.activate();
    const deactivateNode = node.activate();
    try {
      await waitFor(() => expect(node.state.data.annotations).toHaveLength(1));
      expect(node.state.data.annotations![0].length).toBe(2);
      expect(node.state.data.state).toBe(LoadingState.Done);
    } finally {
      deactivateNode();
      deactivateScene();
    }
  });

  it('publishes a done result from the layer', async () => {
    const { s } = scene();
    withDeployMarkers(s, ref);
    const set = s.state.$data as SceneDataLayerSet;
    const deactivate = s.activate();
    try {
      const result = await firstValueFrom(set.getResultsStream().pipe(filter((r) => r.data.series.length > 0)));
      expect(result.data.series[0].length).toBe(2);
      expect(result.data.state ?? LoadingState.Done).toBe(LoadingState.Done);
    } finally {
      deactivate();
    }
  });
});

describe('markFaultyMarker', () => {
  const { markFaultyMarker, deployAnnotationFrame } = jest.requireActual('./deployMarkers');
  it('marks the faulty version red with its numbers', () => {
    const faulty = [
      { service: 'payment', namespace: 'shop', version: '1.7.0', errorRate: 55, beforeRate: 0.4, requests: 90 },
    ];
    const marked = markFaultyMarker(
      [
        { time: 100, replicaSet: 'payment-a', version: '1.6.1' },
        { time: 200, replicaSet: 'payment-b', version: '1.7.0', previous: '1.6.1' },
      ],
      faulty,
      { namespace: 'shop', service: 'payment' },
      300
    );
    expect(marked[0].faulty).toBeUndefined();
    expect(marked[1].faulty?.version).toBe('1.7.0');
    const frame = deployAnnotationFrame(marked, 'purple');
    const field = (name: string) => frame.fields.find((f: { name: string }) => f.name === name).values;
    expect(field('title')).toEqual(['Deploy', 'Faulty deploy']);
    expect(field('color')[0]).toBe('purple');
    expect(field('color')[1]).not.toBe('purple');
    expect(field('text')[1]).toContain('fails 55.0% of its requests');
  });
});
