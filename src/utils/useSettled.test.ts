import { act, renderHook } from '@testing-library/react';
import { useDelayedFlag, useSettled } from './useSettled';

describe('useDelayedFlag', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());

  it('shows a flag only once it has lasted 150ms, and drops it at once', () => {
    const { result, rerender } = renderHook(({ flag }) => useDelayedFlag(flag), { initialProps: { flag: true } });
    expect(result.current).toBe(false);
    act(() => jest.advanceTimersByTime(149));
    expect(result.current).toBe(false);
    act(() => jest.advanceTimersByTime(1));
    expect(result.current).toBe(true);
    rerender({ flag: false });
    expect(result.current).toBe(false);
    // A quick answer never shows.
    rerender({ flag: true });
    act(() => jest.advanceTimersByTime(100));
    rerender({ flag: false });
    act(() => jest.advanceTimersByTime(500));
    expect(result.current).toBe(false);
  });
});

describe('useSettled', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());

  it('opens when the top is done and stays open', () => {
    const { result, rerender } = renderHook(({ done }) => useSettled(done, 10_000), { initialProps: { done: false } });
    expect(result.current).toBe(false);
    rerender({ done: true });
    expect(result.current).toBe(true);
    rerender({ done: false });
    expect(result.current).toBe(true);
  });

  it('never waits forever', () => {
    const { result } = renderHook(() => useSettled(false, 10_000));
    act(() => jest.advanceTimersByTime(9_999));
    expect(result.current).toBe(false);
    act(() => jest.advanceTimersByTime(1));
    expect(result.current).toBe(true);
  });
});
