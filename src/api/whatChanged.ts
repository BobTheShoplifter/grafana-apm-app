import type { FaultyDeploy } from './faultyDeploys';
import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

// What changed around a service or in a namespace: deploys, rollouts, scaling, restarts, node
// changes, Kubernetes Warning events, ConfigMap edits and Argo CD syncs (backend whatchanged.go).
// The fetch/param helpers mirror client.ts (module-private there), as changes.ts does.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

function nsParam(namespace: string): string {
  return encodeURIComponent(namespace || '_');
}

async function fetchResource<T>(path: string, params: Record<string, string>): Promise<T> {
  const url = `${BASE_URL}${path}?${new URLSearchParams(params).toString()}`;
  const response = await lastValueFrom(getBackendSrv().fetch<T>({ url, method: 'GET' }));
  return response.data;
}

/** The kinds of change, in the legend's order. */
export const TRACKED_CHANGE_KINDS = [
  'deploy',
  'config',
  'rollout',
  'scaling',
  'restart',
  'node',
  'event',
  'security',
  'sync',
] as const;

export type TrackedChangeKind = (typeof TRACKED_CHANGE_KINDS)[number];

/** Whose object changed: the service's own, a node its pods ran on, or something else in the namespace. */
export type TrackedChangeScope = 'service' | 'node' | 'namespace';

/** One change. */
export interface TrackedChange {
  /** Unix seconds. */
  time: number;
  /** When set, the change happened in the `approx` seconds up to `time`. */
  approx?: number;
  kind: TrackedChangeKind;
  scope: TrackedChangeScope;
  /** The workload (service) it belongs to, when known. */
  workload?: string;
  /** The pod, ReplicaSet, node, ConfigMap or Argo CD app. */
  object?: string;
  title: string;
  detail?: string;
  severity: 'info' | 'warning' | 'critical';
  /** How many of the same change the entry stands for. */
  count?: number;
  /** The data it came from. Deploy markers draw the `replicasets` ones. */
  source: 'replicasets' | 'kube-state-metrics' | 'argo-rollouts' | 'argocd' | 'kubernetes-events' | 'falco';
  /** A deploy's version (its image tag). */
  version?: string;
  /** Set on the deploy that looks like it broke the service. */
  faulty?: FaultyDeploy;
}

/** Whether the data behind one kind of change exists. */
export interface TrackedChangeSource {
  kind: TrackedChangeKind;
  available: boolean;
  source: string;
  note?: string;
}

export interface TrackedChangesResponse {
  from: number;
  to: number;
  /** Seconds between the query's points: a change between two is placed at the later one. */
  step: number;
  /** Oldest first. */
  changes: TrackedChange[];
  sources: TrackedChangeSource[];
  /** Sources whose query failed: their changes are missing, not absent. */
  incomplete?: string[];
  eventsTruncated?: boolean;
  /** Unix seconds: Warning events were read from then on only. */
  eventsFrom?: number;
}

function changeParams(fromMs: number, toMs: number, environment?: string): Record<string, string> {
  const params: Record<string, string> = {
    from: String(Math.floor(fromMs / 1000)),
    to: String(Math.floor(toMs / 1000)),
  };
  if (environment) {
    params.environment = environment;
  }
  return params;
}

/** What changed around a service: its own changes, its namespace's and its pods' nodes'. */
export function getServiceChanges(
  namespace: string,
  service: string,
  fromMs: number,
  toMs: number,
  environment?: string
): Promise<TrackedChangesResponse> {
  return fetchResource(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/changes`,
    changeParams(fromMs, toMs, environment)
  );
}

/** What changed in a namespace, every workload's. */
export function getNamespaceChanges(
  namespace: string,
  fromMs: number,
  toMs: number,
  environment?: string
): Promise<TrackedChangesResponse> {
  return fetchResource(`/namespaces/${encodeURIComponent(namespace)}/changes`, changeParams(fromMs, toMs, environment));
}
