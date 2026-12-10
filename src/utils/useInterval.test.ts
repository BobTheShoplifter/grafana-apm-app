import { act, renderHook } from '@testing-library/react';
import { REFRESH_INTERVALS, useInterval } from './useInterval';

describe('useInterval', () => {
  describe('REFRESH_INTERVALS', () => {
    it('provides 30s, 1m, and 5m options', () => {
      expect(REFRESH_INTERVALS).toHaveLength(3);
      expect(REFRESH_INTERVALS[0]).toEqual({ label: '30s', value: 30000 });
      expect(REFRESH_INTERVALS[1]).toEqual({ label: '1m', value: 60000 });
      expect(REFRESH_INTERVALS[2]).toEqual({ label: '5m', value: 300000 });
    });
  });

  describe('with a new callback on every render', () => {
    beforeEach(() => jest.useFakeTimers());
    afterEach(() => jest.useRealTimers());

    it('keeps counting down and refreshes on time', () => {
      const calls: number[] = [];
      // A new function each render, as a page passing useFetch's refetch does.
      const { result, rerender } = renderHook(({ n }) => useInterval(() => calls.push(n), 10_000), {
        initialProps: { n: 0 },
      });
      expect(result.current.secondsUntilRefresh).toBe(10);
      act(() => {
        jest.advanceTimersByTime(3_000);
      });
      rerender({ n: 1 });
      act(() => {
        jest.advanceTimersByTime(2_000);
      });
      rerender({ n: 2 });
      // The countdown kept going through the re-renders instead of freezing.
      expect(result.current.secondsUntilRefresh).toBe(5);
      act(() => {
        jest.advanceTimersByTime(5_000);
      });
      // The timer was not restarted by the re-renders: it fired at 10 s, with the latest callback.
      expect(calls).toEqual([2]);
      expect(result.current.secondsUntilRefresh).toBe(10);
    });
  });
});
