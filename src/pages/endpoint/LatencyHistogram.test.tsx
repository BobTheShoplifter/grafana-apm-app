import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { LatencyBucket } from '../../api/trafficShape';
import { LatencyHistogram, bucketLabel, bucketPosition } from './LatencyHistogram';

const buckets: LatencyBucket[] = [
  { leMs: 2, count: 10 },
  { leMs: 4, count: 0 },
  { leMs: 8, count: 30 },
];

describe('bucketPosition', () => {
  it('places a duration inside its bucket on a log scale', () => {
    expect(bucketPosition(2, buckets)).toBe(1);
    expect(bucketPosition(1, buckets)).toBe(0);
    expect(bucketPosition(Math.SQRT2, buckets)).toBeCloseTo(0.5);
    expect(bucketPosition(6, buckets)).toBeCloseTo(2 + Math.log2(6 / 4));
  });

  it('keeps out-of-range values on the axis', () => {
    expect(bucketPosition(100, buckets)).toBe(3);
    expect(bucketPosition(0, buckets)).toBe(0);
    expect(bucketPosition(5, [])).toBe(0);
  });

  it('names a bucket by its range', () => {
    expect(bucketLabel(buckets, 0)).toBe('1.0ms–2.0ms');
    expect(bucketLabel(buckets, 2)).toBe('4.0ms–8.0ms');
  });
});

describe('LatencyHistogram', () => {
  it('draws a bar per bucket and marks the percentiles', () => {
    render(<LatencyHistogram distribution={{ buckets, total: 40, p50Ms: 5, p95Ms: 7.5, p99Ms: 7.9 }} />);
    expect(screen.getAllByTestId('latency-bar')).toHaveLength(3);
    expect(
      screen.getByText(/40 requests, every one in the window\. p50 5\.0ms\. p95 7\.5ms\. p99 7\.9ms\./)
    ).toBeTruthy();
    for (const p of ['p50', 'p95', 'p99']) {
      expect(screen.getByText(p)).toBeTruthy();
    }
    expect(screen.getByText('4.0ms–8.0ms: 30 requests (75.0%)')).toBeTruthy();
    fireEvent.click(screen.getByText('Log'));
    expect(screen.getAllByTestId('latency-bar')).toHaveLength(3);
  });

  it('says when there is nothing to draw', () => {
    render(<LatencyHistogram distribution={{ buckets: [], total: 0, p50Ms: 0, p95Ms: 0, p99Ms: 0 }} />);
    expect(screen.getByText('No requests in this window.')).toBeTruthy();
  });
});
