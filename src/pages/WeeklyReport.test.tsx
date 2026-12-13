import React from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import WeeklyReport from './WeeklyReport';
import * as api from '../api/weeklyReport';
import type { ReportQuery, ReportService, WeeklyReport as Report } from '../api/weeklyReport';

jest.mock('@grafana/runtime', () => ({
  PluginPage: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  getBackendSrv: () => ({ fetch: jest.fn() }),
  locationService: { push: jest.fn(), partial: jest.fn() },
}));

jest.mock('../api/weeklyReport', () => ({
  ...jest.requireActual('../api/weeklyReport'),
  getWeeklyReport: jest.fn(),
  getWeeklyReportMarkdown: jest.fn(),
}));

jest.mock('../utils/capabilities', () => ({
  ...jest.requireActual('../utils/capabilities'),
  useCapabilities: () => ({ caps: { environments: ['prod'] }, loading: false }),
}));

jest.mock('../utils/datasources', () => ({
  usePluginDatasources: () => ({ metricsUid: 'mimir', tracesUid: 'tempo', logsUid: 'loki' }),
}));

const TO = Date.parse('2026-12-10T00:00:00Z');
const WEEK = 7 * 86_400_000;

function service(over: Partial<ReportService>): ReportService {
  return {
    name: 'svc',
    namespace: 'shop',
    state: 'steady',
    current: { requests: 5000, errors: 0, rate: 0, errorRate: 0, p95Ms: 120, p99Ms: 300, hasLatency: true },
    previous: { requests: 5000, errors: 0, rate: 0, errorRate: 0, p95Ms: 120, p99Ms: 300, hasLatency: true },
    flags: [],
    improvements: [],
    endpoints: [],
    improvedEndpoints: [],
    deploys: { count: 0, versions: [], known: true },
    budget: { target: 0.999, used: 0, previousUsed: 0, enoughData: true, previousEnoughData: true },
    newErrorTypes: [],
    ...over,
  };
}

const orders = service({
  name: 'orders',
  state: 'regressed',
  current: { requests: 120_000, errors: 3000, rate: 0, errorRate: 2.5, p95Ms: 820, p99Ms: 2000, hasLatency: true },
  previous: { requests: 100_000, errors: 400, rate: 0, errorRate: 0.4, p95Ms: 260, p99Ms: 900, hasLatency: true },
  flags: [
    {
      kind: 'latency',
      scope: 'service',
      baseline: 'last_week',
      severity: 'critical',
      title: 'p95 is 3.2× last week',
      detail: '820ms now, 260ms last week',
      current: 820,
      previous: 260,
    },
  ],
  endpoints: [
    {
      service: 'orders',
      name: 'POST /orders',
      kind: 'server',
      requests: 60_000,
      previousRequests: 50_000,
      errorRate: 6,
      previousErrorRate: 0.5,
      p95Ms: 1200,
      previousP95Ms: 300,
      hasP95: true,
      latencyChanged: true,
      errorsChanged: true,
      significant: true,
    },
  ],
  deploys: { count: 2, versions: [{ version: 'v2', firstSeen: TO - 2 * 86_400_000 }], known: true },
  budget: { target: 0.999, used: 25, previousUsed: 4, enoughData: true, previousEnoughData: true },
});

function report(over: Partial<Report> = {}): Report {
  return {
    namespace: 'shop',
    period: 'week',
    weekEnding: '2026-12-09',
    from: TO - WEEK,
    to: TO,
    previousFrom: TO - 2 * WEEK,
    previousTo: TO - WEEK,
    sloTarget: 0.999,
    summary: {
      services: 4,
      regressed: 1,
      new: 0,
      improved: 1,
      steady: 1,
      quiet: 1,
      deploys: 2,
      newErrorTypes: 0,
      overBudget: 1,
    },
    services: [
      orders,
      service({ name: 'payments', state: 'improved' }),
      service({ name: 'checkout' }),
      service({ name: 'cron', state: 'quiet', current: { ...orders.current, requests: 12 } }),
    ],
    endpoints: orders.endpoints,
    latencyIncluded: true,
    compared: true,
    coverage: 1,
    previousCoverage: 1,
    notes: ['Slowest database queries are not in this report.'],
    generatedAt: TO,
    ...over,
  };
}

