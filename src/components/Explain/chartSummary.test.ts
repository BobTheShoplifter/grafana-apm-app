import { DataFrame, FieldType } from '@grafana/data';
import { MAX_SERIES, MAX_SUMMARY_CHARS, chartSeries, seriesStats, summarizeChart } from './chartSummary';

const T0 = Date.UTC(2026, 0, 5, 10, 0, 0);
const MIN = 60_000;

function frame(name: string, values: number[], step = MIN): DataFrame {
  return {
    length: values.length,
    fields: [
      { name: 'Time', type: FieldType.time, config: {}, values: values.map((_, i) => T0 + i * step) },
      { name: 'Value', type: FieldType.number, config: { displayName: name }, values },
    ],
  };
}

const flatWithSpike = [1, 1.1, 0.9, 1, 1.05, 9, 1, 0.95, 1, 1.1, 1, 1];

describe('seriesStats', () => {
  it('finds the max, when it was, and a spike on a flat line', () => {
    const times = flatWithSpike.map((_, i) => T0 + i * MIN);
    const s = seriesStats('p95', times, flatWithSpike)!;
    expect(s.max).toBe(9);
    expect(s.maxAt).toBe(T0 + 5 * MIN);
    expect(s.spikes).toEqual([{ t: T0 + 5 * MIN, v: 9 }]);
    expect(s.last).toBe(1);
    expect(s.points).toBe(12);
  });

  it('does not call ordinary noise a spike', () => {
    const noisy = [10, 12, 9, 11, 10, 13, 9, 12, 11, 10];
    const s = seriesStats(
      'x',
      noisy.map((_, i) => i),
      noisy
    )!;
    expect(s.spikes).toEqual([]);
  });

  it('finds a level shift and where it happened', () => {
    const step = [1, 1, 1, 1, 1, 1, 5, 5, 5, 5, 5, 5];
    const s = seriesStats(
      'rate',
      step.map((_, i) => T0 + i * MIN),
      step
    )!;
    expect(s.shift).toEqual({ at: T0 + 6 * MIN, before: 1, after: 5 });
  });

  it('skips nulls and returns undefined without points', () => {
    expect(seriesStats('x', [1, 2], [NaN, Infinity])).toBeUndefined();
    const s = seriesStats('x', [1, 2, 3], [1, null as unknown as number, 3])!;
    expect(s.points).toBe(2);
  });
});

describe('summarizeChart', () => {
  const base = {
    title: 'Latency',
    description: 'Percentiles of every request.',
    unit: 's',
    page: 'endpoint "GET /cart" of service "checkout"',
    environment: 'prod',
    queries: [
      { datasource: 'tempo', query: '{resource.service.name="checkout"} | quantile_over_time(span:duration, .95)' },
    ],
    fromMs: T0,
    toMs: T0 + 12 * MIN,
  };

  it('says where the chart is, its window, queries and each series with units', () => {
    const text = summarizeChart({ ...base, frames: [frame('p95', flatWithSpike)] });
    expect(text).toContain(
      'Chart "Latency" on the page of endpoint "GET /cart" of service "checkout" (environment prod).'
    );
    expect(text).toContain('Window: 2026-01-05T10:00Z to 2026-01-05T10:12Z. Unit: s.');
    expect(text).toContain('Queries (tempo):');
    expect(text).toContain('quantile_over_time(span:duration, .95)');
    expect(text).toMatch(/- p95: last 1 s, .*max 9 s at 10:05:00, 12 points; spikes 10:05:00 9 s/);
  });

  it('keeps the largest series when there are too many, and names the rest', () => {
    const frames = Array.from({ length: MAX_SERIES + 5 }, (_, i) => frame(`ep-${i}`, [i, i + 1, i]));
    const text = summarizeChart({ ...base, frames });
    expect(text).toContain(`Series (${MAX_SERIES + 5}, times UTC):`);
    expect(text).toContain(`- ep-${MAX_SERIES + 4}:`);
    expect(text).not.toContain('- ep-0:');
    expect(text).toContain('(5 smaller series not shown: ep-4, ep-3, ep-2, ep-1, ep-0)');
  });

  it('stays within its size cap however big the chart is', () => {
    const longName = 'x'.repeat(5000);
    const frames = Array.from({ length: 50 }, (_, i) =>
      frame(
        `${longName}${i}`,
        Array.from({ length: 500 }, (_, j) => (j === 7 ? 100 : j % 3))
      )
    );
    const text = summarizeChart({ ...base, queries: [{ query: 'q'.repeat(10_000) }], frames });
    expect(text.length).toBeLessThanOrEqual(MAX_SUMMARY_CHARS);
  });

  it('says when the chart has no data', () => {
    expect(summarizeChart({ ...base, frames: [] })).toContain('no data in the window');
  });

  it('names series as the legend does', () => {
    expect(chartSeries([frame('Requests', [1, 2, 3])]).map((s) => s.name)).toEqual(['Requests']);
  });
});
