import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { TrafficPod } from '../../api/trafficShape';
import { PodsTable, outlierSummary, sortPods } from './PodsTable';

const pod = (
  name: string,
  requests: number,
  p95Ms: number,
  errorRate = 0,
  extra: Partial<TrafficPod> = {}
): TrafficPod => ({
  pod: name,
  requests,
  errors: (requests * errorRate) / 100,
  rate: requests / 3600,
  errorRate,
  p50Ms: p95Ms / 4,
  p95Ms,
  p99Ms: p95Ms * 2,
  active: true,
  ...extra,
});

const slow = pod('web-c', 900, 400, 0, {
  outliers: ['latency'],
  why: ["p95 400ms is 4.0× the other pods' 100ms"],
  version: 'sha-0123456789abcdef',
});
const pods = [
  pod('web-a', 1000, 100),
  pod('web-b', 1200, 110, 0.5, { active: false, lastSeen: Date.now() - 7200_000 }),
  slow,
];

describe('sortPods', () => {
  it('puts the pods that stand out first, then the busiest', () => {
    expect(sortPods(pods, null, 'desc').map((p) => p.pod)).toEqual(['web-c', 'web-b', 'web-a']);
  });

  it('sorts by a column', () => {
    expect(sortPods(pods, 'p95Ms', 'asc').map((p) => p.pod)).toEqual(['web-a', 'web-b', 'web-c']);
    expect(sortPods(pods, 'pod', 'desc').map((p) => p.pod)).toEqual(['web-c', 'web-b', 'web-a']);
  });

  it('counts the pods that stand out', () => {
    expect(outlierSummary(pods)).toBe('1 pod stands out');
    expect(outlierSummary([slow, { ...slow, pod: 'x' }])).toBe('2 pods stand out');
    expect(outlierSummary([pods[0]])).toBeNull();
  });
});

describe('PodsTable', () => {
  const order = () => screen.getAllByText(/^web-[abc]$/).map((el) => el.textContent);

  it('flags the slow pod, shows versions and gone pods, and sorts on click', () => {
    render(<PodsTable pods={pods} />);
    expect(order()).toEqual(['web-c', 'web-b', 'web-a']);
    expect(screen.getByText('Slow')).toBeTruthy();
    expect(screen.getByText('sha-0123456789ab')).toBeTruthy();
    expect(screen.getByText('2 hours ago')).toBeTruthy();
    expect(screen.getAllByText('Active')).toHaveLength(2);
    fireEvent.click(screen.getByText('Requests'));
    expect(order()).toEqual(['web-b', 'web-a', 'web-c']);
    fireEvent.click(screen.getByText('Requests'));
    expect(order()).toEqual(['web-c', 'web-a', 'web-b']);
  });

  it('says when the spans carry no pod name', () => {
    render(<PodsTable pods={[pod('', 10, 5)]} />);
    expect(screen.getByText(/No pod names on these spans/)).toBeTruthy();
  });

  it('says when there are no requests', () => {
    render(<PodsTable pods={[]} />);
    expect(screen.getByText('No requests in this window.')).toBeTruthy();
  });
});
