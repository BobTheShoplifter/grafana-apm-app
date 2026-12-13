import React from 'react';
import { act, render, screen } from '@testing-library/react';
import { ReplaySection } from './ReplaySection';
import { fetchReplay } from './fetchReplay';

jest.mock('./fetchReplay', () => ({
  ...jest.requireActual('./fetchReplay'),
  fetchReplay: jest.fn(),
}));

jest.mock('./LazyReplayPlayer', () => ({
  LazyReplayPlayer: () => <div>player</div>,
}));

const mockFetchReplay = jest.mocked(fetchReplay);

const props = {
  logsUid: 'loki-uid',
  service: 'checkout',
  sessionId: 'sess-1',
  fromMs: 1751500000000,
  toMs: 1751503600000,
  mode: 'recording' as const,
};

beforeEach(() => {
  mockFetchReplay.mockReset();
});

describe('ReplaySection', () => {
  it('aborts the replay read when it unmounts (another session, or the drawer closes)', () => {
    mockFetchReplay.mockReturnValue(new Promise(() => {}));
    const { unmount } = render(<ReplaySection {...props} autoLoad />);
    expect(screen.getByText(/Loading replay/)).toBeInTheDocument();
    const signal = mockFetchReplay.mock.calls[0][1]!;
    expect(signal.aborted).toBe(false);

    unmount();

    expect(signal.aborted).toBe(true);
  });

  it('reads the replay on the button, and aborts that read on unmount too', async () => {
    mockFetchReplay.mockReturnValue(new Promise(() => {}));
    const { unmount } = render(<ReplaySection {...props} />);
    expect(mockFetchReplay).not.toHaveBeenCalled();

    await act(async () => screen.getByRole('button', { name: 'Play replay' }).click());

    expect(mockFetchReplay).toHaveBeenCalledTimes(1);
    const signal = mockFetchReplay.mock.calls[0][1]!;
    unmount();
    expect(signal.aborted).toBe(true);
  });

  it('shows the replay once the read lands', async () => {
    mockFetchReplay.mockResolvedValue({ events: [], mode: 'recording', chunkCount: 1 });
    render(<ReplaySection {...props} autoLoad />);
    expect(await screen.findByText('player')).toBeInTheDocument();
    expect(mockFetchReplay).toHaveBeenCalledTimes(1);
  });
});
