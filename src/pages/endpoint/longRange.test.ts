import { LoadingState } from '@grafana/data';
import {
  EmbeddedScene,
  SceneDataNode,
  SceneFlexLayout,
  SceneQueryRunner,
  SceneTimeRange,
  VizPanel,
  sceneGraph,
} from '@grafana/scenes';
import { Capabilities, EndpointDetailResponse, LastWeekTimeline, SpanMetricsTimeline } from '../../api/client';
import {
  LONG_RANGE_MS,
  SPAN_METRICS_MIN_MS,
  chartFrames,
  isLongRange,
  partOfWindow,
  readsSpanMetrics,
  spanMetricsNote,
  stepName,
} from './longRange';
import {
  buildLongSummaryScene,
  buildLongTopEndpointsScene,
  buildLongVersionScene,
  callShareFrames,
  endpointCallFrames,
  lastWeekFrames,
  sinceNote,
  updateLongSummaryScene,
  updateLongTopEndpointsScene,
  updateLongVersionScene,
} from './longRangeScene';
import { formatLatency } from './format';

const H = 3600_000;

/** A 4-bucket timeline: a short head part and three whole 3-hour steps. */
const timeline: SpanMetricsTimeline = {
  times: [0, H, 4 * H, 7 * H],
  seconds: [3600, 10800, 10800, 10800],
  requests: [2, 2, 3, 2],
  errors: [0, 0.1, 0, 0],
  latency: [{ name: '0.5', values: [10, 12, null, 11] }],
  errorsByStatus: [{ name: '500', values: [0, 0.1, 0, 0] }],
  callTime: [
    { name: 'mysql · db1', values: [30, 90, 90, 90] },
    { name: 'api.example.com', values: [10, 30, 30, 30] },
  ],
  versionRequests: [{ name: '2.0.0', values: [0, 2, 3, 2] }],
  versionErrors: [{ name: '2.0.0', values: [0, 0.1, 0, 0] }],
  versionP95: [{ name: '2.0.0', values: [null, 30, 31, 29] }],
  topRequests: [{ name: 'GET /a', values: [2, 2, 3, 2] }],
  topP95: [{ name: 'GET /a', values: [20, 21, 22, 20] }],
  topErrors: [],
};

describe('long windows', () => {
  it('starts past 6 hours', () => {
    expect(isLongRange(0, LONG_RANGE_MS)).toBe(false);
    expect(isLongRange(0, LONG_RANGE_MS + 1000)).toBe(true);
  });

  it('reads span metrics for any window when the store counts exactly per step', () => {
    const caps = (anchored: boolean) => ({ spanMetrics: { detected: true, anchored } }) as unknown as Capabilities;
    // Long windows always; short ones only with anchored counts, from five minutes.
    expect(readsSpanMetrics(0, LONG_RANGE_MS + 1000, null, true)).toBe(true);
    expect(readsSpanMetrics(0, H, caps(false), false)).toBe(false);
    expect(readsSpanMetrics(0, H, caps(true), false)).toBe(true);
    expect(readsSpanMetrics(0, SPAN_METRICS_MIN_MS, caps(true), false)).toBe(true);
    expect(readsSpanMetrics(0, SPAN_METRICS_MIN_MS - 1000, caps(true), false)).toBe(false);
    expect(readsSpanMetrics(0, H, null, false)).toBe(false);
    // Not known until the capabilities load.
    expect(readsSpanMetrics(0, H, null, true)).toBeUndefined();
  });

  it('turns chart series into frames, gaps kept, values scaled', () => {
    const [f] = chartFrames(timeline.times, timeline.latency, 0.001, (n) => `p${Number(n) * 100}`);
    expect(f.fields[1].config.displayName).toBe('p50');
    expect(f.fields[1].values).toEqual([0.01, 0.012, null, 0.011]);
    expect(f.fields[0].values).toEqual(timeline.times);
  });

  it('shares the call time among the peers, with no self', () => {
    const out = callShareFrames(timeline);
    expect(out.map((f) => f.fields[1].config.displayName)).toEqual(['mysql · db1', 'api.example.com']);
    expect(out[0].fields[1].values).toEqual([75, 75, 75, 75]);
  });

  it("draws an endpoint's own calls out, largest share first, as percentages", () => {
    const peer = (name: string, timeShare: number) =>
      ({
        key: name,
        name,
        type: 'database',
        calls: 1,
        rate: 1,
        errorRate: 0,
        p95Ms: 1,
        perRequest: 1,
        timeShare,
      }) as const;
    const [f] = endpointCallFrames([peer('redis', 0.05), peer('mysql · db1', 0.4), peer('idle', 0)]);
    expect(f.fields.map((x) => x.config.displayName)).toEqual(['mysql · db1', 'redis']);
    expect(f.fields.map((x) => x.values[0])).toEqual([40, 5]);
    expect(endpointCallFrames([])).toEqual([]);
    const many = Array.from({ length: 15 }, (_, i) => peer(`h${i}`, (i + 1) / 100));
    expect(endpointCallFrames(many)[0].fields).toHaveLength(10);
  });

  it("shows the endpoint's own calls on its page, not the service's span metrics", () => {
    const input = {
      timeline,
      service: 'api',
      from: 'now-2d',
      to: 'now',
      endpointPage: true,
      calls: { peers: [], from: 30 * H, to: 54 * H },
    };
    const titles = sceneGraph
      .findAllObjects(buildLongSummaryScene(input), () => true)
      .map((o) => (o.state as { title?: string }).title)
      .filter(Boolean);
    expect(titles.some((x) => x!.startsWith('Share of its time in calls out'))).toBe(true);
    expect(titles).not.toContain('Share of call time (incl. background jobs)');
  });

  it('draws the charts from the timeline, with no queries', () => {
    const input = { timeline, service: 'api', from: 'now-7d', to: 'now', statusCodesFrom: 4 * H, versionsFrom: H };
    for (const scene of [
      buildLongSummaryScene(input),
      buildLongVersionScene(input),
      buildLongTopEndpointsScene(input),
    ]) {
      expect(sceneGraph.findAllObjects(scene, (o) => o instanceof SceneQueryRunner)).toHaveLength(0);
      expect(sceneGraph.findAllObjects(scene, (o) => o instanceof SceneDataNode).length).toBeGreaterThan(0);
    }
    expect(sinceNote(undefined)).toBe('');
    expect(sinceNote(4 * H)).toMatch(/^ \(since .+\)$/);
  });
});

