/**
 * Drawer-facing replay section (#58/#67): a "Play replay" / "View snapshot"
 * button that fetches the session's chunks on demand and mounts the
 * lazy-loaded rrweb player. This module is cheap and eagerly bundled — only
 * the player itself (LazyReplayPlayer → ReplayPlayer) lives in a lazy chunk.
 */
import React, { Suspense, useEffect, useState } from 'react';
import { Alert, Button, Spinner } from '@grafana/ui';
import { fetchReplay, REPLAY_MAX_LINES, ReplayData, ReplayMode, ReplayQueryOptions } from './fetchReplay';
import { LazyReplayPlayer } from './LazyReplayPlayer';

/** Start recordings this long before the exception so the lead-up is visible. */
const SEEK_LEAD_MS = 10_000;

export interface ReplaySectionProps extends ReplayQueryOptions {
  /** Mode reported by probeReplay — decides the button wording before any chunks are fetched. */
  mode: ReplayMode;
  /** Absolute epoch-ms of the exception, when derivable — recordings seek to this minus 10s. */
  exceptionTsMs?: number;
  /**
   * Fetch immediately instead of waiting for the button. For callers where choosing the
   * session IS the click - the session list - so the viewer is not made to press twice.
   * The drawer leaves this off: there the replay is one detail among many and loading a
   * session's frames unasked would be wasteful.
   */
  autoLoad?: boolean;
}

export function ReplaySection({ mode, exceptionTsMs, autoLoad, ...query }: ReplaySectionProps) {
  // An auto-loading section starts out loading, so its mount effect only has to fetch.
  const [status, setStatus] = useState<'idle' | 'loading' | 'ready' | 'error'>(autoLoad ? 'loading' : 'idle');
  const [data, setData] = useState<ReplayData | null>(null);
  const [error, setError] = useState<string | null>(null);

  // Session switches remount this component (the drawer keys it by
  // sessionId), so no reset-on-change effect is needed here.
  const settle = (result: ReplayData | null) => {
    if (result) {
      setData(result);
      setStatus('ready');
    } else {
      setError('No replay chunks found for this session in the selected time range.');
      setStatus('error');
    }
  };
  const fail = (err: unknown) => {
    setError(err instanceof Error ? err.message : 'Failed to load replay data.');
    setStatus('error');
  };

  const load = () => {
    setStatus('loading');
    setError(null);
  };

  // Entering "loading" (the button, or the mount of an auto-loading section) reads the replay.
  // Callers key this component by session, so a mount means a new session and exactly one read.
  // A read is up to REPLAY_MAX_LINES / 1000 Loki requests in a row: leaving the section (the
  // drawer closes, or the list moves to another session) aborts it. State changes happen in the
  // promise callbacks, after the read settles.
  useEffect(() => {
    if (status !== 'loading') {
      return;
    }
    const controller = new AbortController();
    fetchReplay(query, controller.signal).then(
      (result) => {
        if (!controller.signal.aborted) {
          settle(result);
        }
      },
      (err) => {
        if (!controller.signal.aborted) {
          fail(err);
        }
      }
    );
    return () => controller.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [status]);

  if (status === 'idle') {
    const snapshot = mode === 'snapshot';
    return (
      <Button size="sm" variant="secondary" icon={snapshot ? 'camera' : 'play'} onClick={load}>
        {snapshot ? 'View snapshot' : 'Play replay'}
      </Button>
    );
  }

  if (status === 'loading') {
    return (
      <span>
        <Spinner inline /> Loading replay…
      </span>
    );
  }

  if (status === 'error' || !data) {
    return (
      <Alert severity="warning" title="Replay unavailable">
        {error ?? 'Failed to load replay data.'}
      </Alert>
    );
  }

  return (
    <>
      {data.truncated && (
        <Alert severity="info" title="Replay cut short">
          This session has more than {REPLAY_MAX_LINES.toLocaleString()} replay lines in the time range. The first ones
          are loaded, so the replay stops before the session ends.
        </Alert>
      )}
      <Suspense
        fallback={
          <span>
            <Spinner inline /> Loading player…
          </span>
        }
      >
        <LazyReplayPlayer
          events={data.events}
          mode={data.mode}
          seekToMs={data.mode === 'recording' && exceptionTsMs !== undefined ? exceptionTsMs - SEEK_LEAD_MS : undefined}
        />
      </Suspense>
    </>
  );
}
