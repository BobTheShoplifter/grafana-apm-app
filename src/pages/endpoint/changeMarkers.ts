import { useSyncExternalStore } from 'react';
import { DataFrame, DataLink, DataLinkClickEvent, DataTopic, FieldType, IconName, LoadingState } from '@grafana/data';
import { config, locationService } from '@grafana/runtime';
import {
  SceneDataLayerBase,
  SceneDataLayerProviderState,
  SceneDataLayerSet,
  SceneObject,
  VizPanel,
  sceneGraph,
} from '@grafana/scenes';
import { Unsubscribable } from 'rxjs';
import {
  TRACKED_CHANGE_KINDS,
  TrackedChange,
  TrackedChangeKind,
  TrackedChangesResponse,
  getServiceChanges,
} from '../../api/whatChanged';

/**
 * Change markers for any Scenes chart, beside the deploy markers: restarts, scaling, Rollout
 * phases, node changes, Kubernetes Warning events, ConfigMap edits and Argo CD syncs (backend
 * whatchanged.go). Changes in the same minute (or the same step on a long window) are one marker.
 * They load only once the scene's charts have their data, so they never hold the charts up.
 * Each kind can be hidden from a legend; the choice is shared by every chart and the "What
 * changed" list, and kept in the browser.
 */

/** Whose changes to mark. */
export interface ChangeRef {
  namespace: string;
  service: string;
  environment?: string;
}

/** URL param that opens the "What changed" drawer at a moment (unix ms; docs/url-contract.md). */
export const CHANGES_AT_PARAM = 'changesAt';

/** How each kind reads in a legend and on a chart. Colors are Grafana palette names. */
export const CHANGE_KIND_META: Record<TrackedChangeKind, { label: string; color: string; icon: IconName }> = {
  deploy: { label: 'Deploys', color: 'purple', icon: 'code-branch' },
  config: { label: 'Config', color: 'blue', icon: 'cog' },
  rollout: { label: 'Rollouts', color: 'light-purple', icon: 'sync' },
  scaling: { label: 'Scaling', color: 'light-blue', icon: 'arrows-v' },
  restart: { label: 'Restarts', color: 'orange', icon: 'history' },
  node: { label: 'Nodes', color: 'yellow', icon: 'cube' },
  event: { label: 'Kubernetes events', color: 'dark-orange', icon: 'exclamation-triangle' },
  security: { label: 'Runtime security', color: 'red', icon: 'shield-exclamation' },
  sync: { label: 'Argo CD', color: 'dark-blue', icon: 'cloud-upload' },
};

/** Which kind's color a marker of several kinds takes: the likeliest cause first. */
const MARKER_PRIORITY: TrackedChangeKind[] = [
  'security',
  'restart',
  'node',
  'event',
  'rollout',
  'config',
  'scaling',
  'sync',
  'deploy',
];

// --- Hidden kinds: one choice for every chart and list, kept in the browser -----------------

const HIDDEN_KEY = 'nais-apm.whatChanged.hidden';
const listeners = new Set<() => void>();
let hidden: ReadonlySet<TrackedChangeKind> = readHidden();

function readHidden(): ReadonlySet<TrackedChangeKind> {
  try {
    const raw = JSON.parse(window.localStorage.getItem(HIDDEN_KEY) ?? '[]');
    if (Array.isArray(raw)) {
      return new Set(
        raw.filter((k): k is TrackedChangeKind => (TRACKED_CHANGE_KINDS as readonly string[]).includes(k))
      );
    }
  } catch {
    // Storage blocked or corrupt: show everything.
  }
  return new Set();
}

/** The kinds the legend hides. */
export function hiddenChangeKinds(): ReadonlySet<TrackedChangeKind> {
  return hidden;
}

/** Hides or shows a kind on every chart and list. */
export function setChangeKindHidden(kind: TrackedChangeKind, hide: boolean) {
  const next = new Set(hidden);
  if (hide) {
    next.add(kind);
  } else {
    next.delete(kind);
  }
  hidden = next;
  try {
    window.localStorage.setItem(HIDDEN_KEY, JSON.stringify([...next]));
  } catch {
    // Kept for this page only.
  }
  listeners.forEach((l) => l());
}

