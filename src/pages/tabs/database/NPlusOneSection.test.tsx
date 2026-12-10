import React from 'react';
import { render, screen, fireEvent, renderHook, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { NPlusOneSection, useNPlusOne, WhereLine } from './NPlusOneSection';
import { NPlusOneChip } from './NPlusOneChip';
import * as analytics from '../../../api/analytics';
import { NPlusOneResponse } from '../../../api/analytics';

jest.mock('../../../api/analytics');
const mockGetNPlusOne = analytics.getNPlusOne as jest.MockedFunction<typeof analytics.getNPlusOne>;

const nplusoneResponse: NPlusOneResponse = {
  mode: 'traceql',
  requests: 1200,
  affectedRequests: 42,
  unattributed: 2,
  truncated: false,
  from: Date.UTC(2026, 0, 1, 10, 0),
  to: Date.UTC(2026, 0, 1, 11, 0),
  windowSeconds: 3600,
  threshold: 10,
  patterns: [
    {
      endpoint: 'GET /v1/items',
      endpointKind: 'server',
      dbSystem: 'redis',
      statement: 'GET',
      requests: 40,
      endpointRequests: 400,
      medianRepeats: 15,
      maxRepeats: 18,
      medianTimeMs: 82,
      medianShare: 0.64,
      totalTimeMs: 3300,
      where: {
        function: 'ItemsService.list',
        calls: 'ItemsService.fetchOne',
        iterations: 12,
        repeats: 12,
        of: 15,
        spanId: 'aaaaaaaaaaaaaaaa',
      },
      examples: [
        {
          traceId: '0000000000000000000000000000abcd',
          spanId: 'bbbbbbbbbbbbbbbb',
          repeats: 18,
          timeMs: 90,
          durationMs: 120,
          startMs: 1,
        },
        {
          traceId: '0000000000000000000000000000abce',
          spanId: 'cccccccccccccccc',
          repeats: 15,
          timeMs: 80,
          durationMs: 110,
          startMs: 2,
        },
      ],
      remediation: 'Batch the repeated lookups into one round-trip — use MGET.',
    },
    {
      endpoint: 'ReportJob.tick',
      endpointKind: 'job',
      dbSystem: 'postgresql',
      statement: 'SELECT * FROM orders WHERE id = ?',
      requests: 2,
      medianRepeats: 11,
      maxRepeats: 11,
      medianTimeMs: 20,
      medianShare: 0.1,
      totalTimeMs: 40,
      where: { inHandler: true, repeats: 11, of: 11 },
      examples: [],
      remediation: 'Replace the per-row queries with a JOIN.',
    },
  ],
};

const renderSection = (props: Partial<React.ComponentProps<typeof NPlusOneSection>> = {}) =>
  render(
    <MemoryRouter>
      <NPlusOneSection data={nplusoneResponse} loading={false} error={null} tracesUid="tempo-uid" {...props} />
    </MemoryRouter>
  );

describe('NPlusOneSection', () => {
  beforeEach(() => jest.clearAllMocks());

  it('shows one row per pattern with requests, repeats, time and share', () => {
    renderSection();
    expect(screen.getByText('2 patterns')).toBeInTheDocument();
    expect(screen.getByText('GET /v1/items')).toBeInTheDocument();
    expect(screen.getByText(/of 400 requests/)).toBeInTheDocument();
    expect(screen.getByText('(10%)', { exact: false })).toBeInTheDocument();
    expect(screen.getByText('15×')).toBeInTheDocument();
    expect(screen.getByText(/up to 18×/)).toBeInTheDocument();
    expect(screen.getByText('82.0ms')).toBeInTheDocument();
    expect(screen.getByText(/64% of it/)).toBeInTheDocument();
    expect(screen.getByText(/MGET/)).toBeInTheDocument();
  });

  it('says where the loop is', () => {
    renderSection();
    expect(screen.getByText('ItemsService.list')).toBeInTheDocument();
    expect(screen.getByText('ItemsService.fetchOne')).toBeInTheDocument();
    expect(screen.getByText(/12 of the 15 calls/)).toBeInTheDocument();
    expect(screen.getByText(/in the request handler itself/)).toBeInTheDocument();
    expect(screen.getByText(/scheduled job/)).toBeInTheDocument();
  });

  it('links the example traces to the trace drawer, the first one on the loop span', () => {
    renderSection();
    const first = screen.getByRole('link', { name: 'Example trace 1' });
    expect(first.getAttribute('href')).toContain('traceId=0000000000000000000000000000abcd');
    expect(first.getAttribute('href')).toContain('spanId=aaaaaaaaaaaaaaaa');
    const second = screen.getByRole('link', { name: 'Example trace 2' });
    expect(second.getAttribute('href')).toContain('spanId=cccccccccccccccc');
  });

  it('opens the endpoint page for a server endpoint', () => {
    const onOpenEndpoint = jest.fn();
    renderSection({ onOpenEndpoint });
    fireEvent.click(screen.getByRole('button', { name: 'GET /v1/items' }));
    expect(onOpenEndpoint).toHaveBeenCalledWith('GET /v1/items', 'server');
    // A job is no endpoint page.
    expect(screen.queryByRole('button', { name: 'ReportJob.tick' })).not.toBeInTheDocument();
  });

  it('notes how many requests were scanned and what was left out', () => {
    renderSection();
    expect(screen.getByText(/Scanned 1\D?200 requests in the last hour/)).toBeInTheDocument();
    expect(screen.getByText(/2 repeated statements ran outside any request/)).toBeInTheDocument();
  });

  it('says so when no request repeats a statement', () => {
    renderSection({ data: { ...nplusoneResponse, patterns: [], affectedRequests: 0, unattributed: 0 } });
    expect(screen.getByText(/No request ran the same statement 10 times or more/)).toBeInTheDocument();
    expect(screen.getByText('none')).toBeInTheDocument();
  });

  it('marks a lower bound when the search was truncated', () => {
    renderSection({ data: { ...nplusoneResponse, truncated: true } });
    expect(screen.getByText(/counts are a lower bound/)).toBeInTheDocument();
  });

  it('shows the note when Tempo did not answer', () => {
    renderSection({ data: { ...nplusoneResponse, mode: 'unavailable', patterns: [], note: 'Tempo is busy' } });
    expect(screen.getByText('Tempo is busy')).toBeInTheDocument();
  });

  it('shows loading, then an error', () => {
    const { rerender } = render(<NPlusOneSection data={null} loading={true} error={null} tracesUid="tempo-uid" />);
    expect(screen.getByText(/Checking every request/)).toBeInTheDocument();
    rerender(<NPlusOneSection data={null} loading={false} error="boom" tracesUid="tempo-uid" />);
    expect(screen.getByText(/Could not check for N\+1 queries: boom/)).toBeInTheDocument();
  });

  it('lists the call sites of a spread pattern', () => {
    render(
      <WhereLine
        where={{
          repeats: 0,
          of: 12,
          spread: [
            { function: 'A.run', count: 7 },
            { function: 'B.run', count: 5 },
          ],
        }}
      />
    );
    expect(screen.getByText(/No single loop/)).toBeInTheDocument();
    expect(screen.getByText('A.run')).toBeInTheDocument();
  });
});

describe('useNPlusOne', () => {
  it('scans once deps are set and not when skipped', async () => {
    mockGetNPlusOne.mockResolvedValue(nplusoneResponse);
    const { result } = renderHook(() => useNPlusOne('shop', 'api', 1000, 2000, 'tempo-uid'));
    await waitFor(() => expect(result.current.data).toEqual(nplusoneResponse));
    expect(mockGetNPlusOne).toHaveBeenCalledWith('shop', 'api', 1000, 2000, 'tempo-uid');
    mockGetNPlusOne.mockClear();
    renderHook(() => useNPlusOne('shop', 'api', 1000, 2000, 'tempo-uid', true));
    renderHook(() => useNPlusOne('shop', 'api', 1000, 2000, ''));
    expect(mockGetNPlusOne).not.toHaveBeenCalled();
  });
});

describe('NPlusOneChip', () => {
  it('counts the patterns and reacts to a click', () => {
    const onClick = jest.fn();
    render(<NPlusOneChip data={nplusoneResponse} onClick={onClick} />);
    fireEvent.click(screen.getByTestId('nplusone-chip'));
    expect(screen.getByText('2 N+1 patterns')).toBeInTheDocument();
    expect(onClick).toHaveBeenCalled();
  });

  it('is quiet with no data, unavailable, or none (unless asked)', () => {
    const { container, rerender } = render(<NPlusOneChip data={null} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<NPlusOneChip data={{ ...nplusoneResponse, mode: 'unavailable' }} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<NPlusOneChip data={{ ...nplusoneResponse, patterns: [] }} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<NPlusOneChip data={{ ...nplusoneResponse, patterns: [] }} showNone />);
    expect(screen.getByText(/No N\+1 queries/)).toBeInTheDocument();
  });
});
