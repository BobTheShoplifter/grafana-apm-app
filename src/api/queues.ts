import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';
import { ChartSeries, EndpointTracesResponse, TraceListOrder } from './client';

// The Queues page and a queue's page (pkg/plugin/queues*.go). The fetch/param helpers mirror
// client.ts (module-private there), as jobs.ts does.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

async function fetchResource<T>(path: string, params?: Record<string, string>): Promise<T> {
  const url = params ? `${BASE_URL}${path}?${new URLSearchParams(params).toString()}` : `${BASE_URL}${path}`;
  const response = await lastValueFrom(getBackendSrv().fetch<T>({ url, method: 'GET' }));
  return response.data;
}

function timeParams(from: number, to: number): Record<string, string> {
  return { from: String(Math.floor(from / 1000)), to: String(Math.floor(to / 1000)) };
}

export type QueueKind = 'queue' | 'exchange';
export type QueueStateKind = 'no-consumers' | 'backlog-growing' | 'errors' | 'dead-letters';
/** A queue holding another's failed (dead-letter) or delayed (retry) messages, by its name. */
export type QueueRole = 'dead-letter' | 'retry';
export type QueueSeverity = 'critical' | 'warning' | 'info';

/** A service publishing to or consuming from a queue. */
export interface QueueService {
  service: string;
  namespace?: string;
  /** The span name, e.g. "publish orders" or "orders process". */
  operation: string;
  /** Spans per second over the window; count in the window. */
  rate: number;
  count: number;
  errors: number;
  errorRate: number;
  /** A consumer's processing time p95 (ms). */
  p95Ms?: number;
  /** The exchange a producer publishes through, and the share of its traced messages that reached this queue. */
  via?: string;
  share?: number;
}

export interface QueueBrokerInstance {
  broker: string;
  vhost?: string;
  ready: number;
  unacked: number;
  backlog: number;
  consumers: number;
  consumersSeen: number;
  /** The broker reports no consumer count for the queue (its gauge isn't scraped): consumers is 0 for want of one. */
  consumersUnknown?: boolean;
  oldestAgeSec?: number;
  growing: boolean;
  /** False when the broker's metrics could not be tied to the environment asked for. */
  scoped: boolean;
}

export interface QueueBroker {
  ready: number;
  unacked: number;
  backlog: number;
  consumers: number;
  consumersSeen: number;
  /** An instance's consumer count is unknown, so consumers counts the others only. */
  consumersUnknown?: boolean;
  oldestAgeSec?: number;
  growing: boolean;
  /** ready + unacked at the end of each bucket. */
  backlogSeries: Array<number | null>;
  instances: QueueBrokerInstance[];
}

export interface QueueState {
  kind: QueueStateKind;
  severity: QueueSeverity;
  detail: string;
}

/** From producer/consumer span pairs in sampled traces. */
export interface QueueTimeInQueue {
  p50Ms: number;
  p95Ms: number;
  maxMs: number;
  samples: number;
}

export interface QueueRow {
  system: string;
  name: string;
  kind: QueueKind;
  publishRate: number;
  published: number;
  /** The publish rate splits a producer's rate between queues by sampled traces. */
  publishEstimated?: boolean;
  processRate: number;
  processed: number;
  processErrors: number;
  /** Percent. */
  processErrorRate: number;
  processP50Ms: number;
  processP95Ms: number;
  producers: QueueService[];
  consumers: QueueService[];
  /** Per second per bucket of the response's times. */
  publishSeries: number[];
  processSeries: number[];
  broker?: QueueBroker;
  timeInQueue?: QueueTimeInQueue;
  states: QueueState[];
  role?: QueueRole;
  /** The queue a dead-letter or retry queue serves. */
  source?: string;
}

/** A queue tied to another by name: the one it serves, or its dead-letter and retry queues. */
export interface QueueRelated {
  name: string;
  /** Absent for the queue the others serve. */
  role?: QueueRole;
  backlog?: number;
  states: QueueState[];
}

export type BrokerScope = '' | 'all' | 'environment' | 'unscoped';

export interface QueuesResponse {
  queues: QueueRow[];
  times: number[];
  seconds: number[];
  stepMs: number;
  brokerScope: BrokerScope;
  note?: string;
  incomplete?: string[];
}

export interface QueueLinkPatch {
  system: string;
  name: string;
  kind: QueueKind;
  timeInQueue?: QueueTimeInQueue;
  producers?: QueueService[];
  publishRate?: number;
  publishEstimated?: boolean;
  routingKeys?: string[];
  routesTo?: string[];
  folded?: boolean;
}

