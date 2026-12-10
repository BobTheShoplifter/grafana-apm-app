import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

// A service's jobs and handlers other than HTTP (pkg/plugin/servicehandlers.go): cron jobs,
// WebSocket, RPC, RabbitMQ, event and queue handlers, from the nestjs_handler_* counters. The
// fetch/param helpers mirror client.ts (module-private there), as jobs.ts and queues.ts do.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

async function fetchResource<T>(path: string, params?: Record<string, string>): Promise<T> {
  const url = params ? `${BASE_URL}${path}?${new URLSearchParams(params).toString()}` : `${BASE_URL}${path}`;
  const response = await lastValueFrom(getBackendSrv().fetch<T>({ url, method: 'GET' }));
  return response.data;
}

function timeParams(from: number, to: number): Record<string, string> {
  return { from: String(Math.floor(from / 1000)), to: String(Math.floor(to / 1000)) };
}

/** cron, ws, rpc, rmq, event or queue. */
export type HandlerType = string;

/** One entry point: a (type, controller, handler) over the window. */
export interface HandlerRow {
  type: HandlerType;
  controller: string;
  handler: string;
  /** "Controller.handler", for display. */
  name: string;
  /** Calls in the window, every outcome. */
  calls: number;
  /** Calls per second over the window. */
  rate: number;
  /** Calls with outcome="error". */
  errors: number;
  /** Calls with outcome="rejected": expected client errors, not counted as errors. */
  rejected: number;
  /** errors as a percentage of calls. */
  errorRate: number;
  p50Ms: number;
  p95Ms: number;
  p99Ms: number;
  /** The histogram's highest finite bucket: a percentile there means at least. */
  latencyCapMs?: number;
}

/** An exception type thrown by one type of handler (the counter has no handler label). */
export interface HandlerException {
  type: HandlerType;
  exception: string;
  /** Counted by the instrumentation as an expected client error. */
  expected: boolean;
  count: number;
}

export interface ServiceHandlersResponse {
  /** Empty when the service exports no nestjs_handler_* series in the window. */
  handlers: HandlerRow[];
  exceptions: HandlerException[];
  /** The time the counts cover. */
  windowSeconds: number;
  /** Parts the metrics store did not answer: latency, exceptions. */
  incomplete?: string[];
}

export async function getServiceHandlers(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<ServiceHandlersResponse> {
  const params = timeParams(from, to);
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<ServiceHandlersResponse>(
    `/services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}/handlers`,
    params
  );
}

const TYPE_LABELS: Record<string, string> = {
  cron: 'Cron',
  ws: 'WebSocket',
  rpc: 'RPC',
  rmq: 'RabbitMQ',
  event: 'Event',
  queue: 'Queue',
};

/** A handler type as the UI names it: Cron, WebSocket, RPC, RabbitMQ, Event, Queue. */
export function handlerTypeLabel(type: HandlerType): string {
  return TYPE_LABELS[type] ?? (type || 'Other');
}
