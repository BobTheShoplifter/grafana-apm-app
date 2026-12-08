import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { RecentTraces, TraceViewToggle, useTraceListState } from './TraceViews';
import { EndpointTraceRow } from '../../api/client';

jest.mock('../../components/Profiles/ProfileActions', () => ({
  useProfilingAvailable: () => false,
  ProfileRequestButton: () => null,
  TracePointMenu: () => null,
}));
jest.mock('../../components/TraceDrawer/traceLinks', () => ({ openTraceDrawer: jest.fn() }));

const row = (id: string, startMs: number, durationMs: number, calls: number): EndpointTraceRow => ({
  traceId: id,
  spanId: `s${id}`,
  name: `GET /${id}`,
  startMs,
  durationMs,
  error: false,
  calls,
  breakdown: [{ label: 'self', type: 'self', ms: durationMs }],
});

const rows = [row('a', 3_000, 5, 2), row('b', 1_000, 900, 0), row('c', 2_000, 40, 11)];

function Page() {
  const [state, setState] = useTraceListState('tr');
  const location = useLocation();
  return (
    <>
      <TraceViewToggle state={state} onChange={setState} />
      <RecentTraces rows={rows} showName sort={state.sort} onSort={(sort) => setState({ ...state, sort })} />
      <output data-testid="search">{location.search}</output>
    </>
  );
}

const order = () => screen.getAllByText(/^GET \/[abc]$/).map((el) => el.textContent);
const header = (name: string) => screen.getByRole('columnheader', { name: new RegExp(`^${name}`) });

describe('RecentTraces sorting', () => {
  it('starts newest first and sorts by a clicked column, keeping the sort in the URL', () => {
    render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>
    );
    expect(order()).toEqual(['GET /a', 'GET /c', 'GET /b']);
    expect(header('Date')).toHaveAttribute('aria-sort', 'descending');
    expect(header('Duration')).toHaveAttribute('aria-sort', 'none');

    fireEvent.click(within(header('Duration')).getByRole('button'));
    expect(order()).toEqual(['GET /b', 'GET /c', 'GET /a']);
    expect(header('Duration')).toHaveAttribute('aria-sort', 'descending');
    expect(screen.getByTestId('search')).toHaveTextContent('?trSort=duration');

    fireEvent.click(within(header('Duration')).getByRole('button'));
    expect(order()).toEqual(['GET /a', 'GET /c', 'GET /b']);
    expect(header('Duration')).toHaveAttribute('aria-sort', 'ascending');
    expect(screen.getByTestId('search')).toHaveTextContent('?trSort=duration&trDir=asc');
  });

  it('restores the view and sort from the URL', () => {
    render(
      <MemoryRouter initialEntries={['/?trView=slowest&trSort=calls']}>
        <Page />
      </MemoryRouter>
    );
    expect(order()).toEqual(['GET /c', 'GET /a', 'GET /b']);
    expect(header('Calls')).toHaveAttribute('aria-sort', 'descending');
    expect(screen.getByRole('radio', { name: 'Slowest' })).toBeChecked();
  });

  it('switching views resets the sort to the view default', () => {
    render(
      <MemoryRouter initialEntries={['/?trSort=calls&trDir=asc']}>
        <Page />
      </MemoryRouter>
    );
    fireEvent.click(screen.getByRole('radio', { name: 'Slowest' }));
    expect(screen.getByTestId('search')).toHaveTextContent('?trView=slowest');
    expect(header('Duration')).toHaveAttribute('aria-sort', 'descending');
    expect(order()).toEqual(['GET /b', 'GET /c', 'GET /a']);
  });

  it('sorts from the keyboard: each header is a button', () => {
    render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>
    );
    const button = within(header('Endpoint')).getByRole('button');
    button.focus();
    expect(button).toHaveFocus();
    expect(button).toHaveAttribute('type', 'button');
  });
});
