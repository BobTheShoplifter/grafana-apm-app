import { DataFrame, Field } from '@grafana/data';
import { locationService } from '@grafana/runtime';
import { SPAN_ID_PARAM, TRACE_ID_PARAM, TRACE_VIEW_PARAM, validSpanId, validTraceId } from '../TraceDrawer/traceLinks';

/**
 * A request's profile: the flame graph of the process that served it, over the request's time.
 * Spans carry no profile id, so it cannot be cut down to one request; what can be narrowed is
 * the service, the pod and the time.
 */

/** The trace drawer's view that shows the request's profile. */
export const PROFILE_VIEW = 'profile';

/**
 * Padding on each side of a request. Profilers push about once a minute (Node's SDK every 60s,
 * Go scrapes every 15-30s), and a profile's timestamp can mark either end of the minute it
 * covers, so a minute either side always includes the profiles the request ran in.
 */
export const PROFILE_PAD_MS = 60_000;

export interface RequestProfileTarget {
  service: string;
  namespace?: string;
  pod?: string;
  version?: string;
  spanName?: string;
  startMs: number;
  durationMs: number;
}

/** The window a request's profile covers: the request plus PROFILE_PAD_MS each side, whole seconds. */
export function profileWindow(startMs: number, durationMs: number): { fromMs: number; toMs: number } {
  const from = Math.floor((startMs - PROFILE_PAD_MS) / 1000) * 1000;
  const to = Math.ceil((startMs + Math.max(0, durationMs) + PROFILE_PAD_MS) / 1000) * 1000;
  return { fromMs: from, toMs: to };
}

function field(frame: DataFrame, name: string): Field | undefined {
  return frame.fields.find((f) => f.name === name);
}

/** A span's resource attribute from the trace frame's `serviceTags` ([{key, value}]). */
function tag(tags: unknown, key: string): string {
  if (!Array.isArray(tags)) {
    return '';
  }
  const hit = tags.find((t) => t && typeof t === 'object' && (t as { key?: unknown }).key === key) as
    { value?: unknown } | undefined;
  return hit?.value === undefined || hit.value === null ? '' : String(hit.value);
}

/**
 * Who served the request, and when, from a Tempo trace frame (one row per span): the focused
 * span when there is one, else the root, else the earliest span (a partial trace).
 */
export function profileTargetFromTrace(
  frame: DataFrame | undefined,
  spanId?: string
): RequestProfileTarget | undefined {
  if (!frame || frame.length === 0) {
    return undefined;
  }
  const ids = field(frame, 'spanID')?.values;
  const parents = field(frame, 'parentSpanID')?.values;
  const services = field(frame, 'serviceName')?.values;
  const tags = field(frame, 'serviceTags')?.values;
  const starts = field(frame, 'startTime')?.values;
  const durations = field(frame, 'duration')?.values;
  const names = field(frame, 'operationName')?.values;
  if (!services || !starts || !durations) {
    return undefined;
  }
  let row = spanId && ids ? ids.findIndex((id) => String(id).toLowerCase() === spanId.toLowerCase()) : -1;
  if (row < 0 && parents) {
    row = parents.findIndex((p) => !p);
  }
  if (row < 0) {
    row = 0;
    for (let i = 1; i < frame.length; i++) {
      if (Number(starts[i]) < Number(starts[row])) {
        row = i;
      }
    }
  }
  const service = String(services[row] ?? '');
  const startMs = Number(starts[row]);
  if (!service || !isFinite(startMs)) {
    return undefined;
  }
  return {
    service,
    namespace: tag(tags?.[row], 'service.namespace') || undefined,
    pod: tag(tags?.[row], 'k8s.pod.name') || undefined,
    version: tag(tags?.[row], 'service.version') || undefined,
    spanName: names ? String(names[row] ?? '') : undefined,
    startMs,
    durationMs: Number(durations[row]) || 0,
  };
}

/** Opens the trace drawer on a request's profile. One URL update, so Back closes it. */
export function openRequestProfile(traceId: string, spanId?: string): void {
  const id = validTraceId(traceId);
  if (!id) {
    return;
  }
  locationService.partial({
    [TRACE_ID_PARAM]: id,
    [SPAN_ID_PARAM]: validSpanId(spanId) || null,
    [TRACE_VIEW_PARAM]: PROFILE_VIEW,
  });
}
