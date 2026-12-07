import React, { useMemo, useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Badge, Icon, Tooltip, useStyles2, useTheme2 } from '@grafana/ui';
import { TrafficPod } from '../../api/trafficShape';
import { Sparkline } from '../../components/Sparkline';
import { formatErrorRate, formatRate } from '../../utils/format';
import { formatMs, shortVersion, timeAgo } from './format';

type SortKey = 'pod' | 'rate' | 'requests' | 'errorRate' | 'p50Ms' | 'p95Ms' | 'p99Ms';

const COLUMNS: Array<{ key: SortKey; label: string; num: boolean }> = [
  { key: 'pod', label: 'Pod', num: false },
  { key: 'rate', label: 'Requests/s', num: true },
  { key: 'requests', label: 'Requests', num: true },
  { key: 'errorRate', label: 'Error rate', num: true },
  { key: 'p50Ms', label: 'p50', num: true },
  { key: 'p95Ms', label: 'p95', num: true },
  { key: 'p99Ms', label: 'p99', num: true },
];

const isOutlier = (p: TrafficPod) => (p.outliers?.length ?? 0) > 0;

/**
 * Sorts pods; pure, for tests. With no column chosen the pods that stand out come first, then
 * the busiest. Names sort A-Z first, numbers largest first.
 */
export function sortPods(pods: TrafficPod[], key: SortKey | null, dir: 'asc' | 'desc'): TrafficPod[] {
  const sign = dir === 'asc' ? 1 : -1;
  return [...pods].sort((a, b) => {
    if (!key) {
      return Number(isOutlier(b)) - Number(isOutlier(a)) || b.requests - a.requests || a.pod.localeCompare(b.pod);
    }
    const c = key === 'pod' ? a.pod.localeCompare(b.pod) : a[key] - b[key];
    return c * sign || a.pod.localeCompare(b.pod);
  });
}

/** "1 pod stands out", "2 pods stand out", or null. */
export function outlierSummary(pods: TrafficPod[]): string | null {
  const n = pods.filter(isOutlier).length;
  if (n === 0) {
    return null;
  }
  return n === 1 ? '1 pod stands out' : `${n} pods stand out`;
}

/**
 * The service's (or endpoint's) pods side by side, from every request span in the window, so
 * one bad pod shows: the pods that stand out from the others on p95 or error rate are flagged
 * and listed first.
 */
export function PodsTable({ pods }: { pods: TrafficPod[] }) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const [sort, setSort] = useState<{ key: SortKey | null; dir: 'asc' | 'desc' }>({ key: null, dir: 'desc' });
  const sorted = useMemo(() => sortPods(pods, sort.key, sort.dir), [pods, sort]);
  const named = pods.some((p) => p.pod);
  const hasVersion = pods.some((p) => p.version);

  if (pods.length === 0) {
    return <p className={styles.muted}>No requests in this window.</p>;
  }
  if (!named) {
    return <p className={styles.muted}>No pod names on these spans (resource attribute k8s.pod.name).</p>;
  }

  const onSort = (key: SortKey) =>
    setSort((s) =>
      s.key === key ? { key, dir: s.dir === 'asc' ? 'desc' : 'asc' } : { key, dir: key === 'pod' ? 'asc' : 'desc' }
    );

  return (
    <div>
      <table className={styles.table}>
        <thead>
          <tr>
            {COLUMNS.map((c) => (
              <th
                key={c.key}
                className={`${c.num ? styles.num : ''} ${styles.sortable}`}
                onClick={() => onSort(c.key)}
                aria-sort={sort.key === c.key ? (sort.dir === 'asc' ? 'ascending' : 'descending') : undefined}
              >
                {c.label}
                {sort.key === c.key && <Icon name={sort.dir === 'asc' ? 'arrow-up' : 'arrow-down'} size="sm" />}
              </th>
            ))}
            {hasVersion && <th>Version</th>}
            <th>Requests over the window</th>
            <th>Last request</th>
          </tr>
        </thead>
        <tbody>
          {sorted.map((p) => {
            const slow = p.outliers?.includes('latency');
            const erring = p.outliers?.includes('errors');
            return (
              <tr key={p.pod || '(none)'} className={isOutlier(p) ? styles.outlierRow : undefined}>
                <td className={styles.podCell}>
                  <span className={styles.pod} title={p.pod}>
                    {p.pod || '(no pod name)'}
                  </span>
                  {isOutlier(p) && (
                    <Tooltip content={(p.why ?? []).join('. ')}>
                      <span>
                        {slow && <Badge text="Slow" color="orange" icon="exclamation-triangle" />}
                        {erring && <Badge text="Errors" color="red" icon="exclamation-triangle" />}
                      </span>
                    </Tooltip>
                  )}
                </td>
                <td className={styles.num}>{formatRate(p.rate)}</td>
                <td className={styles.num}>{Math.round(p.requests).toLocaleString()}</td>
                <td className={erring ? styles.numFlag : p.errorRate > 0 ? styles.numError : styles.num}>
                  {formatErrorRate(p.errorRate)}
                </td>
                <td className={styles.num}>{formatMs(p.p50Ms)}</td>
                <td className={slow ? styles.numFlag : styles.num}>{formatMs(p.p95Ms)}</td>
                <td className={styles.num}>{formatMs(p.p99Ms)}</td>
                {hasVersion && (
                  <td className={styles.mono} title={p.version}>
                    {p.version ? shortVersion(p.version) : ''}
                  </td>
                )}
                <td>
                  <Sparkline data={p.buckets} color={theme.visualization.getColorByName('blue')} height={20} />
                </td>
                <td title={p.lastSeen ? dateTimeFormat(p.lastSeen) : undefined}>
                  {p.active || !p.lastSeen ? <Badge text="Active" color="green" /> : timeAgo(p.lastSeen)}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      <p className={styles.footnote}>
        A pod stands out when its p95 is at least twice the other pods&apos; (and 10ms more), or its error rate is at
        least twice theirs and too far above it to be chance. Pods with fewer than 100 requests are not judged.
        Requests/s counts the time each pod was serving.
      </p>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  footnote: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin: ${theme.spacing(1, 0, 0)};
  `,
  table: css`
    width: 100%;
    border-collapse: collapse;
    font-size: ${theme.typography.bodySmall.fontSize};
    th {
      text-align: left;
      color: ${theme.colors.text.secondary};
      font-weight: ${theme.typography.fontWeightMedium};
      padding: ${theme.spacing(0.5, 1)};
      border-bottom: 1px solid ${theme.colors.border.medium};
      white-space: nowrap;
    }
    td {
      padding: ${theme.spacing(0.75, 1)};
      border-bottom: 1px solid ${theme.colors.border.weak};
      vertical-align: middle;
    }
  `,
  sortable: css`
    cursor: pointer;
    user-select: none;
    &:hover {
      color: ${theme.colors.text.primary};
    }
    svg {
      margin-left: ${theme.spacing(0.5)};
    }
  `,
  outlierRow: css`
    background: ${theme.colors.warning.transparent};
  `,
  podCell: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    max-width: 420px;
  `,
  pod: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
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
  numFlag: css`
    text-align: right !important;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    color: ${theme.colors.error.text};
    font-weight: ${theme.typography.fontWeightBold};
  `,
});
