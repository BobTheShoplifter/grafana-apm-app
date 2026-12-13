import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { ServerTab } from './ServerTab';
import { getEndpoints, getGraphQLMetrics } from '../../api/client';

jest.mock('../../api/client', () => ({
  getEndpoints: jest.fn(),
  getGraphQLMetrics: jest.fn(),
}));

function ep(i: number) {
  return {
    spanName: `GET /route${i}`,
    httpMethod: 'GET',
    httpRoute: `/route${i}`,
    protocol: 'http',
    rate: 100 - i,
    errorRate: 0,
    p50Duration: 1,
    p95Duration: 3,
    p99Duration: 5,
    durationUnit: 'ms',
  };
}

const groups = (n: number) => ({
  http: Array.from({ length: n }, (_, i) => ep(i)),
  grpc: [],
  database: [],
  messaging: [],
  internal: [],
  client: [],
  durationUnit: 'ms',
});

function renderTab(url: string) {
  return render(
    <MemoryRouter initialEntries={[url]}>
      <ServerTab service="checkout" namespace="shop" fromMs={0} toMs={3_600_000} />
    </MemoryRouter>
  );
}

describe('ServerTab view state from the URL', () => {
  beforeEach(() => {
    (getGraphQLMetrics as jest.Mock).mockResolvedValue({ detected: false });
  });

  it('shows the filter a URL search set, even on a short list, so it can be cleared', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue(groups(10));
    renderTab('/x?epSearch=nomatch');
    await waitFor(() => expect(screen.getByText('HTTP Endpoints')).toBeInTheDocument());

    const filter = screen.getByPlaceholderText('Filter endpoints...');
    expect(filter).toHaveValue('nomatch');
    expect(screen.getByText('0 of 10')).toBeInTheDocument();
    expect(screen.queryByText('/route0')).toBeNull();

    fireEvent.change(filter, { target: { value: '' } });
    expect(await screen.findByText('/route0')).toBeInTheDocument();
    // Cleared on a list that fits one page: the filter goes away again.
    expect(screen.queryByPlaceholderText('Filter endpoints...')).toBeNull();
  });

  it('shows the last page for a URL page past the end', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue(groups(30));
    renderTab('/x?epPage=3');
    await waitFor(() => expect(screen.getByText('HTTP Endpoints')).toBeInTheDocument());

    expect(screen.getByText('26–30 of 30')).toBeInTheDocument();
    expect(screen.getByText('/route29')).toBeInTheDocument();
    expect(screen.queryByText('/route0')).toBeNull();
    screen.getAllByRole('button', { name: 'Next page' }).forEach((next) => expect(next).toBeDisabled());
  });

  it('shows the first page for a page that is not a number', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue(groups(30));
    renderTab('/x?epPage=abc');
    await waitFor(() => expect(screen.getByText('HTTP Endpoints')).toBeInTheDocument());

    expect(screen.getByText('1–25 of 30')).toBeInTheDocument();
    expect(screen.getByText('/route0')).toBeInTheDocument();
  });
});

describe('ServerTab groups whose queries got no answer', () => {
  beforeEach(() => {
    (getGraphQLMetrics as jest.Mock).mockResolvedValue({ detected: false });
  });

  it('says so inside a group with rows: its 0s may be unknown', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...groups(3), incomplete: ['http'] });
    renderTab('/x');

    expect(await screen.findByText('/route0')).toBeInTheDocument();
    expect(screen.getByText(/Some of this group's queries got no answer: a 0 here may be unknown/)).toBeInTheDocument();
  });

  it('keeps an empty group whose queries got no answer, with ? for its count', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...groups(3), incomplete: ['database'] });
    renderTab('/x');

    expect(await screen.findByText('Database Operations')).toBeInTheDocument();
    expect(screen.getByText(/its endpoints are unknown here, not absent/)).toBeInTheDocument();
    expect(screen.getByText('?')).toBeInTheDocument();
    // The HTTP group answered: no note in it.
    expect(screen.getAllByText(/got no answer/)).toHaveLength(1);
  });

  it('does not say "no endpoint data" when every group came back empty for want of an answer', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...groups(0), incomplete: ['http'] });
    renderTab('/x');

    expect(await screen.findByText(/its endpoints are unknown here, not absent/)).toBeInTheDocument();
    expect(screen.queryByText('No endpoint data')).not.toBeInTheDocument();
  });

  // The backend names an empty group only when the query that defines its rows failed: an
  // HTTP-only service whose gRPC P99 got a 429 is not named, and shows no gRPC section.
  it('leaves out an empty group the backend does not name', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue({ ...groups(3), incomplete: ['http'] });
    renderTab('/x');

    expect(await screen.findByText('/route0')).toBeInTheDocument();
    expect(screen.queryByText('gRPC Methods')).not.toBeInTheDocument();
    expect(screen.queryByText('?')).not.toBeInTheDocument();
    expect(screen.queryByText(/unknown here, not absent/)).not.toBeInTheDocument();
  });

  it('says nothing when every group answered', async () => {
    (getEndpoints as jest.Mock).mockResolvedValue(groups(3));
    renderTab('/x');

    expect(await screen.findByText('/route0')).toBeInTheDocument();
    expect(screen.queryByText(/got no answer/)).not.toBeInTheDocument();
  });
});