export function subscribeHiddenChangeKinds(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** The hidden kinds, re-rendering when the legend changes them. */
export function useHiddenChangeKinds(): ReadonlySet<TrackedChangeKind> {
  return useSyncExternalStore(subscribeHiddenChangeKinds, hiddenChangeKinds);
}

// --- Loading ---------------------------------------------------------------------------------

const SHARE_MS = 30_000;
interface ChangeLoad {
  at: number;
  ref: string;
  fromMs: number;
  toMs: number;
  changes: Promise<TrackedChangesResponse | null>;
  done?: TrackedChangesResponse | null;
}
const loads = new Map<string, ChangeLoad>();
const loadListeners = new Set<() => void>();

function refKey(ref: ChangeRef): string {
  return [ref.namespace, ref.service, ref.environment ?? ''].join('|');
}

function loadKey(ref: ChangeRef, fromMs: number, toMs: number): string {
  return [refKey(ref), Math.floor(fromMs / SHARE_MS), Math.floor(toMs / SHARE_MS)].join('|');
}

/**
 * The changes in a range. Every chart on a page asks for the same range, so loads of the same
 * service and range (to 30s) within 30s share one request. A failed load marks nothing.
 */
export function loadChanges(ref: ChangeRef, fromMs: number, toMs: number): Promise<TrackedChangesResponse | null> {
  const key = loadKey(ref, fromMs, toMs);
  const now = Date.now();
  loads.forEach((v, k) => {
    if (now - v.at >= SHARE_MS) {
      loads.delete(k);
    }
  });
  const hit = loads.get(key);
  if (hit) {
    return hit.changes;
  }
  const entry: ChangeLoad = { at: now, ref: refKey(ref), fromMs, toMs, changes: Promise.resolve(null) };
  entry.changes = Promise.resolve()
    .then(() => getServiceChanges(ref.namespace, ref.service, fromMs, toMs, ref.environment))
    .catch(() => {
      loads.delete(key);
      return null;
    })
    .then((r) => {
      entry.done = r;
      loadListeners.forEach((l) => l());
      return r;
    });
  loads.set(key, entry);
  return entry.changes;
}

/**
 * A finished load of about the range (to 30s), if a chart has made one: the legend shows what the
 * charts show without asking again.
 */
export function loadedChanges(ref: ChangeRef, fromMs: number, toMs: number): TrackedChangesResponse | null | undefined {
  const key = refKey(ref);
  let found: ChangeLoad | undefined;
  loads.forEach((l) => {
    if (l.ref === key && l.done && Math.abs(l.fromMs - fromMs) < SHARE_MS && Math.abs(l.toMs - toMs) < SHARE_MS) {
      found = !found || l.at > found.at ? l : found;
    }
  });
  return found?.done;
}

export function subscribeChangeLoads(listener: () => void): () => void {
  loadListeners.add(listener);
  return () => loadListeners.delete(listener);
}

/** Forget shared loads (tests). */
export function clearChangeLoads() {
  loads.clear();
}

// --- Markers ---------------------------------------------------------------------------------

/** One marker: the changes of one minute (or step). */
export interface ChangeMarker {
  time: number; // unix seconds, the earliest change in it
  kinds: TrackedChangeKind[];
  changes: TrackedChange[];
}

/**
 * Groups changes into markers: one per minute (or per step of a long window), the shown kinds
 * only, without the deploys the deploy markers already draw and without changes elsewhere in
 * the namespace. Pure.
 */
export function groupChangeMarkers(
  changes: TrackedChange[],
  stepSeconds: number,
  hiddenKinds: ReadonlySet<TrackedChangeKind>
): ChangeMarker[] {
  const bucket = Math.max(60, stepSeconds || 60);
  const byBucket = new Map<number, TrackedChange[]>();
  for (const c of changes) {
    if (c.source === 'replicasets' || c.scope === 'namespace' || hiddenKinds.has(c.kind)) {
      continue;
    }
    const b = Math.floor(c.time / bucket) * bucket;
    byBucket.set(b, [...(byBucket.get(b) ?? []), c]);
  }
  return Array.from(byBucket.values())
    .map((cs) => {
      const sorted = [...cs].sort((a, b) => a.time - b.time);
      const kinds = MARKER_PRIORITY.filter((k) => sorted.some((c) => c.kind === k));
      return { time: sorted[0].time, kinds, changes: sorted };
    })
    .sort((a, b) => a.time - b.time);
}

/** A change in one line: its title and what it happened to. */
export function changeLine(c: TrackedChange): string {
  const what = c.object && c.object !== c.workload ? c.object : c.workload;
  const count = c.count && c.count > 1 && !c.title.includes(String(c.count)) ? ` ×${c.count}` : '';
  return what ? `${c.title}${count} (${what})` : `${c.title}${count}`;
}

/** A marker's tooltip: its changes, a few at most. */
export function markerText(m: ChangeMarker): string {
  const lines = m.changes.slice(0, 5).map(changeLine);
  if (m.changes.length > 5) {
    lines.push(`and ${m.changes.length - 5} more: click the chart for the list`);
  }
  return lines.join(' · ');
}

function markerTitle(m: ChangeMarker): string {
  return m.changes.length === 1 ? CHANGE_KIND_META[m.kinds[0]].label : `${m.changes.length} changes`;
}

export function kindColor(kind: TrackedChangeKind): string {
  const name = CHANGE_KIND_META[kind].color;
  try {
    return config.theme2.visualization.getColorByName(name) || name;
  } catch {
    return name;
  }
}

/** The markers as an annotation frame, the shape time series panels draw. */
export function changeAnnotationFrame(markers: ChangeMarker[]): DataFrame {
  return {
    name: 'Changes',
    meta: { dataTopic: DataTopic.Annotations },
    length: markers.length,
    fields: [
      { name: 'time', type: FieldType.time, config: {}, values: markers.map((m) => m.time * 1000) },
      { name: 'title', type: FieldType.string, config: {}, values: markers.map(markerTitle) },
      { name: 'text', type: FieldType.string, config: {}, values: markers.map(markerText) },
      { name: 'tags', type: FieldType.other, config: {}, values: markers.map((m) => m.kinds) },
      { name: 'color', type: FieldType.string, config: {}, values: markers.map((m) => kindColor(m.kinds[0])) },
      { name: 'isRegion', type: FieldType.boolean, config: {}, values: markers.map(() => false) },
    ],
  };
}

/** Longest a change layer waits for its charts before loading anyway. */
const SETTLE_TIMEOUT_MS = 10_000;

/**
 * Resolves once every chart of the scene the layer belongs to has its data (or failed), or after
 * SETTLE_TIMEOUT_MS: the change query then never competes with the charts' own.
 */
export function whenChartsSettle(layer: SceneObject): Promise<void> {
  const root = layer.parent?.parent;
  if (!root) {
    return Promise.resolve();
  }
  const providers = sceneGraph
    .findAllObjects(root, (o) => o instanceof VizPanel)
    .map((p) => sceneGraph.getData(p))
    .filter((d) => d && !(d instanceof SceneDataLayerSet));
  const settled = () =>
    providers.every((d) => {
      const s = d.state.data?.state;
      return s === LoadingState.Done || s === LoadingState.Error || s === LoadingState.Streaming;
    });
  if (providers.length === 0 || settled()) {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    const subs: Unsubscribable[] = [];
    const finish = () => {
      clearTimeout(timer);
      subs.forEach((s) => s.unsubscribe());
      resolve();
    };
    const timer = setTimeout(finish, SETTLE_TIMEOUT_MS);
    for (const d of providers) {
      subs.push(
        d.subscribeToState(() => {
          if (settled()) {
            finish();
          }
        })
      );
    }
  });
}

