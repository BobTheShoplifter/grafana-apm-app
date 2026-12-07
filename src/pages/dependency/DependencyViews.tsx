import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Badge, useStyles2 } from '@grafana/ui';
import { DependencyOperationRow, DependencyTraceRow } from '../../api/client';
import { openTraceDrawer } from '../../components/TraceDrawer/traceLinks';
import { formatErrorRate, formatRate } from '../../utils/format';
import { formatMs } from '../endpoint/format';

/** "1.2 h", "3.4 min", "12 s": total time spent waiting on a dependency. */
export function formatTotal(sec: number): string {
  if (sec >= 3600) {
    return `${(sec / 3600).toFixed(1)} h`;
  }
  if (sec >= 60) {
    return `${(sec / 60).toFixed(1)} min`;
  }
  return `${sec.toFixed(sec < 10 ? 2 : 0)} s`;
}

/** Operations called on the dependency, per calling service, busiest by total time first. */
export function DependencyOperations({
  rows,
  onOpenService,
}: {
  rows: DependencyOperationRow[];
  onOpenService?: (service: string) => void;
}) {
  const styles = useStyles2(getStyles);
  if (rows.length === 0) {
    return <p className={styles.empty}>No calls in the window.</p>;
  }
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Operation</th>
          <th>Calling service</th>
          <th className={styles.num}>Requests</th>
          <th className={styles.num}>Rate</th>
          <th className={styles.num}>Total time</th>
          <th className={styles.num}>p95</th>
          <th className={styles.num}>Error rate</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => (
          <tr key={`${r.service}|${r.operation}`}>
            <td className={styles.mono} title={r.operation}>
              {r.operation}
            </td>
            <td>
              {onOpenService ? (
                <a
                  className={styles.link}
                  href="#"
                  onClick={(e) => {
                    e.preventDefault();
                    onOpenService(r.service);
                  }}
                >
                  {r.service}
                </a>
              ) : (
                r.service
              )}
            </td>
            <td className={styles.num}>{Math.round(r.calls).toLocaleString()}</td>
            <td className={styles.num}>{formatRate(r.rate)}</td>
            <td className={styles.num}>{formatTotal(r.totalSec)}</td>
            <td className={styles.num}>{formatMs(r.p95Ms)}</td>
            <td className={r.errorRate > 0 ? styles.numError : styles.num}>{formatErrorRate(r.errorRate)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

/** The newest calls to the dependency; a row opens its trace. */
export function DependencyCalls({ rows }: { rows: DependencyTraceRow[] }) {
  const styles = useStyles2(getStyles);
  if (rows.length === 0) {
    return <p className={styles.empty}>No calls in the window.</p>;
  }
  const hasMethod = rows.some((r) => r.method);
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Date</th>
          <th>Service</th>
          <th>Operation</th>
          {hasMethod && <th>Method</th>}
          <th className={styles.num}>Duration</th>
          <th>Status</th>
          <th>Error</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => (
          <tr
            key={`${r.traceId}-${r.spanId}`}
            className={styles.row}
            onClick={() => openTraceDrawer(r.traceId, r.spanId)}
          >
            <td className={styles.nowrap}>{dateTimeFormat(r.startMs, { format: 'MMM DD HH:mm:ss.SSS' })}</td>
            <td>{r.service}</td>
            <td className={styles.mono} title={r.operation}>
              {r.operation}
            </td>
            {hasMethod && <td>{r.method}</td>}
            <td className={styles.num}>{formatMs(r.durationMs)}</td>
            <td>
              <Badge
                text={r.statusCode || (r.error ? 'error' : 'ok')}
                color={
                  r.error || Number(r.statusCode) >= 500 ? 'red' : Number(r.statusCode) >= 400 ? 'orange' : 'green'
                }
              />
            </td>
            <td className={styles.message} title={r.message}>
              {r.message}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  table: css`
    width: 100%;
    border-collapse: collapse;
    margin-top: ${theme.spacing(1)};
    font-size: ${theme.typography.bodySmall.fontSize};
    th {
      text-align: left;
      color: ${theme.colors.text.secondary};
      font-weight: ${theme.typography.fontWeightMedium};
      padding: ${theme.spacing(0.5, 1)};
      border-bottom: 1px solid ${theme.colors.border.medium};
    }
    td {
      padding: ${theme.spacing(0.75, 1)};
      border-bottom: 1px solid ${theme.colors.border.weak};
      vertical-align: middle;
    }
  `,
  row: css`
    cursor: pointer;
    &:hover {
      background: ${theme.colors.action.hover};
    }
  `,
  num: css`
    text-align: right !important;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  numError: css`
    text-align: right !important;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    color: ${theme.colors.error.text};
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    max-width: 360px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  nowrap: css`
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  `,
  message: css`
    max-width: 320px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    color: ${theme.colors.error.text};
  `,
  link: css`
    color: ${theme.colors.text.link};
  `,
  empty: css`
    color: ${theme.colors.text.secondary};
    margin: ${theme.spacing(1, 0)};
  `,
});
