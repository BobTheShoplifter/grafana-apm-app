import { useCallback } from 'react';
import { DataFrame, DataTopic, FieldType, LoadingState } from '@grafana/data';
import { config } from '@grafana/runtime';
import {
  SceneDataLayerBase,
  SceneDataLayerProviderState,
  SceneDataLayerSet,
  SceneDataNode,
  SceneObject,
  sceneGraph,
} from '@grafana/scenes';
import { merge, Unsubscribable } from 'rxjs';
import { DeployMarker, getDeploys } from '../../api/client';
import { faultyDeployIndex, faultyDeployOf, faultyText, getFaultyDeploys } from '../../api/faultyDeploys';
import {
  ChangeMarkersLayer,
  addChangesLinks,
  hiddenChangeKinds,
  kindColor,
  subscribeHiddenChangeKinds,
} from './changeMarkers';

/**
 * Deploy markers for any Scenes chart: a vertical line wherever a new version of the service
 * rolled out (a new ReplicaSet of its workload, backend deploys.go), with the version in the
 * tooltip; a rollout with the previous image is a config change. Add them to a scene with
 * withDeployMarkers(scene, { namespace, service }); every time series panel in it that queries
 * through a SceneQueryRunner shows them, with the other changes (changeMarkers.ts) beside them.
 * A panel of static data needs LayeredDataNode instead of SceneDataNode.
 */

/** Whose rollouts to mark. */
export interface DeployRef {
  namespace: string;
  service: string;
  /** Picks the datasources and Kubernetes events of the change markers. */
  environment?: string;
}

const SHARE_MS = 30_000;
const FALLBACK_COLOR = '#8F3BB8';
const loads = new Map<string, { at: number; deploys: Promise<DeployMarker[]> }>();

/**
 * Rollouts in a range. Every chart on a page asks for the same range, so loads of the same
 * service and range (to 30s) within 30s share one request. A failed load marks nothing.
 */
export function loadDeploys(ref: DeployRef, fromMs: number, toMs: number): Promise<DeployMarker[]> {
  const key = [ref.namespace, ref.service, Math.floor(fromMs / SHARE_MS), Math.floor(toMs / SHARE_MS)].join('|');
  const now = Date.now();
  loads.forEach((v, k) => {
    if (now - v.at >= SHARE_MS) {
      loads.delete(k);
    }
  });
  const hit = loads.get(key);
  if (hit) {
    return hit.deploys;
  }
  const deploys = Promise.resolve()
    .then(() =>
      Promise.all([
        getDeploys(ref.namespace, ref.service, fromMs, toMs),
        getFaultyDeploys(ref.environment).catch(() => undefined),
      ])
    )
    .then(([r, f]) => markFaultyMarker(r?.deploys ?? [], f?.deploys, ref))
    .catch(() => {
      loads.delete(key);
      return [];
    });
  loads.set(key, { at: now, deploys });
  return deploys;
}

/** Marks the deploy that rolled out the service's faulty version, when it has one. Pure. */
export function markFaultyMarker(
  deploys: DeployMarker[],
  faulty: Parameters<typeof faultyDeployOf>[0],
  ref: DeployRef,
  nowSec = Date.now() / 1000
): DeployMarker[] {
  const f = faultyDeployOf(faulty, ref.service, ref.namespace);
  const i = faultyDeployIndex(deploys, f, nowSec);
  return i < 0 || !f ? deploys : deploys.map((d, j) => (j === i ? { ...d, faulty: f } : d));
}

/** Forget shared loads (tests). */
export function clearDeployLoads() {
  loads.clear();
}

/** The marker's tooltip text: the version and the ReplicaSet, or the ReplicaSet alone. */
export function deployText(d: DeployMarker): string {
  if (d.change === 'config') {
    return `Config change${d.version ? `, same image ${d.version}` : ''} (${d.replicaSet})`;
  }
  const text = d.version ? `Deploy ${d.version} (${d.replicaSet})` : `Deploy ${d.replicaSet}`;
  const full = d.previous && d.previous !== d.version ? `${text}, replacing ${d.previous}` : text;
  return d.faulty ? `${full}. ${faultyText(d.faulty)}` : full;
}

/** A rollout's kind in the legend: a config change when it kept the previous image. */
export function deployKind(d: DeployMarker): 'deploy' | 'config' {
  return d.change === 'config' ? 'config' : 'deploy';
}

/** The rollouts as an annotation frame, the shape time series panels draw as markers. */
export function deployAnnotationFrame(deploys: DeployMarker[], color: string, configColor = color): DataFrame {
  const config = (d: DeployMarker) => deployKind(d) === 'config';
  return {
    name: 'Deploys',
    meta: { dataTopic: DataTopic.Annotations },
    length: deploys.length,
    fields: [
      { name: 'time', type: FieldType.time, config: {}, values: deploys.map((d) => d.time * 1000) },
      {
        name: 'title',
        type: FieldType.string,
        config: {},
        values: deploys.map((d) => (config(d) ? 'Config change' : d.faulty ? 'Faulty deploy' : 'Deploy')),
      },
      { name: 'text', type: FieldType.string, config: {}, values: deploys.map(deployText) },
      { name: 'tags', type: FieldType.other, config: {}, values: deploys.map((d) => [deployKind(d)]) },
      {
        name: 'color',
        type: FieldType.string,
        config: {},
        values: deploys.map((d) => (config(d) ? configColor : d.faulty ? faultyColor() : color)),
      },
      { name: 'isRegion', type: FieldType.boolean, config: {}, values: deploys.map(() => false) },
    ],
  };
}