export interface QueueLinksResponse {
  mode: 'traces' | 'unavailable';
  note?: string;
  from: number;
  to: number;
  traces: number;
  pairs: number;
  patches: QueueLinkPatch[];
  /**
   * Some of the trace searches did not answer: the sample misses their part, so a queue without
   * a pair may have pairs there. Absent when every search answered.
   */
  partial?: boolean;
}

export interface ServiceQueuesResponse {
  consumes: QueueRow[];
  produces: QueueRow[];
  times: number[];
  seconds: number[];
  brokerScope: BrokerScope;
  incomplete?: string[];
}

export interface QueueTimeline {
  times: number[];
  seconds: number[];
  /** Messages per second; null where no producer is known. */
  publish: Array<number | null>;
  process: number[];
  processErrors: number[];
  /** p50 and p95 in ms, named "0.5" and "0.95". */
  latency: ChartSeries[];
  ready: Array<number | null>;
  unacked: Array<number | null>;
  consumers: Array<number | null>;
  /** p50 and p95 in ms of the sampled messages published in each bucket. */
  timeInQueue: ChartSeries[];
  timeInQueueSamples: number[];
}

export interface QueueTraceSample {
  mode: 'traces' | 'unavailable';
  note?: string;
  from?: number;
  to?: number;
  traces: number;
  pairs: number;
}

export interface QueueDetailResponse {
  found: boolean;
  queue: QueueRow;
  timeline: QueueTimeline;
  stepMs: number;
  brokerScope: BrokerScope;
  traces: QueueTraceSample;
  routingKeys?: string[];
  routesTo?: string[];
  related?: QueueRelated[];
  note?: string;
  incomplete?: string[];
}

function envParam(environment?: string): Record<string, string> {
  return environment ? { environment } : {};
}

/**
 * A queue's system or name as one URL path segment. Grafana decodes %2F before it routes, in the
 * page URL and in the plugin's resource path alike, so a raw "/" (Socket.IO namespaces such as
 * "/recent-bets") split the segment and the page or request 404ed. "~" escapes it instead: "/" is
 * "~2F" and "~" itself "~7E". The backend reverses it (unescapeQueueSegment).
 */
export function queueSegment(value: string): string {
  return encodeURIComponent(value.replace(/~/g, '~7E').replace(/\//g, '~2F'));
}

/** queueSegment's reverse, for a route param react-router has already URI-decoded. */
export function parseQueueSegment(segment: string): string {
  return segment.replace(/~(2F|7E)/gi, (_, code: string) => (code.toUpperCase() === '2F' ? '/' : '~'));
}

/** A queue's API path: its system ("_" for none) and name. */
function queuePath(system: string, name: string): string {
  return `/queues/${queueSegment(system || '_')}/${queueSegment(name)}`;
}

export async function getQueues(from: number, to: number, environment?: string): Promise<QueuesResponse> {
  return fetchResource<QueuesResponse>('/queues', { ...timeParams(from, to), ...envParam(environment) });
}

export async function getQueueLinks(
  from: number,
  to: number,
  tracesUid: string,
  environment?: string
): Promise<QueueLinksResponse> {
  return fetchResource<QueueLinksResponse>('/queues/links', {
    ...timeParams(from, to),
    tracesUid,
    ...envParam(environment),
  });
}

export async function getServiceQueues(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<ServiceQueuesResponse> {
  return fetchResource<ServiceQueuesResponse>(
    `/services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}/queues`,
    { ...timeParams(from, to), ...envParam(environment) }
  );
}

export async function getQueueDetail(
  system: string,
  name: string,
  kind: QueueKind,
  from: number,
  to: number,
  tracesUid?: string,
  environment?: string
): Promise<QueueDetailResponse> {
  return fetchResource<QueueDetailResponse>(queuePath(system, name), {
    ...timeParams(from, to),
    ...(kind === 'exchange' ? { kind } : {}),
    ...(tracesUid ? { tracesUid } : {}),
    ...envParam(environment),
  });
}

export async function getQueueTraces(
  system: string,
  name: string,
  kind: QueueKind,
  from: number,
  to: number,
  tracesUid: string,
  status?: 'error',
  order?: TraceListOrder,
  environment?: string
): Promise<EndpointTracesResponse> {
  return fetchResource<EndpointTracesResponse>(`${queuePath(system, name)}/traces`, {
    ...timeParams(from, to),
    tracesUid,
    ...(kind === 'exchange' ? { kind } : {}),
    ...(status ? { status } : {}),
    ...(order?.order ? { order: order.order } : {}),
    ...(order?.minMs ? { minMs: String(order.minMs) } : {}),
    ...envParam(environment),
  });
}