interface ChangeMarkersLayerState extends SceneDataLayerProviderState {
  ref: ChangeRef;
}

/** A data layer that marks the changes in its scene's time range, once the scene's charts are in. */
export class ChangeMarkersLayer extends SceneDataLayerBase<ChangeMarkersLayerState> {
  private timeSub?: Unsubscribable;
  private hiddenUnsub?: () => void;
  private latest: TrackedChangesResponse | null = null;

  public constructor(ref: ChangeRef) {
    super({ name: 'Changes', description: 'Restarts, scaling, node and config changes', isEnabled: true, ref });
  }

  public onEnable() {
    this.timeSub = sceneGraph.getTimeRange(this).subscribeToState((n, p) => {
      if (n.value !== p.value) {
        this.runLayer();
      }
    });
    this.hiddenUnsub = subscribeHiddenChangeKinds(() => this.publish());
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
    whenChartsSettle(this)
      .then(() => (live ? loadChanges(this.state.ref, range.from.valueOf(), range.to.valueOf()) : null))
      .then((resp) => {
        if (live) {
          this.latest = resp;
          this.publish();
        }
      });
  }

  private publish() {
    const range = sceneGraph.getTimeRange(this).state.value;
    const markers = this.latest ? groupChangeMarkers(this.latest.changes, this.latest.step, hiddenChangeKinds()) : [];
    // No markers, no frame: a chart's annotations then hold the deploys alone.
    this.publishResults({
      state: LoadingState.Done,
      series: markers.length > 0 ? [changeAnnotationFrame(markers)] : [],
      timeRange: range,
    });
  }
}

