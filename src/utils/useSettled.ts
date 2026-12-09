import { useEffect, useState } from 'react';

/**
 * True once `flag` has stayed true for `delayMs`, false as soon as it is false. For a loading
 * state that should not flash when the answer comes at once.
 */
export function useDelayedFlag(flag: boolean, delayMs = 150): boolean {
  const [shown, setShown] = useState(false);
  const [previous, setPrevious] = useState(flag);
  // Back to hidden as soon as the flag drops, so the next time waits again.
  if (previous !== flag) {
    setPrevious(flag);
    if (!flag && shown) {
      setShown(false);
    }
  }
  useEffect(() => {
    if (!flag) {
      return;
    }
    const t = setTimeout(() => setShown(true), delayMs);
    return () => clearTimeout(t);
  }, [flag, delayMs]);
  return flag && shown;
}

/**
 * True once `done` has been true (and from then on), or `timeoutMs` after mount at the latest:
 * a gate for work that should wait for the top of a page, but never wait forever.
 */
export function useSettled(done: boolean, timeoutMs = 10_000): boolean {
  const [settled, setSettled] = useState(done);
  if (done && !settled) {
    setSettled(true);
  }
  useEffect(() => {
    if (settled) {
      return;
    }
    const t = setTimeout(() => setSettled(true), timeoutMs);
    return () => clearTimeout(t);
  }, [settled, timeoutMs]);
  return settled || done;
}
