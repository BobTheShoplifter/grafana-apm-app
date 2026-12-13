/**
 * FrontendTab — the no-telemetry SetupPlaceholder is where teams without
 * instrumentation land, so it must surface the Nais APM onboarding links
 * (track-frontend-errors tutorial + the @nais/apm SDK repo).
 */
import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { FrontendTab } from './FrontendTab';
import * as client from '../../api/client';
import { getWindowVitals } from './frontend/windowVitals';

jest.mock('../../api/client', () => ({
  ...jest.requireActual('../../api/client'),
  getFrontendMetrics: jest.fn(),
  getExceptionGroups: jest.fn().mockResolvedValue({ groups: [] }),
}));

jest.mock('../../utils/datasources', () => ({
  usePluginDatasources: () => ({ metricsUid: 'mimir', tracesUid: 'tempo', logsUid: 'loki' }),
  usePluginLabelOverrides: () => ({}),
}));

jest.mock('./frontend/windowVitals', () => ({ getWindowVitals: jest.fn() }));

// The scene below the bullets is not what these tests look at.
jest.mock('@grafana/scenes', () => {
  const actual = jest.requireActual('@grafana/scenes');
  return { ...actual, EmbeddedScene: jest.fn().mockImplementation(() => ({ Component: () => null })) };
});

jest.mock('../../utils/timeRange', () => ({
  useTimeRange: () => ({ from: 'now-1h', to: 'now', fromMs: 1000, toMs: 2000 }),
}));

const getFrontendMetrics = client.getFrontendMetrics as jest.Mock;

function renderTab() {
  return render(
    <MemoryRouter>
      <FrontendTab service="my-app" namespace="team-a" environment="prod" />
    </MemoryRouter>
  );
}

describe('FrontendTab setup placeholder links', () => {
  beforeEach(() => getFrontendMetrics.mockReset());

  it('links to the track-frontend-errors tutorial and the @nais/apm SDK repo when no telemetry is found', async () => {
    getFrontendMetrics.mockResolvedValue({ available: false });
    renderTab();

    const tutorial = await screen.findByRole('link', { name: /Track frontend errors with Nais APM/ });
    expect(tutorial).toHaveAttribute('href', 'https://doc.nais.io/observability/apm/tutorials/track-frontend-errors/');

    const sdk = screen.getByRole('link', { name: /@nais\/apm SDK/ });
    expect(sdk).toHaveAttribute('href', 'https://github.com/nais/apm');
  });
});

describe('FrontendTab vitals follow the picked window', () => {
  beforeEach(() => {
    getFrontendMetrics.mockReset();
    (getWindowVitals as jest.Mock).mockReset();
  });

  it('draws the bullets from the window, not from the probe', async () => {
    // The probe's vitals cover its own 6h; the tab asks for the picked window's.
    getFrontendMetrics.mockResolvedValue({ available: true, hasLoki: false, vitals: { lcp: 9999 } });
    (getWindowVitals as jest.Mock).mockResolvedValue({ lcp: 2100, cls: 0.05 });
    renderTab();

    await waitFor(() => expect(getWindowVitals).toHaveBeenCalled());
    expect(getWindowVitals).toHaveBeenCalledWith(
      'mimir',
      'app_name="my-app", job="alloy-faro", env="prod"',
      1000,
      2000
    );
    expect(await screen.findByText(/^2\D?100 ms$/)).toBeInTheDocument();
    expect(screen.queryByText(/^9\D?999 ms$/)).not.toBeInTheDocument();
    expect(screen.queryByText('No recent measurements')).not.toBeInTheDocument();
  });

  it('says there are no measurements when the window has none, though the probe saw some', async () => {
    getFrontendMetrics.mockResolvedValue({ available: true, hasLoki: false, vitals: { lcp: 2100 } });
    (getWindowVitals as jest.Mock).mockResolvedValue({});
    renderTab();

    expect(await screen.findByText('No recent measurements')).toBeInTheDocument();
  });
});
