import { DataTopic, FieldType, LoadingState, getDefaultTimeRange, toDataFrame } from '@grafana/data';
import { locationService } from '@grafana/runtime';
import {
  EmbeddedScene,
  PanelBuilders,
  SceneDataLayerSet,
  SceneDataNode,
  SceneFlexItem,
  SceneFlexLayout,
  SceneTimeRange,
} from '@grafana/scenes';
import { waitFor } from '@testing-library/react';
import { TrackedChange, getServiceChanges } from '../../api/whatChanged';
import {
  CHANGES_AT_PARAM,
  ChangeMarkersLayer,
  addChangesLinks,
  changeAnnotationFrame,
  changeLine,
  changesDataLink,
  clearChangeLoads,
  groupChangeMarkers,
  hiddenChangeKinds,
  loadChanges,
  loadedChanges,
  markerText,
  setChangeKindHidden,
  whenChartsSettle,
} from './changeMarkers';
import { DeployMarkersLayer, deployAnnotationFrame, deployText, withDeployMarkers } from './deployMarkers';

jest.mock('../../api/whatChanged', () => ({
  ...jest.requireActual('../../api/whatChanged'),
  getServiceChanges: jest.fn(),
}));
jest.mock('../../api/client', () => ({
  getDeploys: jest.fn().mockResolvedValue({ deploys: [] }),
}));

const change = (over: Partial<TrackedChange>): TrackedChange => ({
  time: 1_700_000_000,
  kind: 'restart',
  scope: 'service',
  title: 'Restarted: OOMKilled',
  severity: 'critical',
  source: 'kube-state-metrics',
  object: 'checkout-7d9f8-abcde',
  workload: 'checkout',
  ...over,
});

const ref = { namespace: 'shop', service: 'checkout' };

afterEach(() => {
  for (const k of hiddenChangeKinds()) {
    setChangeKindHidden(k, false);
  }
});

describe('groupChangeMarkers', () => {
  const changes = [
    change({ time: 1_700_000_005 }),
    change({ time: 1_700_000_030, kind: 'scaling', title: 'Scaled up 3 → 6', object: 'checkout', severity: 'info' }),
    change({ time: 1_700_000_200, kind: 'node', scope: 'node', title: 'Node cordoned', object: 'pool-a' }),
    // Drawn by the deploy markers, or not this service's: never a change marker.
    change({ time: 1_700_000_300, kind: 'deploy', source: 'replicasets', title: 'Deploy 1.2.0' }),
    change({ time: 1_700_000_400, kind: 'config', scope: 'namespace', title: 'ConfigMap changed' }),
  ];

  it('groups the changes of one minute into one marker, the likeliest cause first', () => {
    const markers = groupChangeMarkers(changes, 60, new Set());
    expect(markers).toHaveLength(2);
    expect(markers[0].time).toBe(1_700_000_005);
    expect(markers[0].kinds).toEqual(['restart', 'scaling']);
    expect(markers[0].changes).toHaveLength(2);
    expect(markers[1].kinds).toEqual(['node']);
  });

  it('groups by the step on a long window, and leaves hidden kinds out', () => {
    expect(groupChangeMarkers(changes, 3600, new Set())).toHaveLength(1);
    const markers = groupChangeMarkers(changes, 60, new Set(['restart']));
    expect(markers[0].kinds).toEqual(['scaling']);
  });

  it('words a marker and builds the annotation frame', () => {
    const [m] = groupChangeMarkers(changes, 60, new Set());
    expect(markerText(m)).toBe('Restarted: OOMKilled (checkout-7d9f8-abcde) · Scaled up 3 → 6 (checkout)');
    expect(changeLine(change({ count: 3, title: 'Restarted: Error' }))).toBe(
      'Restarted: Error ×3 (checkout-7d9f8-abcde)'
    );
    const frame = changeAnnotationFrame([m]);
    expect(frame.meta?.dataTopic).toBe(DataTopic.Annotations);
    expect(frame.fields.find((f) => f.name === 'title')?.values).toEqual(['2 changes']);
    expect(frame.fields.find((f) => f.name === 'time')?.values).toEqual([1_700_000_005_000]);
  });
});

describe('hidden kinds', () => {
  it('are shared and kept in the browser', () => {
    setChangeKindHidden('event', true);
    expect(hiddenChangeKinds().has('event')).toBe(true);
    expect(JSON.parse(window.localStorage.getItem('nais-apm.whatChanged.hidden') ?? '[]')).toEqual(['event']);
    setChangeKindHidden('event', false);
    expect(hiddenChangeKinds().size).toBe(0);
  });
});

describe('loadChanges', () => {
  beforeEach(() => {
    clearChangeLoads();
    (getServiceChanges as jest.Mock).mockReset();
  });

  it('shares one request between the charts of a page, and the legend reads it', async () => {
    const resp = { from: 0, to: 0, step: 60, changes: [change({})], sources: [] };
    (getServiceChanges as jest.Mock).mockResolvedValue(resp);
    expect(loadedChanges(ref, 1_000_000, 4_600_000)).toBeUndefined();
    const a = loadChanges(ref, 1_000_000, 4_600_000);
    const b = loadChanges(ref, 1_000_010, 4_600_010);
    expect(await a).toBe(resp);
    expect(await b).toBe(resp);
    expect(getServiceChanges).toHaveBeenCalledTimes(1);
    expect(loadedChanges(ref, 1_000_020, 4_600_020)).toBe(resp);
  });

  it('marks nothing when the request fails', async () => {
    (getServiceChanges as jest.Mock).mockRejectedValue(new Error('down'));
    expect(await loadChanges(ref, 0, 60_000)).toBeNull();
  });
});