// --- "What changed around here" on every chart -----------------------------------------------

/** A click meant for a new tab or window (modifier key, or not the main button). */
function opensElsewhere(event?: {
  button?: number;
  ctrlKey?: boolean;
  metaKey?: boolean;
  shiftKey?: boolean;
  altKey?: boolean;
}) {
  return !!event && (event.button !== 0 || !!event.ctrlKey || !!event.metaKey || !!event.shiftKey || !!event.altKey);
}

/** Opens the "What changed" drawer at a moment (unix ms), with a history entry Back closes. */
export function openChangesAt(ms: number) {
  if (Number.isFinite(ms) && ms > 0) {
    locationService.partial({ [CHANGES_AT_PARAM]: String(Math.round(ms)) });
  }
}

const CHANGES_LINK_TITLE = 'What changed around here';

/**
 * Data link on a chart's points: a click on a spike opens the "What changed" list at that
 * moment. A click meant for a new tab follows the URL, which opens the same list there.
 */
export function changesDataLink(): DataLink {
  return {
    title: CHANGES_LINK_TITLE,
    url: `\${__url.path:raw}\${__url.params:exclude:${CHANGES_AT_PARAM}}&${CHANGES_AT_PARAM}=\${__value.time}`,
    onClick: (event: DataLinkClickEvent) => {
      const e = event.e as (MouseEvent & { preventDefault?: () => void }) | undefined;
      if (opensElsewhere(e)) {
        return;
      }
      e?.preventDefault?.();
      openChangesAt(Number(event.replaceVariables?.('${__value.time}')));
    },
  };
}

/** Adds the "What changed around here" link to every time series panel of a scene. */
export function addChangesLinks(scene: SceneObject) {
  for (const obj of sceneGraph.findAllObjects(scene, (o) => o instanceof VizPanel)) {
    const panel = obj as VizPanel;
    if (panel.state.pluginId !== 'timeseries') {
      continue;
    }
    const fc = panel.state.fieldConfig ?? { defaults: {}, overrides: [] };
    const links = fc.defaults?.links ?? [];
    if (links.some((l) => l.title === CHANGES_LINK_TITLE)) {
      continue;
    }
    panel.setState({ fieldConfig: { ...fc, defaults: { ...fc.defaults, links: [...links, changesDataLink()] } } });
  }
}
