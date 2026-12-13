import { OrgRole } from '@grafana/data';
import { config, getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

/**
 * Whether the signed-in user may start a run. The backend refuses anyone below Editor in the
 * current org (requireEditor), so Investigate and "Explain this" are not offered to them.
 */
export function canRunInvestigation(): boolean {
  const role = config?.bootData?.user?.orgRole;
  return role === OrgRole.Editor || role === OrgRole.Admin;
}

export interface InvestigateStatus {
  available: boolean;
  model?: string;
}

/** Whether the AI investigation is configured. Any failure reads as unavailable. */
export async function getInvestigateStatus(): Promise<InvestigateStatus> {
  try {
    const res = await lastValueFrom(
      getBackendSrv().fetch<InvestigateStatus>({ url: `${BASE_URL}/investigate/status`, showErrorAlert: false })
    );
    return res.data ?? { available: false };
  } catch {
    return { available: false };
  }
}

export interface InvestigationUsage {
  input: number;
  output: number;
  cacheRead: number;
  cacheWrite: number;
}

export type InvestigationEvent =
  | { type: 'start'; model: string; rounds: number }
  | { type: 'progress'; round: number; text: string }
  | { type: 'tool_call'; round: number; id: string; name: string; input: unknown }
  | { type: 'tool_result'; round: number; id: string; name: string; ok: boolean; chars: number; preview: string }
  | { type: 'text'; round: number; text: string }
  | { type: 'done'; rounds: number; stopReason: string; usage: InvestigationUsage }
  | { type: 'error'; message: string };

const EVENT_TYPES = new Set(['start', 'progress', 'tool_call', 'tool_result', 'text', 'done', 'error']);

/**
 * Split a server-sent-events buffer into complete events and the unfinished remainder.
 * Comments (keep-alives) and unknown event types are dropped.
 */
export function parseSSE(buffer: string): { events: InvestigationEvent[]; rest: string } {
  const events: InvestigationEvent[] = [];
  const normalized = buffer.replace(/\r\n/g, '\n');
  const blocks = normalized.split('\n\n');
  const rest = blocks.pop() ?? '';
  for (const block of blocks) {
    let type = '';
    const data: string[] = [];
    for (const line of block.split('\n')) {
      if (line.startsWith('event:')) {
        type = line.slice(6).trim();
      } else if (line.startsWith('data:')) {
        data.push(line.slice(5).trimStart());
      }
    }
    if (!EVENT_TYPES.has(type) || data.length === 0) {
      continue;
    }
    try {
      events.push({ type, ...JSON.parse(data.join('\n')) } as InvestigationEvent);
    } catch {
      // A malformed event is skipped; the stream continues.
    }
  }
  return { events, rest };
}

/** The longest window a run may look at; the backend refuses a longer one (maxInvestigationWindow). */
export const MAX_INVESTIGATION_WINDOW_MS = 7 * 24 * 60 * 60 * 1000;

/**
 * The window a run looks at: the selected one, or its last 7 days when it is longer, since the
 * backend refuses anything over that. `clamped` says whether it was cut.
 */
export function investigationWindow(fromMs: number, toMs: number): { fromMs: number; toMs: number; clamped: boolean } {
  const to = Math.round(toMs);
  const from = Math.round(fromMs);
  const earliest = to - MAX_INVESTIGATION_WINDOW_MS;
  return from < earliest ? { fromMs: earliest, toMs: to, clamped: true } : { fromMs: from, toMs: to, clamped: false };
}

export interface InvestigateArgs {
  namespace: string;
  service: string;
  question: string;
  fromMs: number;
  toMs: number;
  environment?: string;
  /** What the user is looking at (a chart's summary, from "Explain this"). */
  focus?: string;
  /** Set when the question is about a dependency rather than the service. */
  dependency?: string;
}

/**
 * Run an investigation, calling onEvent for every event until the stream ends. Abort the
 * signal to stop it (the backend stops working when the connection closes). A stream that ends
 * without a done or error event was cut off (a restart, a proxy timeout) and rejects.
 */
export async function runInvestigation(
  args: InvestigateArgs,
  onEvent: (e: InvestigationEvent) => void,
  signal: AbortSignal
): Promise<void> {
  const ns = encodeURIComponent(args.namespace || '_');
  const range = investigationWindow(args.fromMs, args.toMs);
  const url = `${config.appSubUrl ?? ''}${BASE_URL}/services/${ns}/${encodeURIComponent(args.service)}/investigate`;
  const res = await fetch(url, {
    method: 'POST',
    credentials: 'same-origin',
    signal,
    headers: {
      'Content-Type': 'application/json',
      Accept: 'text/event-stream',
      'X-Grafana-Org-Id': String(config.bootData?.user?.orgId ?? ''),
    },
    body: JSON.stringify({
      question: args.question,
      from: range.fromMs,
      to: range.toMs,
      environment: args.environment ?? '',
      ...(args.focus ? { focus: args.focus } : {}),
      ...(args.dependency ? { dependency: args.dependency } : {}),
    }),
  });
  if (!res.ok || !res.body) {
    const text = (await res.text().catch(() => '')).trim();
    throw new Error(text || `The investigation could not start (HTTP ${res.status}).`);
  }
  let finished = false;
  const emit = (e: InvestigationEvent) => {
    if (e.type === 'done' || e.type === 'error') {
      finished = true;
    }
    onEvent(e);
  };
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  for (;;) {
    const { done, value } = await reader.read();
    if (done) {
      break;
    }
    buffer += decoder.decode(value, { stream: true });
    const parsed = parseSSE(buffer);
    buffer = parsed.rest;
    parsed.events.forEach(emit);
  }
  const tail = parseSSE(buffer + '\n\n');
  tail.events.forEach(emit);
  if (!finished) {
    // The backend always ends a run with done or error; a stream without either was cut off.
    throw new Error('The connection closed before the investigation finished. Start it again.');
  }
}