describe('the change layer', () => {
  beforeEach(() => {
    clearChangeLoads();
    (getServiceChanges as jest.Mock)
      .mockReset()
      .mockResolvedValue({ from: 0, to: 0, step: 60, changes: [change({})], sources: [] });
  });

  it('is added beside the deploy layer, with a link on every time series panel', () => {
    const panel = PanelBuilders.timeseries().setTitle('Requests').build();
    const stat = PanelBuilders.stat().setTitle('Total').build();
    const s = new EmbeddedScene({
      $timeRange: new SceneTimeRange({ from: '2023-11-14T22:00:00Z', to: '2023-11-14T23:00:00Z' }),
      body: new SceneFlexLayout({ children: [new SceneFlexItem({ body: panel }), new SceneFlexItem({ body: stat })] }),
    });
    withDeployMarkers(s, ref);
    const layers = (s.state.$data as SceneDataLayerSet).state.layers;
    expect(layers[0]).toBeInstanceOf(DeployMarkersLayer);
    expect(layers[1]).toBeInstanceOf(ChangeMarkersLayer);
    expect(panel.state.fieldConfig.defaults.links?.map((l) => l.title)).toEqual(['What changed around here']);
    expect(stat.state.fieldConfig.defaults.links ?? []).toEqual([]);
    addChangesLinks(s);
    expect(panel.state.fieldConfig.defaults.links).toHaveLength(1);
  });

  it('loads once the charts have their data, and republishes when a kind is hidden', async () => {
    const node = new SceneDataNode({
      data: { state: LoadingState.Loading, series: [], timeRange: getDefaultTimeRange() },
    });
    const panel = PanelBuilders.timeseries().setTitle('Requests').setData(node).build();
    const s = new EmbeddedScene({
      $timeRange: new SceneTimeRange({ from: '2023-11-14T22:00:00Z', to: '2023-11-14T23:00:00Z' }),
      body: new SceneFlexLayout({ children: [new SceneFlexItem({ body: panel })] }),
    });
    withDeployMarkers(s, ref);
    const layer = (s.state.$data as SceneDataLayerSet).state.layers[1] as ChangeMarkersLayer;
    const results: number[] = [];
    const sub = layer.getResultsStream().subscribe((r) => results.push(r.data.series.length));
    const deactivate = s.activate();
    try {
      await new Promise((r) => setTimeout(r, 20));
      expect(getServiceChanges).not.toHaveBeenCalled();
      node.setState({
        data: { state: LoadingState.Done, series: [toDataFrame({ fields: [] })], timeRange: getDefaultTimeRange() },
      });
      await waitFor(() => expect(results).toContain(1));
      expect(getServiceChanges).toHaveBeenCalledTimes(1);
      setChangeKindHidden('restart', true);
      expect(results[results.length - 1]).toBe(0);
    } finally {
      sub.unsubscribe();
      deactivate();
    }
  });

  it('does not wait for a scene without charts', async () => {
    const s = new EmbeddedScene({ body: new SceneFlexLayout({ children: [] }) });
    withDeployMarkers(s, ref);
    const layer = (s.state.$data as SceneDataLayerSet).state.layers[1];
    await expect(whenChartsSettle(layer)).resolves.toBeUndefined();
  });
});

describe('changesDataLink', () => {
  it('opens the list at the clicked point, unless the click is for a new tab', () => {
    const partial = jest.spyOn(locationService, 'partial').mockImplementation(() => undefined);
    const link = changesDataLink();
    expect(link.url).toContain(`&${CHANGES_AT_PARAM}=\${__value.time}`);
    const preventDefault = jest.fn();
    link.onClick!({ origin: {}, e: { button: 0, preventDefault }, replaceVariables: () => '1700000000000' } as never);
    expect(preventDefault).toHaveBeenCalled();
    expect(partial).toHaveBeenCalledWith({ [CHANGES_AT_PARAM]: '1700000000000' });
    partial.mockClear();
    link.onClick!({ origin: {}, e: { button: 0, ctrlKey: true }, replaceVariables: () => '1700000000000' } as never);
    expect(partial).not.toHaveBeenCalled();
    partial.mockRestore();
  });
});

describe('deploy markers of config changes', () => {
  const deploys = [
    {
      time: 1_700_000_100,
      replicaSet: 'checkout-7d9f8',
      version: '1.4.3',
      change: 'image' as const,
      previous: '1.4.2',
    },
    {
      time: 1_700_000_900,
      replicaSet: 'checkout-5c6b7',
      version: '1.4.3',
      change: 'config' as const,
      previous: '1.4.3',
    },
  ];

  it('say what changed, and take the config color', () => {
    expect(deployText(deploys[0])).toBe('Deploy 1.4.3 (checkout-7d9f8), replacing 1.4.2');
    expect(deployText(deploys[1])).toBe('Config change, same image 1.4.3 (checkout-5c6b7)');
    const frame = deployAnnotationFrame(deploys, '#purple', '#blue');
    expect(frame.fields.find((f) => f.name === 'color')?.values).toEqual(['#purple', '#blue']);
    expect(frame.fields.find((f) => f.name === 'title')?.values).toEqual(['Deploy', 'Config change']);
    expect(frame.fields.find((f) => f.name === 'tags')?.type).toBe(FieldType.other);
  });
});
