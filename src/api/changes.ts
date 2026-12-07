import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

// What changed for a service (anomaly flags) and deployment comparisons. The fetch/param
// helpers mirror client.ts (module-private there); kept local to avoid widening client.ts's
// exported surface (precedent: analytics.ts, jobs.ts).

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

function nsParam(namespace: string): string {
  return encodeURIComponent(namespace || '_');
}

async function fetchResource<T>(path: string, params: Record<string, string>): Promise<T> {
  const url = `${BASE_URL}${path}?${new URLSearchParams(params).toString()}`;
  const response = await lastValueFrom(getBackendSrv().fetch<T>({ url, method: 'GET' }));
  return response.data;
}

export type ChangeKind = 'latency' | 'errors' | 'traffic' | 'new_error';
export type ChangeSeverity = 'critical' | 'warning' | 'info';

/** One finding: "p95 is 3.1× last week", "Errors up since 1.42.0", "New error type: X". */
export interface ChangeFlag {
  kind: ChangeKind;
  scope: 'service' | 'endpoint';
  /** What the window is compared with; `history` is the hours before it (new error types). */
  baseline: 'last_week' | 'deploy' | 'history';
  severity: ChangeSeverity;
  title: string;
  detail: string;
  /** ms for latency, % for errors, requests for traffic, occurrences for a new error type. */
  current: number;
  previous: number;
  endpoint?: string;
  endpointKind?: 'server' | 'consumer';
  errorType?: string;
  /** The deploy the flag is relative to. */
  version?: string;
  deployedAt?: number;
}

/** A deploy: a version first serving requests, or a new ReplicaSet when spans carry no version. */
export interface DeployEvent {
  version?: string;
  previous?: string;
  /** Unix ms. */
  at: number;
  source: 'version' | 'replicaset';
}

export interface ChangeWindowSummary {
  key: 'current' | 'last_week' | 'before_deploy' | 'since_deploy';
  from: number;
  to: number;
  requests: number;
  errorRate: number;
  p50Ms: number;
  p95Ms: number;
  p99Ms: number;
}

export interface ServiceChangesResponse {
  /** Most important first; empty when nothing changed. */
  flags: ChangeFlag[];
  /** Too little traffic in the window to compare. */
  quiet?: boolean;
  lastWeekChecked: boolean;
  deploy?: DeployEvent;
  deployChecked: boolean;
  errorTypesChecked: boolean;
  /** Set when new error types were looked for in part of the window only ("the last 24 hours"). */
  errorTypesWindow?: string;
  /** Span metrics cover clearly less of last week's hours (lastWeekCoverage, 0..1): not compared. */
  lastWeekPartial?: boolean;
  lastWeekCoverage?: number;
  windows: ChangeWindowSummary[];
  /** Comparisons whose queries failed. */
  incomplete?: string[];
}

export async function getServiceChanges(
  namespace: string,
  service: string,
  from: number,
  to: number,
  tracesUid?: string,
  environment?: string
): Promise<ServiceChangesResponse> {
  return fetchResource<ServiceChangesResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/anomalies`,
    {
      from: String(Math.floor(from / 1000)),
      to: String(Math.floor(to / 1000)),
      ...(tracesUid ? { tracesUid } : {}),
      ...(environment ? { environment } : {}),
    }
  );
}

export interface DeploySide {
  from: number;
  to: number;
  requests: number;
  rate: number;
  errors: number;
  errorRate: number;
  p50Ms: number;
  p95Ms: number;
  p99Ms: number;
}

export interface EndpointChange {
  name: string;
  kind: 'server' | 'consumer';
  beforeRequests: number;
  afterRequests: number;
  beforeErrorRate: number;
  afterErrorRate: number;
  beforeP95Ms: number;
  afterP95Ms: number;
}

export interface ErrorTypeChange {
  type: string;
  /** The span name with most of the occurrences after the deploy. */
  where?: string;
  before: number;
  after: number;
  /** Not seen in the day before the deploy. */
  new: boolean;
}

export interface DeploymentComparison {
  mode: 'ok' | 'unavailable';
  note?: string;
  version: string;
  previous?: string;
  deployedAt?: number;
  windowSec?: number;
  /** Share (0..1) of the requests after the deploy that the version served. */
  versionShare: number;
  before: DeploySide;
  after: DeploySide;
  regressions: EndpointChange[];
  improvements: EndpointChange[];
  errorTypes: ErrorTypeChange[];
  /** False when the traces do not reach back before the deploy. */
  errorTypesChecked: boolean;
  incomplete?: string[];
}

export async function getDeploymentComparison(
  namespace: string,
  service: string,
  version: string,
  windowSec: number,
  tracesUid: string,
  environment?: string
): Promise<DeploymentComparison> {
  return fetchResource<DeploymentComparison>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/deployments/compare`,
    {
      version,
      window: String(windowSec),
      tracesUid,
      ...(environment ? { environment } : {}),
    }
  );
}
