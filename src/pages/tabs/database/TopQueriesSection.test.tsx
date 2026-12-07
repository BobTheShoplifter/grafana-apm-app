import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { TopQueriesSection } from './TopQueriesSection';
import * as analytics from '../../../api/analytics';
import { TopQueriesResponse } from '../../../api/analytics';

jest.mock('../../../api/analytics');
const mockGetTopQueries = analytics.getTopQueries as jest.MockedFunction<typeof analytics.getTopQueries>;

const baseResponse: TopQueriesResponse = {
  mode: 'traceql',
  spans: 240,
  totalTimeMs: 1100,
  statements: 2,
  windowSeconds: 3600,
  queries: [
    {
      statement: 'select x from t where id in (?)',
      dbSystem: 'oracle',
      count: 40,
      errors: 2,
      totalTimeMs: 800,
      avgTimeMs: 20,
      p95Ms: 55,
      timeShare: 0.73,
      traceQL: '{resource.service.name="mysvc" && span.db.query.text=~"select x.+?"}',
    },
    {
      statement: 'GET',
      dbSystem: 'redis',
      count: 200,
      errors: 0,
      totalTimeMs: 300,
      avgTimeMs: 1.5,
      p95Ms: 4,
      timeShare: 0.27,
    },
  ],
};

const renderSection = () =>
  render(
    <MemoryRouter>
      <TopQueriesSection namespace="myns" service="mysvc" fromMs={1000} toMs={2000} tracesUid="tempo-uid" />
    </MemoryRouter>
  );

describe('TopQueriesSection', () => {
  beforeEach(() => jest.clearAllMocks());

  it('renders normalized statements with system, counts, errors and a traces link', async () => {
    mockGetTopQueries.mockResolvedValue(baseResponse);
    renderSection();

    await waitFor(() => expect(screen.getByText('select x from t where id in (?)')).toBeInTheDocument());
    expect(screen.getByText('GET')).toBeInTheDocument();
    expect(screen.getByText('oracle')).toBeInTheDocument();
    expect(screen.getByText('redis')).toBeInTheDocument();
    // The statement's TraceQL search opens in Explore; a row without one has no link.
    const links = screen.getAllByRole('link', { name: 'Traces that ran this query' });
    expect(links).toHaveLength(1);
    expect(links[0]).toHaveAttribute('href', expect.stringContaining('span.db.query.text'));
    expect(screen.getByText('240 database calls counted over 1h, 2 statements.', { exact: false })).toBeInTheDocument();
  });

  it('sorts by total time descending by default, and re-sorts by count', async () => {
    mockGetTopQueries.mockResolvedValue(baseResponse);
    renderSection();

    await waitFor(() => expect(screen.getByText('select x from t where id in (?)')).toBeInTheDocument());
    let rows = screen.getAllByRole('row').slice(1);
    expect(rows[0]).toHaveTextContent('select x from t where id in (?)'); // 800ms total leads

    fireEvent.click(screen.getByRole('button', { name: /Calls/ }));
    await waitFor(() => {
      const r = screen.getAllByRole('row').slice(1);
      expect(r[0]).toHaveTextContent('GET'); // 200 calls lead
    });
  });

  it('expands a statement on click', async () => {
    mockGetTopQueries.mockResolvedValue(baseResponse);
    renderSection();

    await waitFor(() => expect(screen.getByText('GET')).toBeInTheDocument());
    const stmt = screen.getByText('select x from t where id in (?)');
    expect(stmt).toHaveAttribute('title', 'Expand full statement');
    fireEvent.click(stmt);
    expect(stmt).toHaveAttribute('title', 'Collapse');
  });

  it('shows a graceful notice when trace search is unavailable', async () => {
    mockGetTopQueries.mockResolvedValue({
      mode: 'unavailable',
      queries: [],
      spans: 0,
      totalTimeMs: 0,
      statements: 0,
      windowSeconds: 3600,
      note: 'trace search unavailable (Tempo may be busy) — try a narrower range',
    });
    renderSection();

    await waitFor(() => expect(screen.getByText(/trace search unavailable/i)).toBeInTheDocument());
    expect(screen.queryByRole('table')).not.toBeInTheDocument();
  });

  it('shows an empty state when no statements were found', async () => {
    mockGetTopQueries.mockResolvedValue({
      mode: 'traceql',
      queries: [],
      spans: 0,
      totalTimeMs: 0,
      statements: 0,
      windowSeconds: 3600,
    });
    renderSection();

    await waitFor(() => expect(screen.getByText('No query statements found')).toBeInTheDocument());
  });

  it('says when only the top statements are listed, and when numbers are missing', async () => {
    mockGetTopQueries.mockResolvedValue({ ...baseResponse, statements: 80, incomplete: ['query p95'] });
    renderSection();

    await waitFor(() => expect(screen.getByText(/the 2 with the most total time shown/i)).toBeInTheDocument());
    expect(screen.getByText(/query p95/)).toBeInTheDocument();
  });
});
