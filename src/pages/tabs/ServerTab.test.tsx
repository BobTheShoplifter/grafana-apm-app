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
