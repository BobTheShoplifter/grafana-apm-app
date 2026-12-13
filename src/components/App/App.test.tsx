import React from 'react';
import { MemoryRouter, useNavigate } from 'react-router-dom';
import { AppRootProps, PluginType } from '@grafana/data';
import { act, render, screen } from '@testing-library/react';
import App from './App';

// Mock the API client to prevent real HTTP calls
jest.mock('../../api/client', () => ({
  getCapabilities: jest.fn().mockResolvedValue({
    spanMetrics: { detected: false },
    serviceGraph: { detected: false },
    tempo: { available: false },
    loki: { available: false },
    services: [],
  }),
  getServices: jest.fn().mockResolvedValue([]),
}));

jest.mock('@grafana/runtime', () => ({
  ...jest.requireActual('@grafana/runtime'),
  getAppEvents: () => ({ publish: jest.fn() }),
}));

// Two pages stand in for the real ones: one that crashes, one that is healthy.
jest.mock('../../pages/JobsInventory', () => ({
  __esModule: true,
  default: function CrashingPage(): React.ReactElement {
    throw new Error('boom');
  },
}));
jest.mock('../../pages/ServiceInventory', () => ({
  __esModule: true,
  default: () => require('react').createElement('div', null, 'inventory ok'),
}));

const router: { navigate: (path: string) => void } = { navigate: () => {} };
function CaptureNavigate() {
  const navigate = useNavigate();
  React.useEffect(() => {
    router.navigate = navigate;
  }, [navigate]);
  return null;
}

describe('Components/App', () => {
  let props: AppRootProps;

  beforeEach(() => {
    jest.resetAllMocks();

    props = {
      basename: 'a/nais-apm-app',
      meta: {
        id: 'nais-apm-app',
        name: 'Nais APM',
        type: PluginType.app,
        enabled: true,
        jsonData: {},
      },
      query: {},
      path: '',
      onNavChanged: jest.fn(),
    } as unknown as AppRootProps;
  });

  test('renders without an error', () => {
    const { container } = render(
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <App {...props} />
      </MemoryRouter>
    );
    expect(container).toBeTruthy();
  });

  test('a page that crashed does not keep its error box on the next page', async () => {
    jest.spyOn(console, 'error').mockImplementation(() => {});
    render(
      <MemoryRouter initialEntries={['/jobs']} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <CaptureNavigate />
        <App {...props} />
      </MemoryRouter>
    );
    expect(await screen.findByText('Jobs inventory failed to load')).toBeInTheDocument();

    await act(async () => router.navigate('/services'));

    expect(await screen.findByText('inventory ok')).toBeInTheDocument();
    expect(screen.queryByText('Service inventory failed to load')).toBeNull();
  });
});