function faultyColor(): string {
  try {
    return config.theme2.visualization.getColorByName('red') || '#E02F44';
  } catch {
    return '#E02F44';
  }
}

function markerColor(): string {
  try {
    return config.theme2.visualization.getColorByName('purple') || FALLBACK_COLOR;
  } catch {
    return FALLBACK_COLOR;
  }
}

interface DeployMarkersLayerState extends SceneDataLayerProviderState {
  ref: DeployRef;
}

/** A data layer that loads the rollouts in its scene's time range. */
export class DeployMarkersLayer extends SceneDataLayerBase<DeployMarkersLayerState> {
  private timeSub?: Unsubscribable;
  private hiddenUnsub?: () => void;
  private latest?: DeployMarker[];

  public constructor(ref: DeployRef) {
    super({ name: 'Deploys', description: 'New versions rolling out', isEnabled: true, ref });
  }

  public onEnable() {
    this.timeSub = sceneGraph.getTimeRange(this).subscribeToState((n, p) => {
      if (n.value !== p.value) {
        this.runLayer();
      }
    });
    // The legend hides deploys or config changes on every chart.
    this.hiddenUnsub = subscribeHiddenChangeKinds(() => this.latest && this.publish(this.latest));
  }

  public onDisable() {
    this.timeSub?.unsubscribe();
    this.timeSub = undefined;
    this.hiddenUnsub?.();
    this.hiddenUnsub = undefined;
  }

  protected runLayer() {
    const range = sceneGraph.getTimeRange(this).state.value;
    let live = true;
    this.querySub?.unsubscribe();
    this.querySub = { unsubscribe: () => (live = false) };
    loadDeploys(this.state.ref, range.from.valueOf(), range.to.valueOf()).then((deploys) => {
      if (live) {
        this.latest = deploys;
        this.publish(deploys);
      }
    });
  }

  private publish(deploys: DeployMarker[]) {
    const hidden = hiddenChangeKinds();
    const shown = deploys.filter((d) => !hidden.has(deployKind(d)));
    this.publishResults({
      state: LoadingState.Done,
      series: [deployAnnotationFrame(shown, markerColor(), kindColor('config'))],
      timeRange: sceneGraph.getTimeRange(this).state.value,
    });
  }
}

/**
 * Adds deploy markers, and the other changes' markers beside them, to every time series panel of
 * a scene (one built with its own time range, like the endpoint scenes), and a "What changed
 * around here" link on their points. Returns the scene, so it wraps a builder call.
 */
export function withDeployMarkers<T extends SceneObject>(scene: T, ref: DeployRef): T {
  const layers = [new DeployMarkersLayer(ref), new ChangeMarkersLayer(ref)];
  const existing = scene.state.$data;
  let set: SceneDataLayerSet;
  if (!existing) {
    set = new SceneDataLayerSet({ name: 'Deploys', layers });
    scene.setState({ $data: set });
  } else if (existing instanceof SceneDataLayerSet) {
    existing.setState({ layers: [...existing.state.layers, ...layers] });
    set = existing;
  } else {
    return scene;
  }
  // A scene does not render its data layers, so nothing else would activate these.
  set.addActivationHandler(() => {
    const deactivate = layers.map((l) => l.activate());
    return () => deactivate.forEach((d) => d());
  });
  addChangesLinks(scene);
  return scene;
}

/**
 * Static panel data that also shows its scene's data layers (deploy markers) as annotations,
 * the way a SceneQueryRunner merges them. A plain SceneDataNode ignores data layers.
 */
export class LayeredDataNode extends SceneDataNode {
  public constructor(state: ConstructorParameters<typeof SceneDataNode>[0]) {
    super(state);
    this.addActivationHandler(() => {
      const layers = sceneGraph.getDataLayers(this);
      if (layers.length === 0) {
        return;
      }
      const latest = new Map<unknown, DataFrame[]>();
      const sub = merge(...layers.map((l) => l.getResultsStream())).subscribe(({ origin, data }) => {
        latest.set(
          origin,
          (data.series ?? []).filter((f) => f.meta?.dataTopic === DataTopic.Annotations)
        );
        const annotations = Array.from(latest.values()).flat();
        this.setState({ data: { ...this.state.data, annotations } });
      });
      return () => sub.unsubscribe();
    });
  }
}

/** A stable function that adds the service's deploy and change markers to a scene, for scene-building memos. */
export function useDeployMarkers(
  namespace: string,
  service: string,
  environment?: string
): <T extends SceneObject>(scene: T) => T {
  return useCallback(
    <T extends SceneObject>(scene: T) => withDeployMarkers(scene, { namespace, service, environment }),
    [namespace, service, environment]
  );
}
