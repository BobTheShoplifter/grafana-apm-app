import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { RecentTraces, TraceScatter } from './TraceViews';
import { EndpointTraceRow } from '../../api/client';
import { openTraceDrawer } from '../../components/TraceDrawer/traceLinks';

let canProfile = true;
jest.mock('../../components/Profiles/ProfileActions', () => ({
  useProfilingAvailable: () => canProfile,
  ProfileRequestButton: ({ traceId }: { traceId: string }) => <button>Profile {traceId}</button>,
  TracePointMenu: ({ traceId }: { traceId: string }) => <div role="menu">menu for {traceId}</div>,
}));
jest.mock('../../components/TraceDrawer/traceLinks', () => ({ openTraceDrawer: jest.fn() }));

const row: EndpointTraceRow = {
  traceId: 'abc123',
  spanId: 'def456',
  startMs: 1_700_000_000_000,
  durationMs: 120,
  error: false,
  calls: 2,
  breakdown: [{ label: 'self', type: 'self', ms: 120 }],
};
const point = { t: 1_700_000_000_000, d: 120, e: false, traceId: 'abc123', spanId: 'def456' };

describe('Profile on the request views', () => {
  beforeEach(() => {
    canProfile = true;
    (openTraceDrawer as jest.Mock).mockClear();
  });

  it('gives each request row a Profile action when profiles exist', () => {
    render(<RecentTraces rows={[row]} sort={{ key: 'date', dir: 'desc' }} onSort={() => {}} />);
    expect(screen.getByRole('button', { name: 'Profile abc123' })).toBeInTheDocument();
  });

  it('has no Profile column without profiles', () => {
    canProfile = false;
    render(<RecentTraces rows={[row]} sort={{ key: 'date', dir: 'desc' }} onSort={() => {}} />);
    expect(screen.queryByRole('button', { name: /profile/i })).not.toBeInTheDocument();
  });

  it('opens a menu from a scatter dot when profiles exist, else the trace', () => {
    const { container, rerender } = render(
      <TraceScatter points={[point]} fromMs={point.t - 1000} toMs={point.t + 1000} />
    );
    expect(screen.getByText(/open its trace or profile/)).toBeInTheDocument();
    fireEvent.click(container.querySelector('circle')!);
    expect(screen.getByRole('menu')).toHaveTextContent('menu for abc123');
    expect(openTraceDrawer).not.toHaveBeenCalled();

    canProfile = false;
    rerender(<TraceScatter points={[point]} fromMs={point.t - 1000} toMs={point.t + 1000} />);
    fireEvent.click(container.querySelector('circle')!);
    expect(openTraceDrawer).toHaveBeenCalledWith('abc123', 'def456');
  });
});
