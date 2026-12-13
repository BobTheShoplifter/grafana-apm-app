import { renderHook, waitFor } from '@testing-library/react';
import { datasourceStatus, getMetricNames, useCapabilities } from './capabilities';
import { Capabilities } from '../api/client';

const mockGetCapabilities = jest.fn();
jest.mock('../api/client', () => ({ getCapabilities: () => mockGetCapabilities() }));

describe('useCapabilities', () => {
  it('asks again on the next mount after a failed request', async () => {
    const caps = { spanMetrics: { detected: true }, services: [] };
    mockGetCapabilities.mockRejectedValueOnce({ status: 502 }).mockResolvedValue(caps);

    const first = renderHook(() => useCapabilities());
    await waitFor(() => expect(first.result.current.loading).toBe(false));
    expect(first.result.current.caps).toBeNull();
    first.unmount();

    // A later page mounts once the backend is healthy again: it gets the capabilities.
    const second = renderHook(() => useCapabilities());
    await waitFor(() => expect(second.result.current.loading).toBe(false));
    expect(second.result.current.caps).toBe(caps);
    expect(mockGetCapabilities).toHaveBeenCalledTimes(2);

    // And the success is kept: a third mount does not ask.
    const third = renderHook(() => useCapabilities());
    expect(third.result.current.caps).toBe(caps);
    expect(mockGetCapabilities).toHaveBeenCalledTimes(2);
  });
});

describe('datasourceStatus', () => {
  const healthy = { available: true };
  const down = { available: false, error: 'connection refused' };

  it("uses the environment's own datasource when it has one", () => {
    expect(datasourceStatus({ prod: healthy }, down, 'prod')).toBe(healthy);
    expect(datasourceStatus({ prod: down }, healthy, 'prod')).toBe(down);
  });

  it('falls back to the default for other environments, several at once, or none', () => {
    expect(datasourceStatus({ prod: healthy }, down, 'dev')).toBe(down);
    expect(datasourceStatus({ prod: healthy }, down, 'prod,dev')).toBe(down);
    expect(datasourceStatus({ prod: healthy }, down)).toBe(down);
    expect(datasourceStatus(undefined, undefined, 'prod')).toBeUndefined();
  });
});

describe('getMetricNames', () => {
  it('returns defaults when caps is null', () => {
    const result = getMetricNames(null);
    expect(result.callsMetric).toBe('traces_span_metrics_calls_total');
    expect(result.durationBucket).toBe('traces_span_metrics_duration_milliseconds_bucket');
    expect(result.durationUnit).toBe('ms');
  });

  it('uses detected span metrics with durationMetric', () => {
    const caps: Capabilities = {
      spanMetrics: {
        detected: true,
        namespace: 'my_app_metrics',
        callsMetric: 'my_app_metrics_calls_total',
        durationMetric: 'my_app_metrics_duration_seconds_bucket',
        durationUnit: 's',
      },
      serviceGraph: { detected: false },
      tempo: { available: true },
      loki: { available: false },
      services: [],
    };

    const result = getMetricNames(caps);
    expect(result.callsMetric).toBe('my_app_metrics_calls_total');
    expect(result.durationBucket).toBe('my_app_metrics_duration_seconds_bucket');
    expect(result.durationUnit).toBe('s');
  });

  it('uses Tempo latency naming when detected', () => {
    const caps: Capabilities = {
      spanMetrics: {
        detected: true,
        namespace: 'traces_spanmetrics',
        callsMetric: 'traces_spanmetrics_calls_total',
        durationMetric: 'traces_spanmetrics_latency_bucket',
        durationUnit: 's',
      },
      serviceGraph: { detected: true },
      tempo: { available: true },
      loki: { available: true },
      services: ['frontend', 'backend'],
    };

    const result = getMetricNames(caps);
    expect(result.durationBucket).toBe('traces_spanmetrics_latency_bucket');
  });

  it('falls back to defaults for partial capabilities', () => {
    const caps: Capabilities = {
      spanMetrics: { detected: false },
      serviceGraph: { detected: false },
      tempo: { available: false },
      loki: { available: false },
      services: [],
    };

    const result = getMetricNames(caps);
    expect(result.callsMetric).toBe('traces_span_metrics_calls_total');
    expect(result.durationUnit).toBe('ms');
  });
});
