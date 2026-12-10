import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { BackendTab } from './BackendTab';
import { ServerTab } from './ServerTab';
import { RuntimeTab } from './RuntimeTab';
import {
  getEndpoints,
  getGraphQLMetrics,
  getRuntimeMetrics,
  EndpointGroups,
  EndpointSummary,
  RuntimeResponse,
} from '../../api/client';

// The service summary (Tempo, Scenes) has its own tests; here it is a stub.
// The sections load when scrolled to; render them at once here.
jest.mock('../../components/LoadWhenVisible', () => ({
  LoadWhenVisible: ({ children }: { children: React.ReactNode }) => children,
}));

jest.mock('./backend/ServiceSummary', () => ({
  ServiceSummary: () => <div>service summary</div>,
}));
jest.mock('./backend/RuntimeTimeline', () => ({
  RuntimeTimeline: () => <div>runtime over time</div>,
}));
jest.mock('./backend/JobsAndHandlers', () => ({
  JobsAndHandlers: ({ service, environment }: { service: string; environment?: string }) => (
    <div>
      jobs and handlers of {service} in {environment}
    </div>
  ),
}));

jest.mock('../../api/client', () => ({
  getEndpoints: jest.fn(),
  getGraphQLMetrics: jest.fn(),
  getRuntimeMetrics: jest.fn(),
}));

const emptyEndpoints: EndpointGroups = {
  http: [],
  grpc: [],
  database: [],
  messaging: [],
  internal: [],
  client: [],
  durationUnit: 'ms',
};

const httpEndpoint: EndpointSummary = {
  spanName: 'GET /health',
  httpMethod: 'GET',
  httpRoute: '/health',
  rate: 5,
  errorRate: 0,
  p50Duration: 1,
  p95Duration: 3,
  p99Duration: 5,
  durationUnit: 'ms',
};

const emptyRuntime: RuntimeResponse = {};

const containerRuntime: RuntimeResponse = {
  container: {
    status: 'detected',
    cpuUsage: 0.2,
    cpuRequests: 0.5,
    cpuLimits: 1,
    cpuThrottled: 0,
    memoryUsage: 100_000_000,
    memoryRequests: 200_000_000,
    memoryLimits: 400_000_000,
    restarts: 0,
    podCount: 2,
    desiredReplicas: 2,
  },
};

const renderBackendTab = (props: Partial<React.ComponentProps<typeof BackendTab>> = {}) =>
  render(
    <MemoryRouter>
      <BackendTab service="checkout" namespace="team-a" environment="prod" fromMs={1000} toMs={2000} {...props} />
    </MemoryRouter>
  );

describe('BackendTab', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    (getGraphQLMetrics as jest.Mock).mockResolvedValue(null);
  });

  it('renders the service summary, all operations and runtime sections', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, http: [httpEndpoint] });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(containerRuntime);

    renderBackendTab();

    expect(screen.getByText('service summary')).toBeInTheDocument();
    expect(screen.getByText('All operations')).toBeInTheDocument();
    expect(await screen.findByText('/health')).toBeInTheDocument();
    expect(screen.getByText('Runtime and infrastructure — container and process resources')).toBeInTheDocument();
    expect(screen.getByText('runtime over time')).toBeInTheDocument();
    expect(screen.getByText('jobs and handlers of checkout in prod')).toBeInTheDocument();
  });

  it('shows the runtime section open, like an APM service page', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue(emptyEndpoints);
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(containerRuntime);

    renderBackendTab();

    expect(await screen.findByText('Container Resources')).toBeInTheDocument();
    fireEvent.click(screen.getByText('Runtime and infrastructure — container and process resources'));
    expect(screen.queryByText('Container Resources')).not.toBeInTheDocument();
  });

  it('forwards onViewTraces from the Endpoints section', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, http: [httpEndpoint] });
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(emptyRuntime);
    const onViewTraces = jest.fn();

    renderBackendTab({ onViewTraces });
    await screen.findByText('/health');
    fireEvent.click(screen.getByText('/health'));

    expect(onViewTraces).toHaveBeenCalledWith('/health', '');
  });
});

// Backward-compat: BackendTab only wraps ServerTab/RuntimeTab in section
// chrome and forwards props unchanged — neither component was modified, so
// both must keep working exactly as before when mounted on their own (as
// ServiceOverview does today for tab=server / tab=runtime).
describe('ServerTab (standalone, backward-compat)', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    (getGraphQLMetrics as jest.Mock).mockResolvedValue(null);
  });

  it('still renders unchanged outside of BackendTab', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...emptyEndpoints, http: [httpEndpoint] });

    render(
      <MemoryRouter>
        <ServerTab service="checkout" namespace="team-a" fromMs={1000} toMs={2000} environment="prod" />
      </MemoryRouter>
    );

    expect(await screen.findByText('/health')).toBeInTheDocument();
    expect(screen.getByText('HTTP Endpoints')).toBeInTheDocument();
  });
});

describe('RuntimeTab (standalone, backward-compat)', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('still renders unchanged outside of BackendTab', async () => {
    (getRuntimeMetrics as jest.Mock).mockResolvedValue(containerRuntime);

    render(
      <MemoryRouter>
        <RuntimeTab service="checkout" namespace="team-a" environment="prod" fromMs={1000} toMs={2000} />
      </MemoryRouter>
    );

    expect(await screen.findByText('Container Resources')).toBeInTheDocument();
  });
});

// Switching the sort column used to make two URL updates in one click; React Router gave
// both the same previous params, so the second undid the first and only the direction flipped.
describe('ServerTab sorting', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    (getGraphQLMetrics as jest.Mock).mockResolvedValue(null);
  });

  const ep = (route: string, rate: number, errorRate: number, p95Duration: number): EndpointSummary => ({
    ...httpEndpoint,
    spanName: `GET ${route}`,
    httpRoute: route,
    rate,
    errorRate,
    p95Duration,
  });

  const order = () => screen.getAllByText(/^\/(fast|slow|broken)$/).map((el) => el.textContent);

  it('sorts by another column in one click', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({
      ...emptyEndpoints,
      http: [ep('/fast', 10, 0, 5), ep('/slow', 5, 1, 900), ep('/broken', 1, 50, 20)],
    });
    render(
      <MemoryRouter>
        <ServerTab service="checkout" namespace="team-a" fromMs={1000} toMs={2000} />
      </MemoryRouter>
    );
    await screen.findByText('/fast');
    expect(order()).toEqual(['/fast', '/slow', '/broken']);

    fireEvent.click(screen.getByText('Error %'));
    expect(order()).toEqual(['/broken', '/slow', '/fast']);

    fireEvent.click(screen.getByText('P95'));
    expect(order()).toEqual(['/slow', '/broken', '/fast']);

    fireEvent.click(screen.getByText('P95'));
    expect(order()).toEqual(['/fast', '/broken', '/slow']);
  });
});