describe('spanMetricsNote', () => {
  const base = { mode: 'traceql', source: 'spanmetrics', metricsStepMs: H } as EndpointDetailResponse;
  const day = 24 * H;
  const to = 30 * day;

  it('says nothing for TraceQL answers', () => {
    expect(spanMetricsNote({ ...base, source: 'traceql' }, 0)).toBeNull();
    expect(spanMetricsNote(undefined, 0)).toBeNull();
  });

  it('names the resolution and the part the traces cover', () => {
    expect(spanMetricsNote({ ...base, traceFrom: to - day, traceTo: to }, to - 7 * day)).toBe(
      'From span metrics (every request, hourly totals). Pods and traces: last 24 h.'
    );
    expect(
      spanMetricsNote(
        {
          ...base,
          metricsStepMs: 3 * H,
          traceFrom: to - day,
          traceTo: to,
          traceSections: ['callers', 'calls out', 'error groups', 'span summary'],
        },
        0
      )
    ).toBe(
      'From span metrics (every request, 3-hourly totals). Callers, calls out, error details, span summary, pods and traces: last 24 h.'
    );
  });

  it('says when the traces cover all of it, or none', () => {
    expect(spanMetricsNote({ ...base, traceFrom: to - 12 * H, traceTo: to }, to - 12 * H)).toBe(
      'From span metrics (every request, hourly totals).'
    );
    expect(spanMetricsNote(base, 0)).toBe(
      'From span metrics (every request, hourly totals). Pods and traces: none, traces are not kept this far back.'
    );
  });

  it('names steps and parts of a window', () => {
    expect([stepName(H), stepName(3 * H), stepName(24 * H)]).toEqual(['hourly', '3-hourly', 'daily']);
    expect([stepName(60_000), stepName(6 * 60_000), stepName(30 * 60_000)]).toEqual([
      'per-minute',
      '6-minute',
      '30-minute',
    ]);
    expect(spanMetricsNote({ ...base, metricsStepMs: 60_000, traceFrom: to - H, traceTo: to }, to - H)).toBe(
      'From span metrics (every request, per-minute totals).'
    );
    expect(partOfWindow(to - day, to, to - 7 * day)).toBe('last 24 h');
    expect(partOfWindow(to - day, to, to - day)).toBeNull();
  });

  it('marks a percentile at the top latency bucket as a lower bound', () => {
    expect(formatLatency(4100, 4100)).toBe('≥ 4.10s');
    expect(formatLatency(12.5, 4100)).toBe('12.5ms');
    expect(formatLatency(4100)).toBe('4.10s');
  });
});

