import { EndpointTraceRow, EndpointTracesResponse } from '../../api/client';
import { formatMs } from './format';
import { partOfWindow } from './longRange';

/** Which requests a trace list shows: the newest, or the slowest in the window. */
export type TraceView = 'newest' | 'slowest';

export type TraceSortKey = 'date' | 'name' | 'duration' | 'method' | 'status' | 'calls' | 'error';
export type SortDir = 'asc' | 'desc';

export interface TraceSort {
  key: TraceSortKey;
  dir: SortDir;
}

export const TRACE_SORT_KEYS: TraceSortKey[] = ['date', 'name', 'duration', 'method', 'status', 'calls', 'error'];

/** Newest first for the newest list, slowest first for the slowest one. */
export function defaultTraceSort(view: TraceView): TraceSort {
  return view === 'slowest' ? { key: 'duration', dir: 'desc' } : { key: 'date', dir: 'desc' };
}

/** Text columns sort A to Z first; dates and numbers largest first. */
function firstDir(key: TraceSortKey): SortDir {
  return key === 'name' || key === 'method' || key === 'error' ? 'asc' : 'desc';
}

/** Clicking a column sorts by it; clicking the sorted column again reverses it. */
export function nextTraceSort(current: TraceSort, key: TraceSortKey): TraceSort {
  if (current.key === key) {
    return { key, dir: current.dir === 'asc' ? 'desc' : 'asc' };
  }
  return { key, dir: firstDir(key) };
}

/** A row's value in a column; undefined when it has none (no method, no HTTP code, no error). */
export function traceSortValue(row: EndpointTraceRow, key: TraceSortKey): number | string | undefined {
  switch (key) {
    case 'date':
      return row.startMs;
    case 'name':
      return row.name || undefined;
    case 'duration':
      return row.durationMs;
    case 'method':
      return row.method || undefined;
    case 'status': {
      const code = Number(row.statusCode);
      return row.statusCode && Number.isFinite(code) ? code : undefined;
    }
    case 'calls':
      return row.calls;
    case 'error':
      return row.message || (row.error ? 'error' : undefined);
  }
}

/** Orders two rows by a column. Rows without a value come last either way; ties go newest first. Pure. */
export function compareTraceRows(a: EndpointTraceRow, b: EndpointTraceRow, sort: TraceSort): number {
  const av = traceSortValue(a, sort.key);
  const bv = traceSortValue(b, sort.key);
  if (av === undefined || bv === undefined) {
    if (av !== bv) {
      return av === undefined ? 1 : -1;
    }
  } else {
    const c = typeof av === 'number' && typeof bv === 'number' ? av - bv : String(av).localeCompare(String(bv));
    if (c !== 0) {
      return sort.dir === 'asc' ? c : -c;
    }
  }
  return b.startMs - a.startMs || a.traceId.localeCompare(b.traceId);
}

export function sortTraceRows(rows: EndpointTraceRow[], sort: TraceSort): EndpointTraceRow[] {
  return [...rows].sort((a, b) => compareTraceRows(a, b, sort));
}

/** A trace list's view and sort in the URL: `<prefix>View`, `<prefix>Sort`, `<prefix>Dir`. */
export interface TraceListState {
  view: TraceView;
  sort: TraceSort;
}

export function readTraceListState(params: URLSearchParams, prefix: string): TraceListState {
  const view: TraceView = params.get(`${prefix}View`) === 'slowest' ? 'slowest' : 'newest';
  const def = defaultTraceSort(view);
  const rawKey = params.get(`${prefix}Sort`);
  const key = TRACE_SORT_KEYS.find((k) => k === rawKey) ?? def.key;
  const rawDir = params.get(`${prefix}Dir`);
  const dir: SortDir = rawDir === 'asc' || rawDir === 'desc' ? rawDir : key === def.key ? def.dir : firstDir(key);
  return { view, sort: { key, dir } };
}

/** The URL changes for a state, for one update; a value left at its default is removed. */
export function traceListStateParams(prefix: string, state: TraceListState): Record<string, string | null> {
  const def = defaultTraceSort(state.view);
  const keyDefault = state.sort.key === def.key;
  const dirDefault = state.sort.dir === (keyDefault ? def.dir : firstDir(state.sort.key));
  return {
    [`${prefix}View`]: state.view === 'slowest' ? 'slowest' : null,
    [`${prefix}Sort`]: keyDefault ? null : state.sort.key,
    [`${prefix}Dir`]: dirDefault ? null : state.sort.dir,
  };
}

/**
 * What a trace list shows, in a line: for the slowest list, whether its rows are the slowest in
 * the window or the slowest found; for either, the part of a long window the traces cover.
 * Null when there is nothing to add. Pure.
 */
export function traceListCaption(resp: EndpointTracesResponse, view: TraceView, fromMs: number): string | null {
  const part = partOfWindow(resp.from, resp.to, fromMs);
  const where = part ? `in the ${part} of the window` : 'in the window';
  const n = resp.traces.length;
  if (view === 'newest') {
    return part ? `The ${n} newest requests ${where}.` : null;
  }
  const s = resp.slowest;
  if (!s || n === 0) {
    return null;
  }
  if (s.complete) {
    return `The ${n} slowest requests ${where}.`;
  }
  return `The slowest of the newest requests over ${formatMs(s.overMs)} ${where}: more are that slow than one search returns.`;
}
