import { OrgRole } from '@grafana/data';
import { config } from '@grafana/runtime';
import {
  canRunInvestigation,
  investigationWindow,
  MAX_INVESTIGATION_WINDOW_MS,
  parseSSE,
  runInvestigation,
} from './investigate';

describe('canRunInvestigation', () => {
  const user = config.bootData.user;
  const before = user.orgRole;
  afterEach(() => {
    user.orgRole = before;
  });

  it.each([
    [OrgRole.Admin, true],
    [OrgRole.Editor, true],
    [OrgRole.Viewer, false],
    [OrgRole.None, false],
    ['' as const, false],
  ])('org role %p may run: %p', (role, want) => {
    user.orgRole = role;
    expect(canRunInvestigation()).toBe(want);
  });
});

describe('parseSSE', () => {
  it('returns complete events and keeps the unfinished tail', () => {
    const { events, rest } = parseSSE(
      'event: start\ndata: {"model":"m","rounds":12}\n\nevent: text\ndata: {"round":1,"text":"hel'
    );
    expect(events).toEqual([{ type: 'start', model: 'm', rounds: 12 }]);
    expect(rest).toBe('event: text\ndata: {"round":1,"text":"hel');
  });

  it('drops keep-alive comments and unknown event types', () => {
    const { events } = parseSSE(': keep-alive\n\nevent: other\ndata: {}\n\nevent: done\ndata: {"rounds":2}\n\n');
    expect(events).toEqual([{ type: 'done', rounds: 2 }]);
  });

  it('handles CRLF line endings and skips malformed JSON', () => {
    const { events } = parseSSE(
      'event: error\r\ndata: {"message":"boom"}\r\n\r\nevent: text\r\ndata: {not json}\r\n\r\n'
    );
    expect(events).toEqual([{ type: 'error', message: 'boom' }]);
  });

  it('reassembles an event split across chunks', () => {
    const first = parseSSE('event: tool_call\ndata: {"round":1,"id":"t1",');
    expect(first.events).toEqual([]);
    const second = parseSSE(first.rest + '"name":"query_logs","input":{}}\n\n');
    expect(second.events).toEqual([{ type: 'tool_call', round: 1, id: 't1', name: 'query_logs', input: {} }]);
  });
});

const DAY = 24 * 60 * 60 * 1000;

describe('investigationWindow', () => {
  const to = Date.UTC(2026, 11, 13, 12, 0, 0);

  it('keeps a window of up to 7 days', () => {
    expect(investigationWindow(to - DAY, to)).toEqual({ fromMs: to - DAY, toMs: to, clamped: false });
    expect(investigationWindow(to - 7 * DAY, to)).toEqual({ fromMs: to - 7 * DAY, toMs: to, clamped: false });
  });

  it('cuts a longer window to its last 7 days', () => {
    expect(investigationWindow(to - 30 * DAY, to)).toEqual({ fromMs: to - 7 * DAY, toMs: to, clamped: true });
    expect(investigationWindow(to - 7 * DAY - 1, to).fromMs).toBe(to - MAX_INVESTIGATION_WINDOW_MS);
  });
});

/** A fetch Response whose body streams the given chunks. */
function streamResponse(chunks: string[]) {
  const encoder = new TextEncoder();
  let i = 0;
  return {
    ok: true,
    status: 200,
    text: async () => '',
    body: {
      getReader: () => ({
        read: async () => (i < chunks.length ? { done: false, value: encoder.encode(chunks[i++]) } : { done: true }),
      }),
    },
  };
}

describe('runInvestigation', () => {
  const fetchMock = jest.fn();
  const realFetch = global.fetch;
  beforeEach(() => {
    fetchMock.mockReset();
    global.fetch = fetchMock as unknown as typeof fetch;
  });
  afterAll(() => {
    global.fetch = realFetch;
  });

  const args = { namespace: 'shop', service: 'checkout', question: 'why?', fromMs: 0, toMs: 0 };
  const done = 'event: done\ndata: {"rounds":1,"stopReason":"end_turn","usage":{}}\n\n';

  it('sends a window over 7 days as its last 7 days', async () => {
    const to = Date.UTC(2026, 11, 13, 12, 0, 0);
    fetchMock.mockResolvedValue(streamResponse([done]));
    await runInvestigation({ ...args, fromMs: to - 30 * DAY, toMs: to }, jest.fn(), new AbortController().signal);
    const body = JSON.parse(fetchMock.mock.calls[0][1].body);
    expect(body.from).toBe(to - 7 * DAY);
    expect(body.to).toBe(to);
  });

  const start = 'event: start\ndata: {"model":"m","rounds":12}\n\n';
  const text = 'event: text\ndata: {"round":1,"text":"The database is"}\n\n';

  it('resolves when the stream ends with done or error', async () => {
    fetchMock.mockResolvedValue(streamResponse([start, text, done]));
    const events: string[] = [];
    await runInvestigation(args, (e) => events.push(e.type), new AbortController().signal);
    expect(events).toEqual(['start', 'text', 'done']);

    fetchMock.mockResolvedValue(streamResponse([start, 'event: error\ndata: {"message":"boom"}']));
    await expect(runInvestigation(args, jest.fn(), new AbortController().signal)).resolves.toBeUndefined();
  });

  it('rejects a stream that ends without done or error, after passing on what came', async () => {
    fetchMock.mockResolvedValue(streamResponse([start, text]));
    const onEvent = jest.fn();
    await expect(runInvestigation(args, onEvent, new AbortController().signal)).rejects.toThrow(
      /connection closed before the investigation finished/
    );
    expect(onEvent.mock.calls.map((c) => c[0].type)).toEqual(['start', 'text']);
  });
});
