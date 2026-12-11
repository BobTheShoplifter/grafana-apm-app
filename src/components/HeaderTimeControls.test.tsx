import React, { useEffect } from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { HeaderTimeControls, HeaderTimePicker } from './HeaderTimeControls';

let currentSearch = '';
function SearchSpy() {
  const { search } = useLocation();
  useEffect(() => {
    currentSearch = search;
  }, [search]);
  return null;
}

function renderControls(route = '/?from=now-1h&to=now') {
  return render(
    <MemoryRouter initialEntries={[route]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
      <HeaderTimeControls />
      <SearchSpy />
    </MemoryRouter>
  );
}

describe('HeaderTimeControls', () => {
  it('renders the time picker with the relative range and the refresh control', () => {
    renderControls();
    // Grafana's TimeRangePicker labels the current range in its toolbar button.
    expect(screen.getByText(/Last 1 hour/i)).toBeInTheDocument();
    expect(screen.getByTestId('refresh-control')).toBeInTheDocument();
  });

  it('keeps a relative range relative in the URL', () => {
    renderControls('/?from=now-6h&to=now');
    expect(currentSearch).toContain('from=now-6h');
    expect(screen.getByText(/Last 6 hours/i)).toBeInTheDocument();
  });

  it('move-backward freezes the window as absolute ISO in ONE history update', async () => {
    renderControls('/?from=2026-07-04T10:00:00.000Z&to=2026-07-04T11:00:00.000Z');
    const back = screen.getByLabelText(/Move time range backwards/i);
    back.click();
    // One atomic write: both params flip to the shifted absolute hour.
    await waitFor(() => expect(currentSearch).toContain(encodeURIComponent('2026-07-04T09:00:00.000Z')));
    expect(currentSearch).toContain(encodeURIComponent('2026-07-04T10:00:00.000Z'));
    expect(currentSearch).not.toContain('now');
  });

  it("calls the page's own refresh on each tick when it passes one", () => {
    jest.useFakeTimers();
    try {
      const onRefresh = jest.fn();
      render(
        <MemoryRouter
          initialEntries={['/?from=2026-07-04T10:00:00.000Z&to=2026-07-04T11:00:00.000Z&refresh=30s']}
          future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
        >
          <HeaderTimeControls onRefresh={onRefresh} />
        </MemoryRouter>
      );
      act(() => {
        jest.advanceTimersByTime(30_000);
      });
      expect(onRefresh).toHaveBeenCalledTimes(1);
    } finally {
      jest.useRealTimers();
    }
  });

  it('the picker alone shows the window without a refresh control', () => {
    render(
      <MemoryRouter
        initialEntries={['/?from=2026-07-04T10:00:00.000Z&to=2026-07-04T11:00:00.000Z']}
        future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
      >
        <HeaderTimePicker />
      </MemoryRouter>
    );
    expect(screen.getByText('2026-07-04 10:00:00 to 2026-07-04 11:00:00')).toBeInTheDocument();
    expect(screen.queryByTestId('refresh-control')).not.toBeInTheDocument();
  });
});
