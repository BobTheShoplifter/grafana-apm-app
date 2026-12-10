import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import * as analytics from '../../../api/analytics';
import { TopQueriesResponse, TopQuery } from '../../../api/analytics';
import { AllQueriesLink, NPlusOneNotice, SLOW_QUERY_ROWS, SlowQueries } from './SlowQueries';

jest.mock('../../../api/analytics');
const mockGetTopQueries = analytics.getTopQueries as jest.MockedFunction<typeof analytics.getTopQueries>;
const mockGetNPlusOne = analytics.getNPlusOne as jest.MockedFunction<typeof analytics.getNPlusOne>;

const query = (i: number, extra: Partial<TopQuery> = {}): TopQuery => ({
  statement: `SELECT * FROM t${i} WHERE id = ?`,
  dbSystem: 'postgresql',
  count: 100 - i,
  errors: 0,
  totalTimeMs: 1000 - i * 10,
  avgTimeMs: 10,
  p95Ms: 25,
  timeShare: 0.05,
  traceQL: `{span.db.query.text=~"SELECT \\\\* FROM t${i}.+?"}`,
  ...extra,
});

const response = (queries: TopQuery[]): TopQueriesResponse => ({
  mode: 'traceql',
  queries,
  spans: 12345,
  totalTimeMs: 20000,
  statements: queries.length,
  windowSeconds: 3600,
});

const renderSlow = () =>
  render(
    <MemoryRouter>
      <SlowQueries namespace="shop" service="api" tracesUid="tempo" fromMs={1000} toMs={3_601_000} />
    </MemoryRouter>
  );

describe('SlowQueries', () => {
  beforeEach(() => jest.clearAllMocks());

  it('shows the top statements with calls, p95, errors, time and a traces link', async () => {
    const rows = Array.from({ length: 15 }, (_, i) => query(i));
    rows[0] = query(0, { errors: 3, timeShare: 0.42, statement: '' });
    mockGetTopQueries.mockResolvedValue(response(rows));
    renderSlow();

    await waitFor(() => expect(screen.getByRole('table', { name: 'Slowest database queries' })).toBeInTheDocument());
    expect(screen.getAllByRole('row')).toHaveLength(SLOW_QUERY_ROWS + 1);
    expect(screen.getByText('(statement not recorded)')).toBeInTheDocument();
    expect(screen.getByTitle("42% of the service's database time")).toHaveTextContent('1.00s');
    const links = screen.getAllByRole('link', { name: 'Traces that ran this query' });
    expect(links[1]).toHaveAttribute('href', expect.stringContaining('explore'));
    expect(screen.getByText(/database calls, 20\.00s in total, 15 statements/)).toBeInTheDocument();
    expect(mockGetTopQueries).toHaveBeenCalledWith('shop', 'api', 1000, 3_601_000, 'tempo');
  });

  it('says when there are no database calls or Tempo did not answer', async () => {
    mockGetTopQueries.mockResolvedValue(response([]));
    const { unmount } = renderSlow();
    await waitFor(() => expect(screen.getByText('No database calls in the window.')).toBeInTheDocument());
    unmount();

    mockGetTopQueries.mockResolvedValue({ ...response([]), mode: 'unavailable', note: 'Tempo is busy' });
    renderSlow();
    await waitFor(() => expect(screen.getByText('Tempo is busy')).toBeInTheDocument());
  });
});

describe('AllQueriesLink', () => {
  it('opens the Database tab in one URL update, keeping the other params', () => {
    let search = '';
    function Spy() {
      search = useLocation().search;
      return null;
    }
    render(
      <MemoryRouter initialEntries={['/a/x/services/shop/api?tab=backend&from=now-6h']}>
        <AllQueriesLink />
        <Spy />
      </MemoryRouter>
    );
    fireEvent.click(screen.getByRole('button', { name: /All queries/ }));
    const params = new URLSearchParams(search);
    expect(params.get('tab')).toBe('database');
    expect(params.get('from')).toBe('now-6h');
  });
});

describe('NPlusOneNotice', () => {
  const nplusone: analytics.NPlusOneResponse = {
    mode: 'traceql',
    requests: 500,
    affectedRequests: 20,
    unattributed: 0,
    truncated: false,
    from: 0,
    to: 3_600_000,
    windowSeconds: 3600,
    threshold: 10,
    patterns: [
      {
        endpoint: 'GET /v1/items',
        endpointKind: 'server',
        dbSystem: 'redis',
        statement: 'GET',
        requests: 20,
        medianRepeats: 15,
        maxRepeats: 15,
        medianTimeMs: 80,
        medianShare: 0.5,
        totalTimeMs: 1600,
        examples: [],
        remediation: 'Use MGET.',
      },
    ],
  };

  function Where() {
    const loc = useLocation();
    return <div data-testid="where">{loc.search}</div>;
  }

  it('shows the N+1 count and the worst pattern, and opens the Database tab', async () => {
    mockGetNPlusOne.mockResolvedValue(nplusone);
    render(
      <MemoryRouter>
        <NPlusOneNotice namespace="shop" service="api" tracesUid="tempo" fromMs={1000} toMs={3_601_000} />
        <Where />
      </MemoryRouter>
    );
    await waitFor(() => expect(screen.getByText('1 N+1 pattern')).toBeInTheDocument());
    expect(screen.getByText('GET /v1/items')).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('nplusone-chip'));
    expect(screen.getByTestId('where').textContent).toContain('tab=database');
  });

  it('renders nothing without patterns', async () => {
    mockGetNPlusOne.mockResolvedValue({ ...nplusone, patterns: [] });
    const { container } = render(
      <MemoryRouter>
        <NPlusOneNotice namespace="shop" service="api" tracesUid="tempo" fromMs={1000} toMs={3_601_000} />
      </MemoryRouter>
    );
    await waitFor(() => expect(mockGetNPlusOne).toHaveBeenCalled());
    expect(container).toBeEmptyDOMElement();
  });
});
