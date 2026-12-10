import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { ServiceEndpointRow } from '../../../api/client';
import { ServiceEndpointsTable, sortEndpoints } from './ServiceEndpointsTable';

const row = (
  name: string,
  requests: number,
  totalSec: number,
  p95Ms: number,
  errorRate: number
): ServiceEndpointRow => ({
  name,
  kind: 'server',
  requests,
  rate: requests / 60,
  errors: (requests * errorRate) / 100,
  errorRate,
  p50Ms: p95Ms / 2,
  p95Ms,
  p99Ms: p95Ms * 2,
  totalSec,
});

const rows = [row('GET /a', 100, 5, 10, 0), row('GET /b', 10, 50, 900, 1), row('POST /c', 1, 1, 20, 50)];

describe('sortEndpoints', () => {
  it('sorts numbers largest first and names A-Z', () => {
    expect(sortEndpoints(rows, 'totalSec', 'desc').map((r) => r.name)).toEqual(['GET /b', 'GET /a', 'POST /c']);
    expect(sortEndpoints(rows, 'errorRate', 'desc').map((r) => r.name)).toEqual(['POST /c', 'GET /b', 'GET /a']);
    expect(sortEndpoints(rows, 'name', 'asc').map((r) => r.name)).toEqual(['GET /a', 'GET /b', 'POST /c']);
  });
});

describe('ServiceEndpointsTable', () => {
  const order = () => screen.getAllByText(/^\/(a|b|c)$/).map((el) => el.textContent);

  it('sorts by any column in one click, and opens a row', () => {
    const onOpen = jest.fn();
    render(
      <MemoryRouter>
        <ServiceEndpointsTable rows={rows} onOpen={onOpen} />
      </MemoryRouter>
    );
    expect(order()).toEqual(['/b', '/a', '/c']);
    fireEvent.click(screen.getByText('Error rate'));
    expect(order()).toEqual(['/c', '/b', '/a']);
    fireEvent.click(screen.getByText('p95'));
    expect(order()).toEqual(['/b', '/c', '/a']);
    fireEvent.click(screen.getByText('p95'));
    expect(order()).toEqual(['/a', '/c', '/b']);
    fireEvent.change(screen.getByPlaceholderText('Search endpoints'), { target: { value: 'post' } });
    expect(order()).toEqual(['/c']);
    fireEvent.click(screen.getByText('/c'));
    // The table's endpoints as searched and sorted come along, for stepping in the panel.
    expect(onOpen).toHaveBeenCalledWith('POST /c', 'server', [{ name: 'POST /c', kind: 'server' }]);
  });

  it('says when nothing matches', () => {
    render(
      <MemoryRouter>
        <ServiceEndpointsTable rows={[]} />
      </MemoryRouter>
    );
    expect(screen.getByText('No requests in this window.')).toBeInTheDocument();
  });

  it('clamps a page past the end, so Previous works at once', () => {
    const many = Array.from({ length: 30 }, (_, i) => row(`GET /e${String(i).padStart(2, '0')}`, 1, 30 - i, 1, 0));
    render(
      <MemoryRouter initialEntries={['/?sePage=4']}>
        <ServiceEndpointsTable rows={many} />
      </MemoryRouter>
    );
    expect(screen.getByText('Page 2 of 2')).toBeInTheDocument();
    fireEvent.click(screen.getByText('Previous'));
    expect(screen.getByText('Page 1 of 2')).toBeInTheDocument();
  });
});
