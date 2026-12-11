import React from 'react';
import { render, screen } from '@testing-library/react';
import { TrafficShapeResponse, WeekOverWeek, trafficShapeQuery } from '../../api/trafficShape';
import { TrafficShapeSections, WeekChange, percentChange, weekChangeParts } from './TrafficShape';

const week = (thisReq: number, lastReq: number, extra: Partial<WeekOverWeek> = {}): WeekOverWeek => ({
  source: 'span metrics',
  thisWeek: {
    coverage: 1,
    requests: thisReq,
    errors: 5,
    rate: thisReq / 3600,
    errorRate: 0.5,
    p50Ms: 10,
    p95Ms: 98,
    p99Ms: 240,
  },
  lastWeek: {
    coverage: 1,
    requests: lastReq,
    errors: 0,
    rate: lastReq / 3600,
    errorRate: 0,
    p50Ms: 11,
    p95Ms: 102,
    p99Ms: 250,
  },
  ...extra,
});

const response = (extra: Partial<TrafficShapeResponse> = {}): TrafficShapeResponse => ({
  mode: 'traceql',
  podAttribute: 'resource.k8s.pod.name',
  pods: [
    {
      pod: 'api-1',
      requests: 1000,
      errors: 0,
      rate: 0.28,
      errorRate: 0,
      p50Ms: 5,
      p95Ms: 20,
      p99Ms: 40,
      active: true,
      outliers: ['errors'],
      why: ['5.00% errors against 0.10% on the other pods'],
    },
    { pod: 'api-2', requests: 1000, errors: 0, rate: 0.28, errorRate: 0, p50Ms: 5, p95Ms: 20, p99Ms: 40, active: true },
  ],
  latency: { buckets: [{ leMs: 8, count: 2000 }], total: 2000, p50Ms: 5, p95Ms: 7, p99Ms: 7.9 },
  bucketMs: 60000,
  ...extra,
});

describe('week comparison text', () => {
  it('formats changes', () => {
    expect(percentChange(110, 100)).toBe('+10%');
    expect(percentChange(96, 100)).toBe('−4%');
    expect(percentChange(100, 100)).toBe('±0%');
    expect(percentChange(5, 0)).toBe('');
  });

  it('compares requests, error rate and p95', () => {
    expect(weekChangeParts(week(6161, 7840))).toEqual([
      // Grouped in the browser's locale.
      `requests ${(7840).toLocaleString()} → ${(6161).toLocaleString()} (−21%)`,
      'error rate 0.00% → 0.50%',
      'p95 102ms → 98.0ms (−4%)',
    ]);
    expect(weekChangeParts(week(10, 0))).toEqual(['no requests then']);
    const partial = week(6000, 2000, { partial: true });
    partial.lastWeek.coverage = 0.25;
    expect(weekChangeParts(partial)).toEqual(['data for only 25% of that window, so no comparison']);
    partial.lastWeek.coverage = 0;
    expect(weekChangeParts(partial)).toEqual(['no data for that window, so no comparison']);
    expect(weekChangeParts(week(0, 0, { failed: true }))).toEqual(['the metrics store did not answer']);
    expect(weekChangeParts(undefined)).toEqual([]);
  });

  it('renders one line, or nothing without span metrics', () => {
    const { container, rerender } = render(<WeekChange shape={response({ week: week(6161, 7840) })} />);
    expect(container.textContent).toContain('Same time last week, from span metrics:');
    rerender(<WeekChange shape={response()} />);
    expect(container.textContent).toBe('');
  });
});

describe('TrafficShapeSections', () => {
  const fetchState = (data: TrafficShapeResponse | null, extra = {}) => ({
    data,
    loading: false,
    error: null,
    stale: false,
    refetch: jest.fn(),
    ...extra,
  });

  it('shows the distribution and the pods, with the outlier count', () => {
    render(<TrafficShapeSections shape={fetchState(response({ incomplete: ['pod lifetimes', 'last week'] }))} />);
    expect(screen.getByText('Latency distribution')).toBeTruthy();
    expect(screen.getByText('1 pod stands out')).toBeTruthy();
    expect(screen.getByText('Errors')).toBeTruthy();
    // The week is not on these sections; its gap is said where it is shown.
    expect(screen.getByText(/No answer in time for: pod lifetimes\./)).toBeTruthy();
  });

  it('says when Tempo did not answer', () => {
    render(
      <TrafficShapeSections
        shape={fetchState(response({ mode: 'unavailable', note: 'Tempo did not answer', pods: [] }))}
      />
    );
    expect(screen.getByText('Tempo did not answer')).toBeTruthy();
  });

  it('shows a load error', () => {
    render(<TrafficShapeSections shape={fetchState(null, { error: 'boom' })} />);
    expect(screen.getByText('boom')).toBeTruthy();
  });
});

describe('trafficShapeQuery', () => {
  it('sends seconds, and the endpoint and environment only when set', () => {
    const base = {
      namespace: 'shop',
      service: 'web',
      fromMs: 1_700_000_000_999,
      toMs: 1_700_003_600_000,
      tracesUid: 't',
    };
    expect(trafficShapeQuery(base)).toEqual({ from: '1700000000', to: '1700003600', tracesUid: 't' });
    expect(trafficShapeQuery({ ...base, name: 'GET /', environment: 'prod' })).toEqual({
      from: '1700000000',
      to: '1700003600',
      tracesUid: 't',
      name: 'GET /',
      kind: 'server',
      environment: 'prod',
    });
  });
});
