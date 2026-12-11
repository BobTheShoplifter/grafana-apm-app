import React, { useCallback, useMemo } from 'react';
import { css } from '@emotion/css';
import { TimeRangePicker, useStyles2 } from '@grafana/ui';
import { GrafanaTheme2, rangeUtil, isDateTime, DateTime, TimeRange } from '@grafana/data';
import { TimeZone } from '@grafana/schema';
import { useTimeRange } from '../utils/timeRange';
import { useUrlParams } from '../utils/useUrlState';
import { RefreshControl } from './RefreshControl';

/**
 * The one universal time control for a service page: a Grafana TimeRangePicker
 * plus the house RefreshControl, both wired to the shared from/to URL params
 * (utils/timeRange). Replaces the per-tab SceneTimePicker/SceneRefreshPicker
 * and IssuesTab's interim quick-range combobox so every tab reads one window.
 *
 * Relative expressions (now-1h) are stored verbatim in the URL — exactly as
 * useTimeRange already persists them — so a refresh re-resolves them to fresh
 * timestamps. Absolute picks and move/zoom freeze the window as ISO strings
 * (dateMath.toDateTime, which useTimeRange resolves with, parses ISO_8601).
 * Every write goes through useUrlParams so from+to land in ONE atomic URL
 * transaction (one history entry).
 */

/** Grafana raw range endpoints are DateTime (absolute) or string (relative). */
function rawToUrlValue(v: DateTime | string): string {
  return isDateTime(v) ? v.toISOString() : v;
}

interface HeaderTimeControlsProps {
  /**
   * Called on every auto-refresh tick. Defaults to re-resolving a relative range (every
   * fetch on the shared from/to then refetches); a page with data that is not scoped to the
   * window (current alert state), or that refetches an absolute window too, passes its own.
   */
  onRefresh?: () => void;
}

export function HeaderTimeControls({ onRefresh }: HeaderTimeControlsProps = {}) {
  const styles = useStyles2(getStyles);
  const { refresh } = useTimeRange();

  // One row of its own: the picker is a block-level flex group, so beside it in a plain block
  // (the detail pages' right-hand header slot) the refresh control dropped below it.
  return (
    <div className={styles.row} data-testid="header-time-controls">
      <HeaderTimePicker />
      <RefreshControl onRefresh={onRefresh ?? refresh} />
    </div>
  );
}

/**
 * The shared time picker without the refresh control, for a page that keeps its own refresh:
 * the status boards, whose `refresh` param is an interval in milliseconds with a rotation
 * beside it (RefreshControl's `refresh` is a label such as "30s").
 */
export function HeaderTimePicker() {
  const { from, to, fromMs, toMs } = useTimeRange();
  const setParams = useUrlParams();

  // Re-resolve on every fromMs/toMs change so a refresh tick keeps the picker's
  // resolved value current for relative ranges (the raw text is unchanged).
  const value: TimeRange = useMemo(
    () => rangeUtil.convertRawToRange({ from, to }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [from, to, fromMs, toMs]
  );

  const onChange = useCallback(
    (next: TimeRange) => {
      setParams({ from: rawToUrlValue(next.raw.from), to: rawToUrlValue(next.raw.to) });
    },
    [setParams]
  );

  // Move/zoom operate on the resolved window and freeze it as absolute ISO.
  const shift = useCallback(
    (deltaSpans: number) => {
      const span = toMs - fromMs;
      setParams({
        from: new Date(fromMs + deltaSpans * span).toISOString(),
        to: new Date(toMs + deltaSpans * span).toISOString(),
      });
    },
    [fromMs, toMs, setParams]
  );

  const onMoveBackward = useCallback(() => shift(-1), [shift]);
  const onMoveForward = useCallback(() => shift(1), [shift]);

  const onZoom = useCallback(() => {
    const span = toMs - fromMs;
    const mid = (fromMs + toMs) / 2;
    setParams({
      from: new Date(mid - span).toISOString(),
      to: new Date(mid + span).toISOString(),
    });
  }, [fromMs, toMs, setParams]);

  // The app does not track a time zone in the URL; the picker renders in the
  // viewer's browser zone. Accept the callback to satisfy the API, no-op it.
  const onChangeTimeZone = useCallback((_tz: TimeZone) => {}, []);

  return (
    <TimeRangePicker
      value={value}
      onChange={onChange}
      onChangeTimeZone={onChangeTimeZone}
      onMoveBackward={onMoveBackward}
      onMoveForward={onMoveForward}
      onZoom={onZoom}
    />
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  row: css`
    display: flex;
    align-items: center;
    flex-wrap: nowrap;
    gap: ${theme.spacing(1)};
  `,
});
