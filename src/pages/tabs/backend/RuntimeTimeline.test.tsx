import React from 'react';
import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { getRuntimeTimeline, RuntimeTimelineResponse } from '../../../api/client';
import { RuntimeTimeline } from './RuntimeTimeline';

jest.mock('../../../api/client', () => ({
  getRuntimeTimeline: jest.fn(),
  getDeploys: jest.fn().mockResolvedValue({ deploys: [] }),
}));

// The charts themselves are Scenes panels (tested in runtimeTimelineScene.test.ts); here each
// scene renders as the list of its chart titles.
jest.mock('./runtimeTimelineScene', () => {
  const actual = jest.requireActual('./runtimeTimelineScene');
  return {
    ...actual,
    buildTimelineScene: (charts: Array<{ spec: { group: string; title: string } }>, group: string) => {
      const mine = charts.filter((c) => c.spec.group === group);
      if (mine.length === 0) {
        return null;
      }
      return { Component: () => <div>{mine.map((c) => c.spec.title).join(', ')}</div> };
    },
  };
});

const renderTimeline = () =>
  render(
    <MemoryRouter>
      <RuntimeTimeline service="checkout" namespace="shop" environment="prod" />
    </MemoryRouter>
  );

describe('RuntimeTimeline', () => {
  beforeEach(() => jest.clearAllMocks());

  it('shows the runtime and container charts the service has', async () => {
    const resp: RuntimeTimelineResponse = {
      from: 0,
      to: 60,
      step: 30,
      runtime: 'nodejs',
      series: [
        { metric: 'eventLoopDelayP99', points: [[30, 0.01]] },
        { metric: 'memoryUsedMax', points: [[30, 1e8]] },
      ],
    };
    (getRuntimeTimeline as jest.Mock).mockResolvedValue(resp);
    renderTimeline();

    expect(await screen.findByText('Node.js runtime')).toBeInTheDocument();
    expect(screen.getByText('Event loop delay')).toBeInTheDocument();
    expect(screen.getByText('Containers')).toBeInTheDocument();
    expect(screen.getByText('Memory')).toBeInTheDocument();
    expect(getRuntimeTimeline).toHaveBeenCalledWith('shop', 'checkout', expect.any(Number), expect.any(Number), 'prod');
  });

  it('says which charts are missing when the metrics store did not answer', async () => {
    (getRuntimeTimeline as jest.Mock).mockResolvedValue({
      from: 0,
      to: 60,
      step: 30,
      series: [{ metric: 'cpuUsedMax', points: [[30, 0.2]] }],
      incomplete: ['restarts'],
    });
    renderTimeline();

    expect(await screen.findByText('Some charts are missing')).toBeInTheDocument();
    expect(screen.getByText(/did not answer for: restarts/)).toBeInTheDocument();
    expect(screen.queryByText('Node.js runtime')).not.toBeInTheDocument();
    expect(screen.getByText('CPU (cores)')).toBeInTheDocument();
  });

  it('shows the error when the load fails', async () => {
    (getRuntimeTimeline as jest.Mock).mockRejectedValue(new Error('metrics store is down'));
    renderTimeline();
    expect(await screen.findByText('Could not load the charts over time')).toBeInTheDocument();
  });
});
