import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';
import { EndpointKind } from './client';

// Requests per pod, the latency distribution and the same window a week earlier
// (GET /services/{namespace}/{service}/traffic-shape). The fetch/param helpers mirror
// client.ts (they are module-private there); kept local like scorecard.ts and analytics.ts.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

/** One pod's requests over the window, from every request span. */
export interface TrafficPod {
  pod: string;
  version?: string;
  requests: number;
  errors: number;
  /** Requests per second while the pod served requests. */
  rate: number;
  /** Percent. */
  errorRate: number;
  p50Ms: number;
  p95Ms: number;
  p99Ms: number;
  firstSeen?: number;
  lastSeen?: number;
  active: boolean;
  /** Requests per bucket over the window. */
  buckets?: number[];
  /** How the pod stands out: 'latency', 'errors'. */
  outliers?: string[];
  /** The same, in words. */
  why?: string[];
}

/** Requests that took more than the previous bucket's bound and at most leMs. */
export interface LatencyBucket {
  leMs: number;
  count: number;
}

export interface LatencyDistribution {
  buckets: LatencyBucket[];
  total: number;
  p50Ms: number;
  p95Ms: number;
  p99Ms: number;
  /** Requests slower than overflowMs, the highest bucket of a span-metric histogram. */
  overflow?: number;
  overflowMs?: number;
}

export interface WeekNumbers {
  /** Share (0..1) of the window that has span metrics at all. */
  coverage: number;
  requests: number;
  errors: number;
  rate: number;
  errorRate: number;
  p50Ms: number;
  p95Ms: number;
  p99Ms: number;
}

/** The window and the same window 7 days earlier, both from span metrics. */
export interface WeekOverWeek {
  source: string;
  thisWeek: WeekNumbers;
  lastWeek: WeekNumbers;
  /** Span metrics cover clearly less of last week's window than of this one: no comparison. */
  partial?: boolean;
  failed?: boolean;
  note?: string;
}

export interface TrafficShapeResponse {
  mode: 'traceql' | 'unavailable';
  note?: string;
  podAttribute: string;
  pods: TrafficPod[];
  latency: LatencyDistribution;
  week?: WeekOverWeek;
  incomplete?: string[];
  bucketMs: number;
  /** Set when the pods cover only this part of a long window (and the latency is left out). */
  podsFrom?: number;
  podsTo?: number;
}

export interface TrafficShapeParams {
  namespace: string;
  service: string;
  /** The endpoint's span name; omitted for every request of the service. */
  name?: string;
  kind?: EndpointKind;
  fromMs: number;
  toMs: number;
  tracesUid: string;
  environment?: string;
}

/** The query string for a traffic-shape request; pure, for tests. Times go as unix seconds. */
export function trafficShapeQuery(p: TrafficShapeParams): Record<string, string> {
  const q: Record<string, string> = {
    from: String(Math.floor(p.fromMs / 1000)),
    to: String(Math.floor(p.toMs / 1000)),
    tracesUid: p.tracesUid,
  };
  if (p.name) {
    q.name = p.name;
    q.kind = p.kind ?? 'server';
  }
  if (p.environment) {
    q.environment = p.environment;
  }
  return q;
}

export async function getTrafficShape(p: TrafficShapeParams): Promise<TrafficShapeResponse> {
  const path = `/services/${encodeURIComponent(p.namespace || '_')}/${encodeURIComponent(p.service)}/traffic-shape`;
  const url = `${BASE_URL}${path}?${new URLSearchParams(trafficShapeQuery(p)).toString()}`;
  const response = await lastValueFrom(getBackendSrv().fetch<TrafficShapeResponse>({ url, method: 'GET' }));
  return response.data;
}
