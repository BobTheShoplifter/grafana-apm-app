import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import Security from './Security';
import { getSecurityFleet, SecurityFleetResponse, SecurityWorkload } from '../api/security';

jest.mock('../api/security', () => ({
  ...jest.requireActual('../api/security'),
  getSecurityFleet: jest.fn(),
}));

jest.mock('@grafana/runtime', () => ({
  ...jest.requireActual('@grafana/runtime'),
  PluginPage: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}));

jest.mock('../utils/timeRange', () => ({
  useTimeRange: () => ({ from: 'now-1h', to: 'now', fromMs: 1000, toMs: 2000 }),
}));

jest.mock('../utils/capabilities', () => ({
  useCapabilities: () => ({ caps: { services: ['api'] }, loading: false }),
}));

jest.mock('../utils/datasources', () => ({
  useConfiguredEnvironments: () => [],
}));

jest.mock('../components/HeaderTimeControls', () => ({
  HeaderTimeControls: () => null,
}));

const mockNavigate = jest.fn();
jest.mock('../utils/navigation', () => ({
  ...jest.requireActual('../utils/navigation'),
  useAppNavigate: () => mockNavigate,
}));

function workload(over: Partial<SecurityWorkload>): SecurityWorkload {
  return {
    namespace: 'shop',
    container: 'api',
    images: ['shop/api:2'],
    pods: 2,
    scanned: true,
    counts: { critical: 0, high: 0, medium: 0, low: 0, unknown: 0 },
    fixable: 0,
    runtimeEvents: 0,
    runtimeUrgent: 0,
    running: true,
    ...over,
  };
}

function respond(over: Partial<SecurityFleetResponse>) {
  (getSecurityFleet as jest.Mock).mockResolvedValue({
    sources: { vulnerabilities: true, cveDetail: true, runtimeEvents: true },
    workloads: [],
    totals: { critical: 0, high: 0, medium: 0, low: 0, unknown: 0 },
    images: 0,
    ...over,
  });
}

const renderPage = (url = '/security') =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <Security />
    </MemoryRouter>
  );

describe('Security page', () => {
  beforeEach(() => jest.clearAllMocks());

  it('lists the containers most critical first and opens a service on click', async () => {
    respond({
      workloads: [
        workload({ container: 'api', counts: { critical: 2, high: 5, medium: 1, low: 0, unknown: 0 }, fixable: 4 }),
        workload({
          namespace: 'infra',
          container: 'agent',
          images: ['agent:1'],
          counts: { critical: 0, high: 1, medium: 0, low: 0, unknown: 0 },
          runtimeEvents: 13,
          runtimeUrgent: 3,
        }),
      ],
      totals: { critical: 2, high: 6, medium: 1, low: 0, unknown: 0 },
      images: 2,
    });
    renderPage();
    const table = await screen.findByTestId('security-table');
    const rows = within(table).getAllByTestId('security-row');
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent('shop/api');
    expect(rows[1]).toHaveTextContent('13 (3 urgent)');
    fireEvent.click(rows[0]);
    expect(mockNavigate).toHaveBeenCalledWith('services/shop/api', { tab: 'security', environment: '' });
    // A platform container is not an APM service: no link.
    fireEvent.click(rows[1]);
    expect(mockNavigate).toHaveBeenCalledTimes(1);
  });

  it('filters to the containers with urgent runtime events', async () => {
    respond({
      workloads: [workload({ container: 'api' }), workload({ container: 'web', runtimeEvents: 2, runtimeUrgent: 1 })],
    });
    renderPage('/security?securityView=runtime');
    const table = await screen.findByTestId('security-table');
    expect(within(table).getAllByTestId('security-row')).toHaveLength(1);
    expect(within(table).getByText('web')).toBeInTheDocument();
  });

  // Events below Warning are counted in the Runtime events column but not by the filter: the
  // filter's name says urgent, so "(0)" next to a column of 3 and 11 is not a contradiction.
  it('names the urgent filter apart from the events column', async () => {
    respond({
      workloads: [
        workload({ container: 'payment', runtimeEvents: 3, runtimeUrgent: 0 }),
        workload({ container: 'checkout', runtimeEvents: 11, runtimeUrgent: 0 }),
        workload({ container: 'web', runtimeEvents: 13, runtimeUrgent: 3 }),
      ],
    });
    renderPage();
    const table = await screen.findByTestId('security-table');
    expect(screen.getByRole('button', { name: 'Urgent runtime events (1)' })).toBeInTheDocument();
    expect(screen.queryByText(/Runtime alerts/)).not.toBeInTheDocument();
    expect(within(table).getByText('Runtime events')).toBeInTheDocument();
    expect(within(table).getByText('3')).toHaveAttribute(
      'title',
      '3 Falco events in the window, none of priority Warning or above'
    );
    expect(within(table).getByText('13 (3 urgent)')).toHaveAttribute(
      'title',
      '13 Falco events in the window, 3 of priority Warning or above'
    );
  });

  it('explains the sources when neither is installed', async () => {
    respond({ sources: { vulnerabilities: false, cveDetail: false, runtimeEvents: false } });
    renderPage();
    expect(await screen.findByText('No security sources found')).toBeInTheDocument();
  });
});