describe('span-metric scenes across answers', () => {
  const nodes = (scene: Parameters<typeof sceneGraph.findAllObjects>[0]) =>
    sceneGraph.findAllObjects(scene, (o) => o instanceof SceneDataNode) as SceneDataNode[];
  const input = { timeline, service: 'api', from: 'now-1h', to: 'now', subject: 'the service' };

  it('keeps the scene and its panels, with the loading bar while the next answer is on its way', () => {
    const scene = buildLongSummaryScene(input);
    const before = nodes(scene);
    const range = scene.state.$timeRange as SceneTimeRange;

    // A new window asked for: the previous frames stay, marked loading, on the previous range.
    expect(updateLongSummaryScene(scene, { ...input, from: 'now-3h', loading: true })).toBe(true);
    nodes(scene).forEach((n, i) => expect(n).toBe(before[i]));
    expect(before.every((n) => n.state.data.state === LoadingState.Loading)).toBe(true);
    expect(range.state.from).toBe('now-1h');

    // Its answer: new frames in the same panels, done, on the new range.
    updateLongSummaryScene(scene, { ...input, from: 'now-3h', timeline: { ...timeline, requests: [5, 5, 5, 5] } });
    nodes(scene).forEach((n, i) => expect(n).toBe(before[i]));
    expect(before[0].state.data.series[0].fields[1].values).toEqual([5, 5, 5, 5]);
    expect(before.every((n) => n.state.data.state === LoadingState.Done)).toBe(true);
    expect(range.state.from).toBe('now-3h');
  });

  it("charts a gRPC service's errors by the names the backend gives its status codes", () => {
    const grpc: SpanMetricsTimeline = {
      ...timeline,
      errorsByStatus: [
        { name: 'no status code (gRPC)', values: [0, 0.3, 0, 0] },
        { name: '13 INTERNAL', values: [0, 0.2, 0, 0] },
        { name: '', values: [0, 0.1, 0, 0] },
      ],
    };
    const scene = buildLongSummaryScene({ ...input, timeline: grpc });
    const panel = (sceneGraph.findAllObjects(scene, (o) => o instanceof VizPanel) as VizPanel[]).find((p) =>
      p.state.title.startsWith('Errors by status code')
    )!;
    const series = (panel.state.$data as SceneDataNode).state.data.series;
    expect(series.map((f) => f.fields[1].config.displayName)).toEqual([
      'no status code (gRPC)',
      '13 INTERNAL',
      'no status code',
    ]);
    expect(panel.state.description).toContain('gRPC status code');
  });

  it('updates the titles that depend on the answer, and refuses other scenes', () => {
    const scene = buildLongVersionScene({ ...input, versionsFrom: H });
    const titles = () =>
      (sceneGraph.findAllObjects(scene, (o) => o instanceof VizPanel) as VizPanel[]).map((p) => p.state.title);
    expect(titles().every((t) => t.includes('(since'))).toBe(true);
    updateLongVersionScene(scene, input);
    expect(titles().some((t) => t.includes('(since'))).toBe(false);
    expect(updateLongTopEndpointsScene(buildLongTopEndpointsScene(input), input)).toBe(true);
    expect(updateLongSummaryScene(new EmbeddedScene({ body: new SceneFlexLayout({ children: [] }) }), input)).toBe(
      false
    );
  });

  it("draws last week on this week's buckets, and nothing for another window's", () => {
    const lw: LastWeekTimeline = {
      times: timeline.times,
      requests: [1, 2, 3, 4],
      errors: [0, 0.5, 0, 0],
      p95: [100, null, 120, 130],
      coverage: 1,
    };
    const f = lastWeekFrames(timeline, lw);
    expect(f.requests.map((x) => x.name)).toEqual(['Requests last week', 'Errors last week']);
    expect(f.requests[0].fields[1].values).toEqual([1, 2, 3, 4]);
    const p95 = f.latency[0].fields[1].values as Array<number | null>;
    expect(p95[1]).toBeNull();
    expect(p95[2]).toBeCloseTo(0.12);
    expect(lastWeekFrames(timeline, { ...lw, times: lw.times.map((t) => t + 1) }).requests).toEqual([]);
    expect(lastWeekFrames(timeline, { ...lw, coverage: 0 }).requests).toEqual([]);
    expect(lastWeekFrames(timeline, { ...lw, failed: true }).latency).toEqual([]);

    // Arriving after the scene was built, through the same update.
    const scene = buildLongSummaryScene(input);
    const names = () => nodes(scene).flatMap((n) => n.state.data.series.map((s) => s.name));
    expect(names()).not.toContain('Requests last week');
    updateLongSummaryScene(scene, { ...input, lastWeek: lw });
    expect(names()).toEqual(
      expect.arrayContaining(['Requests last week', 'Errors last week', 'p95 last week, span metrics'])
    );
  });
});
