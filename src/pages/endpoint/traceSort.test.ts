import { EndpointTraceRow, EndpointTracesResponse } from '../../api/client';
import {
  compareTraceRows,
  defaultTraceSort,
  nextTraceSort,
  readTraceListState,
  sortTraceRows,
  traceListCaption,
  traceListStateParams,
  TraceListState,
} from './traceSort';

const row = (id: string, over: Partial<EndpointTraceRow> = {}): EndpointTraceRow => ({
  traceId: id,
  spanId: `s${id}`,
  name: 'GET /a',
  startMs: 1_000,
  durationMs: 10,
  error: false,
  calls: 0,
  breakdown: [],
  ...over,
});

const ids = (rows: EndpointTraceRow[]) => rows.map((r) => r.traceId);

describe('sortTraceRows', () => {
  const rows = [
    row('a', { startMs: 3_000, durationMs: 5, method: 'POST', statusCode: '200', calls: 2, name: 'POST /pay' }),
    row('b', { startMs: 1_000, durationMs: 900, statusCode: '500', error: true, message: 'timeout', name: 'GET /b' }),
    row('c', { startMs: 2_000, durationMs: 40, method: 'GET', statusCode: '404', calls: 11, name: 'GET /a' }),
  ];

  it('sorts numbers by value, not as text', () => {
    expect(ids(sortTraceRows(rows, { key: 'duration', dir: 'desc' }))).toEqual(['b', 'c', 'a']);
    expect(ids(sortTraceRows(rows, { key: 'duration', dir: 'asc' }))).toEqual(['a', 'c', 'b']);
    // 11 calls sort above 2 (as text "11" < "2").
    expect(ids(sortTraceRows(rows, { key: 'calls', dir: 'desc' }))).toEqual(['c', 'a', 'b']);
    expect(ids(sortTraceRows(rows, { key: 'date', dir: 'desc' }))).toEqual(['a', 'c', 'b']);
    expect(ids(sortTraceRows(rows, { key: 'status', dir: 'desc' }))).toEqual(['b', 'c', 'a']);
  });

  it('sorts strings alphabetically', () => {
    expect(ids(sortTraceRows(rows, { key: 'name', dir: 'asc' }))).toEqual(['c', 'b', 'a']);
    expect(ids(sortTraceRows(rows, { key: 'name', dir: 'desc' }))).toEqual(['a', 'b', 'c']);
  });

  it('puts rows without a value last in either direction', () => {
    // b has no method; a and b no error / c no error.
    expect(ids(sortTraceRows(rows, { key: 'method', dir: 'asc' }))).toEqual(['c', 'a', 'b']);
    expect(ids(sortTraceRows(rows, { key: 'method', dir: 'desc' }))).toEqual(['a', 'c', 'b']);
    expect(ids(sortTraceRows(rows, { key: 'error', dir: 'asc' }))[0]).toBe('b');
    expect(ids(sortTraceRows(rows, { key: 'error', dir: 'desc' }))[0]).toBe('b');
    const noCode = [row('x', { statusCode: '' }), row('y', { statusCode: '200' }), row('z', { statusCode: 'abc' })];
    expect(ids(sortTraceRows(noCode, { key: 'status', dir: 'asc' }))[0]).toBe('y');
    expect(ids(sortTraceRows(noCode, { key: 'status', dir: 'desc' }))[0]).toBe('y');
  });

  it('breaks ties newest first, then by trace id', () => {
    const tied = [row('b', { startMs: 1 }), row('a', { startMs: 1 }), row('c', { startMs: 2 })];
    expect(ids(sortTraceRows(tied, { key: 'duration', dir: 'desc' }))).toEqual(['c', 'a', 'b']);
    expect(compareTraceRows(tied[0], tied[0], { key: 'calls', dir: 'asc' })).toBe(0);
  });

  it('flips the sorted column, and starts a new one in its natural direction', () => {
    const date = defaultTraceSort('newest');
    expect(date).toEqual({ key: 'date', dir: 'desc' });
    expect(nextTraceSort(date, 'date')).toEqual({ key: 'date', dir: 'asc' });
    expect(nextTraceSort(date, 'name')).toEqual({ key: 'name', dir: 'asc' });
    expect(nextTraceSort(date, 'calls')).toEqual({ key: 'calls', dir: 'desc' });
    expect(defaultTraceSort('slowest')).toEqual({ key: 'duration', dir: 'desc' });
  });
});

describe('trace list state in the URL', () => {
  const roundTrip = (state: TraceListState) => {
    const params = new URLSearchParams('from=now-1h&seSort=p95Ms');
    for (const [k, v] of Object.entries(traceListStateParams('tr', state))) {
      if (v === null) {
        params.delete(k);
      } else {
        params.set(k, v);
      }
    }
    return { params, back: readTraceListState(params, 'tr') };
  };

  it('reads back every view and sort it writes', () => {
    for (const view of ['newest', 'slowest'] as const) {
      for (const key of ['date', 'name', 'duration', 'method', 'status', 'calls', 'error'] as const) {
        for (const dir of ['asc', 'desc'] as const) {
          const state = { view, sort: { key, dir } };
          expect(roundTrip(state).back).toEqual(state);
        }
      }
    }
  });

  it('keeps defaults out of the URL and leaves other params alone', () => {
    expect(roundTrip({ view: 'newest', sort: { key: 'date', dir: 'desc' } }).params.toString()).toBe(
      'from=now-1h&seSort=p95Ms'
    );
    expect(roundTrip({ view: 'slowest', sort: { key: 'duration', dir: 'desc' } }).params.toString()).toBe(
      'from=now-1h&seSort=p95Ms&trView=slowest'
    );
    expect(roundTrip({ view: 'newest', sort: { key: 'calls', dir: 'asc' } }).params.toString()).toBe(
      'from=now-1h&seSort=p95Ms&trSort=calls&trDir=asc'
    );
  });

  it('falls back to the view default for a value it does not know', () => {
    expect(readTraceListState(new URLSearchParams('trView=x&trSort=bogus&trDir=up'), 'tr')).toEqual({
      view: 'newest',
      sort: { key: 'date', dir: 'desc' },
    });
    expect(readTraceListState(new URLSearchParams('etView=slowest&trSort=calls'), 'et')).toEqual({
      view: 'slowest',
      sort: { key: 'duration', dir: 'desc' },
    });
  });
});

describe('traceListCaption', () => {
  const day = 24 * 3600_000;
  const resp = (over: Partial<EndpointTracesResponse>): EndpointTracesResponse => ({
    mode: 'traceql',
    points: [],
    traces: [row('a'), row('b')],
    ...over,
  });

  it('says whether the slowest list is complete, and which part of a long window it covers', () => {
    expect(traceListCaption(resp({ slowest: { overMs: 900, complete: true } }), 'slowest', 0)).toBe(
      'The 2 slowest requests in the window.'
    );
    expect(
      traceListCaption(resp({ slowest: { overMs: 1500, complete: false }, from: 6 * day, to: 7 * day }), 'slowest', 0)
    ).toBe(
      'The slowest of the newest requests over 1.50s in the last 24 h of the window: more are that slow than one search returns.'
    );
  });

  it('adds nothing to a newest list over the whole window', () => {
    expect(traceListCaption(resp({}), 'newest', 0)).toBeNull();
    expect(traceListCaption(resp({ from: 6 * day, to: 7 * day }), 'newest', 0)).toBe(
      'The 2 newest requests in the last 24 h of the window.'
    );
    expect(traceListCaption(resp({ traces: [] }), 'slowest', 0)).toBeNull();
  });
});
