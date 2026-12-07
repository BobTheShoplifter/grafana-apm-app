import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { RequestProfile, TraceProfileTab } from './RequestProfile';

interface Captured {
  datasource: { uid: string; type: string };
  queries: Array<Record<string, unknown>>;
}
const runners: Captured[] = [];
const ranges: Array<{ from: string; to: string }> = [];

jest.mock('@grafana/scenes', () => {
  const builder = () => {
    const b: Record<string, unknown> = {};
    for (const m of ['setTitle', 'setDisplayMode', 'setData']) {
      b[m] = () => b;
    }
    b.build = () => ({});
    return b;
  };
  return {
    SceneTimeRange: jest.fn().mockImplementation((cfg: { from: string; to: string }) => (ranges.push(cfg), cfg)),
    SceneQueryRunner: jest.fn().mockImplementation((cfg: Captured) => (runners.push(cfg), cfg)),
    SceneFlexLayout: jest.fn(),
    SceneFlexItem: jest.fn(),
    EmbeddedScene: jest.fn().mockImplementation(() => ({ Component: () => null })),
    PanelBuilders: { flamegraph: builder },
  };
});

// The datasource says which profile types the pod has: a Node service's.
jest.mock('@grafana/runtime', () => {
  const { of } = jest.requireActual('rxjs');
  return {
    getBackendSrv: () => ({
      fetch: () =>
        of({ data: ['memory:inuse_space:bytes:inuse_space:bytes', 'wall:cpu:nanoseconds:wall:nanoseconds'] }),
    }),
  };
});

const target = {
  service: 'checkout',
  namespace: 'shop',
  pod: 'checkout-7f9-x2',
  startMs: Date.UTC(2026, 0, 5, 10, 30, 0, 500),
  durationMs: 1200,
};

// The discovered CPU type replaces the fallback once the datasource answers.
const settled = () =>
  waitFor(() =>
    expect(runners[runners.length - 1].queries[0].profileTypeId).toBe('wall:cpu:nanoseconds:wall:nanoseconds')
  );

describe('RequestProfile', () => {
  beforeEach(() => {
    runners.length = 0;
    ranges.length = 0;
  });

  it("flame-graphs the request's pod over the request, padded a minute each side", async () => {
    render(<RequestProfile pyroscopeUid="pyro" target={target} />);
    await settled();
    const last = runners[runners.length - 1];
    expect(last.datasource).toEqual({ uid: 'pyro', type: 'grafana-pyroscope-datasource' });
    expect(last.queries[0]).toMatchObject({
      queryType: 'profile',
      profileTypeId: 'wall:cpu:nanoseconds:wall:nanoseconds',
      labelSelector: '{service_name="checkout", pod="checkout-7f9-x2"}',
    });
    expect(ranges[ranges.length - 1]).toEqual({ from: '2026-01-05T10:29:00.000Z', to: '2026-01-05T10:31:02.000Z' });
  });

  it('says plainly that it shows the whole process, not only the request', async () => {
    render(<RequestProfile pyroscopeUid="pyro" target={target} />);
    await settled();
    const note = screen.getByTestId('request-profile-note');
    expect(note).toHaveTextContent('not only this request');
    expect(note).toHaveTextContent('Spans carry no profile id');
    expect(note).toHaveTextContent('checkout-7f9-x2');
  });

  it('keeps other environments out by namespace when the span has no pod', async () => {
    render(<RequestProfile pyroscopeUid="pyro" target={{ ...target, pod: undefined }} />);
    await settled();
    expect(runners[0].queries[0].labelSelector).toBe('{service_name="checkout", service_namespace="shop"}');
    expect(screen.getByTestId('request-profile-note')).toHaveTextContent('did on all its pods');
  });
});

describe('TraceProfileTab', () => {
  it('waits for the trace', () => {
    render(<TraceProfileTab pyroscopeUid="pyro" loading={true} />);
    expect(screen.getByText(/Loading the trace/)).toBeInTheDocument();
  });

  it('explains why it needs the trace when the trace did not load', () => {
    render(<TraceProfileTab pyroscopeUid="pyro" loading={false} />);
    expect(screen.getByText(/needs the trace to load/)).toBeInTheDocument();
  });
});