const getReport = api.getWeeklyReport as jest.Mock;
const getMarkdown = api.getWeeklyReportMarkdown as jest.Mock;

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
      <Routes>
        <Route path="/a/nais-apm-app/namespaces/:namespace/weekly-report" element={<WeeklyReport />} />
        <Route path="/a/nais-apm-app/services/:namespace/:service/weekly-report" element={<WeeklyReport />} />
      </Routes>
    </MemoryRouter>
  );
}

beforeEach(() => {
  getReport.mockReset();
  getMarkdown.mockReset();
  getMarkdown.mockResolvedValue('## Weekly report: shop');
});

describe('WeeklyReport', () => {
  it('puts the worst regression first, with chips, and quiet services on one line', async () => {
    getReport.mockImplementation((q: ReportQuery) =>
      Promise.resolve(
        q.errors
          ? report({
              errorTypes: { checked: true, total: 0, tookMs: 1200 },
            })
          : report()
      )
    );
    renderAt('/a/nais-apm-app/namespaces/shop/weekly-report');

    const cards = await screen.findAllByRole('region');
    expect(cards.map((c) => c.getAttribute('aria-label'))).toEqual([
      'orders: Regressed',
      'payments: Improved',
      'checkout: Steady',
    ]);
    const first = within(cards[0]);
    expect(first.getByText('p95 ×3.2')).toBeInTheDocument();
    expect(first.getByText('2 deploys')).toBeInTheDocument();
    expect(first.getByText('budget 2500%')).toBeInTheDocument();
    // A regression opens with what got worse.
    expect(first.getByText('p95 is 3.2× last week')).toBeInTheDocument();
    expect(first.getByText('Endpoints that got worse')).toBeInTheDocument();
    // Steady services stay closed.
    expect(within(cards[2]).queryByText('Deploys')).not.toBeInTheDocument();

    expect(screen.getByText('Quiet (under 100 requests):')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'cron' })).toBeInTheDocument();
    expect(screen.getByText('Biggest endpoint regressions')).toBeInTheDocument();
    expect(screen.getByText('Dec 3 – Dec 9 vs Nov 26 – Dec 2 (UTC)')).toBeInTheDocument();
    expect(await screen.findByText('New error types: checked in 1.2s.')).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /Copy as Markdown/ })).not.toHaveAttribute('aria-disabled', 'true')
    );
    expect(getMarkdown).toHaveBeenCalledWith(
      expect.objectContaining({ namespace: 'shop', latency: true, errors: true })
    );
  });

  it('shows requests and errors first while the latency is read', async () => {
    getReport.mockImplementation((q: ReportQuery) =>
      q.latency
        ? new Promise(() => {})
        : Promise.resolve(report({ latencyIncluded: false, notes: ['Latency was not read: no p95.'] }))
    );
    renderAt('/a/nais-apm-app/namespaces/shop/weekly-report');

    const cards = await screen.findAllByRole('region');
    expect(within(cards[0]).getAllByText('…')).toHaveLength(2);
    expect(screen.getByText(/Reading latency/)).toBeInTheDocument();
    expect(screen.queryByText(/Latency was not read/)).not.toBeInTheDocument();
    expect(screen.getByText('Looking for new error types in the traces…')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Copy as Markdown/ })).toHaveAttribute('aria-disabled', 'true');
    expect(getMarkdown).not.toHaveBeenCalled();
  });

  it('reads one service, everything open', async () => {
    getReport.mockResolvedValue(report({ service: 'orders', services: [orders] }));
    renderAt('/a/nais-apm-app/services/shop/orders/weekly-report?environment=prod&week=2026-12-02');

    expect(await screen.findByText('Endpoints that got worse')).toBeInTheDocument();
    expect(screen.queryByText('Biggest endpoint regressions')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: "shop's report" })).toHaveAttribute(
      'href',
      '/a/nais-apm-app/namespaces/shop/weekly-report?week=2026-12-02&environment=prod'
    );
    const asked = getReport.mock.calls.map((c) => c[0] as ReportQuery);
    expect(asked.every((q) => q.service === 'orders' && q.week === '2026-12-02' && q.environment === 'prod')).toBe(
      true
    );
    expect(asked.map((q) => [q.latency, q.errors])).toEqual(
      expect.arrayContaining([
        [false, false],
        [true, false],
        [true, true],
      ])
    );
  });

  it('switches to the last 24 hours', async () => {
    getReport.mockResolvedValue(report());
    renderAt('/a/nais-apm-app/namespaces/shop/weekly-report');
    await screen.findAllByRole('region');

    getReport.mockClear();
    fireEvent.click(screen.getByRole('radio', { name: 'Last 24h' }));
    await waitFor(() => expect(getReport).toHaveBeenCalled());
    expect((getReport.mock.calls[0][0] as ReportQuery).period).toBe('24h');
  });

  it("shows the error, not the previous choice's report, when the new choice fails", async () => {
    getReport.mockImplementation((q: ReportQuery) =>
      q.period === '24h' ? Promise.reject(new Error('timeout')) : Promise.resolve(report())
    );
    getMarkdown.mockImplementation((q: ReportQuery) =>
      q.period === '24h' ? Promise.reject(new Error('timeout')) : Promise.resolve('## Weekly report: shop')
    );
    renderAt('/a/nais-apm-app/namespaces/shop/weekly-report');
    expect(await screen.findByText('Dec 3 – Dec 9 vs Nov 26 – Dec 2 (UTC)')).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /Copy as Markdown/ })).not.toHaveAttribute('aria-disabled', 'true')
    );

    fireEvent.click(screen.getByRole('radio', { name: 'Last 24h' }));
    expect(await screen.findByText('Could not build the report')).toBeInTheDocument();
    expect(screen.queryByText('Dec 3 – Dec 9 vs Nov 26 – Dec 2 (UTC)')).not.toBeInTheDocument();
    expect(screen.queryAllByRole('region')).toHaveLength(0);
    // The week's Markdown is not offered as the day's.
    expect(screen.getByRole('button', { name: /Copy as Markdown/ })).toHaveAttribute('aria-disabled', 'true');
  });

  it('keeps the previous choice dimmed, and its Markdown out of reach, while the new one is read', async () => {
    getReport.mockImplementation((q: ReportQuery) =>
      q.period === '24h' ? new Promise(() => {}) : Promise.resolve(report())
    );
    renderAt('/a/nais-apm-app/namespaces/shop/weekly-report');
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /Copy as Markdown/ })).not.toHaveAttribute('aria-disabled', 'true')
    );

    fireEvent.click(screen.getByRole('radio', { name: 'Last 24h' }));
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /Copy as Markdown/ })).toHaveAttribute('aria-disabled', 'true')
    );
    expect(screen.getByText('Dec 3 – Dec 9 vs Nov 26 – Dec 2 (UTC)').closest('[aria-busy]')).toHaveAttribute(
      'aria-busy',
      'true'
    );
  });

  it('shows only the new error types when nothing regressed', async () => {
    const summary = { ...report().summary, regressed: 0, newErrorTypes: 2 };
    getReport.mockResolvedValue(report({ summary, errorTypes: { checked: true, total: 2, tookMs: 800 } }));
    renderAt('/a/nais-apm-app/namespaces/shop/weekly-report');

    const bar = await screen.findByLabelText('Summary');
    await waitFor(() => expect(within(bar).getByText('2 new error types')).toBeInTheDocument());
    expect(within(bar).queryByText(/regressed/)).not.toBeInTheDocument();
    expect(within(bar).queryByText(/Nothing got worse/)).not.toBeInTheDocument();
  });

  it('says when last week cannot be compared', async () => {
    getReport.mockResolvedValue(report({ compared: false, previousCoverage: 0.14 }));
    renderAt('/a/nais-apm-app/namespaces/shop/weekly-report');
    expect(await screen.findByText('Not compared')).toBeInTheDocument();
    expect(screen.getByText(/14% of it/)).toBeInTheDocument();
  });
});
