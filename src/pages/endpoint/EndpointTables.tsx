import React, { useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Badge, Button, RadioButtonGroup, useStyles2, useTheme2 } from '@grafana/ui';
import {
  EndpointErrorGroup,
  EndpointPeer,
  EndpointSpanRow,
  EndpointStatusErrors,
  EndpointVersion,
} from '../../api/client';
import { openTraceDrawer } from '../../components/TraceDrawer/traceLinks';
import { formatErrorRate, formatRate } from '../../utils/format';
import { formatMs, shortVersion, timeAgo } from './format';
import { statusCodeLabel } from './statusCodes';

/**
 * Deployed versions that served this endpoint in the window, newest first. With onCompare,
 * each version gets a Compare action (before against after its deploy).
 */
export function VersionsTable({
  versions,
  onCompare,
  emptyText = 'No version information on these spans (resource attribute service.version).',
}: {
  versions: EndpointVersion[];
  onCompare?: (version: string) => void;
  emptyText?: string;
}) {
  const styles = useStyles2(getStyles);
  if (versions.length === 0) {
    return <p className={styles.empty}>{emptyText}</p>;
  }
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Version</th>
          <th>First seen</th>
          <th>Last seen</th>
          <th className={styles.num}>Requests/s</th>
          <th className={styles.num}>Error rate</th>
          <th className={styles.num}>p95 latency</th>
          {onCompare && <th />}
        </tr>
      </thead>
      <tbody>
        {versions.map((v) => (
          <tr key={v.version}>
            <td className={styles.mono} title={v.version}>
              {shortVersion(v.version)}
            </td>
            <td title={dateTimeFormat(v.firstSeen)}>{timeAgo(v.firstSeen)}</td>
            <td title={dateTimeFormat(v.lastSeen)}>
              {v.active ? <Badge text="Active" color="green" /> : timeAgo(v.lastSeen)}
            </td>
            <td className={styles.num}>{formatRate(v.rate)}</td>
            <td className={v.errorRate > 0 ? styles.numError : styles.num}>{formatErrorRate(v.errorRate)}</td>
            <td className={styles.num}>{formatMs(v.p95Ms)}</td>
            {onCompare && (
              <td className={styles.num}>
                {v.version !== 'unknown' && (
                  <Button
                    size="sm"
                    variant="secondary"
                    fill="text"
                    onClick={() => onCompare(v.version)}
                    tooltip="Before against after this deploy"
                  >
                    Compare
                  </Button>
                )}
              </td>
            )}
          </tr>
        ))}
      </tbody>
    </table>
  );
}

/** Every downstream group, with what the map has no room for. */
export function DownstreamTable({
  peers,
  onOpenDependency,
  callShares,
}: {
  peers: EndpointPeer[];
  onOpenDependency?: (address: string) => void;
  /**
   * Span metrics: each share is of all the time the service spends in calls out, background
   * jobs included, and calls per request are unknown.
   */
  callShares?: boolean;
}) {
  const styles = useStyles2(getStyles);
  if (peers.length === 0) {
    return null;
  }
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Calls to</th>
          <th>Type</th>
          {!callShares && <th className={styles.num}>Calls/request</th>}
          <th className={styles.num}>Rate</th>
          <th className={styles.num}>Error rate</th>
          <th className={styles.num}>p95</th>
          {callShares ? (
            <th
              className={styles.shareCol}
              title="Span metrics cannot tell which calls happen inside requests: this is each host's share of all the time the service spends in calls out."
            >
              Share of call time, incl. background jobs
            </th>
          ) : (
            <th className={styles.shareCol}>% of endpoint time</th>
          )}
        </tr>
      </thead>
      <tbody>
        {peers.map((p) => {
          const open = p.address && onOpenDependency ? () => onOpenDependency(p.address!) : undefined;
          return (
            <tr key={p.key} className={open ? styles.clickable : undefined} onClick={open}>
              <td className={open ? styles.link : undefined}>{p.name}</td>
              <td>{p.type}</td>
              {!callShares && <td className={styles.num}>{p.perRequest.toFixed(2)}</td>}
              <td className={styles.num}>{formatRate(p.rate)}</td>
              <td className={p.errorRate > 0 ? styles.numError : styles.num}>{formatErrorRate(p.errorRate)}</td>
              <td className={styles.num}>{formatMs(p.p95Ms)}</td>
              <td>
                <ShareBar share={p.timeShare} />
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

function ShareBar({ share }: { share: number }) {
  const styles = useStyles2(getStyles);
  const pct = Math.round(Math.max(0, Math.min(1, share)) * 1000) / 10;
  return (
    <div className={styles.shareCell}>
      <div className={styles.shareTrack}>
        <div className={styles.shareFill} style={{ width: `${pct}%` }} />
      </div>
      <span className={styles.shareText}>{pct}%</span>
    </div>
  );
}

function Sparkline({ buckets }: { buckets: number[] }) {
  const theme = useTheme2();
  const w = 120;
  const h = 24;
  const max = Math.max(1, ...buckets);
  const bw = w / Math.max(1, buckets.length);
  return (
    <svg width={w} height={h} role="img" aria-label="Errors over the window">
      {buckets.map((v, i) => (
        <rect
          key={i}
          x={i * bw}
          y={h - (v / max) * h}
          width={Math.max(1, bw - 1)}
          height={(v / max) * h}
          fill={theme.colors.error.main}
        />
      ))}
    </svg>
  );
}

/**
 * Failed requests by status code, HTTP or gRPC, over the window (span metrics), with their
 * volume per step. `since` is set when span metrics carry the status code only from that time on.
 */
export function StatusErrors({ rows, since }: { rows: EndpointStatusErrors[]; since?: number }) {
  const styles = useStyles2(getStyles);
  if (rows.length === 0) {
    return null;
  }
  return (
    <>
      <div className={styles.caption}>
        Failed requests by status code
        {since ? `, since ${dateTimeFormat(since)} (span metrics carry it from then on)` : ''}
      </div>
      <table className={styles.table}>
        <thead>
          <tr>
            <th>Status</th>
            <th className={styles.num}>Count</th>
            <th>Volume</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={`${r.protocol ?? ''}|${r.statusCode}`}>
              <td>{statusCodeLabel(r.statusCode, r.protocol)}</td>
              <td className={styles.num}>{Math.round(r.count).toLocaleString()}</td>
              <td>{r.buckets.length > 1 && <Sparkline buckets={r.buckets} />}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  );
}

/** Kinds of error in the endpoint's requests, newest first; a row opens its newest trace. */
export function ErrorGroups({
  groups,
  whereLabel = 'Where',
  whereFallback = 'this endpoint',
}: {
  groups: EndpointErrorGroup[];
  /** Header of the column naming where the error happened. */
  whereLabel?: string;
  /** Shown when an error has no `where` (it is on the page's own span). */
  whereFallback?: string;
}) {
  const styles = useStyles2(getStyles);
  if (groups.length === 0) {
    return <p className={styles.empty}>No errors in the window.</p>;
  }
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Error</th>
          <th>{whereLabel}</th>
          <th className={styles.num}>Count</th>
          <th>Volume</th>
          <th>Last seen</th>
          <th>First seen</th>
        </tr>
      </thead>
      <tbody>
        {groups.map((g) => {
          const open = g.traceId ? () => openTraceDrawer(g.traceId!, g.spanId) : undefined;
          const title = g.type || (g.statusCode ? `HTTP ${g.statusCode}` : 'Error');
          return (
            <tr
              key={`${g.where}|${g.type}|${g.statusCode}`}
              className={open ? styles.clickable : undefined}
              onClick={open}
            >
              <td>
                <div className={styles.errorTitle}>
                  {title}
                  {g.type && g.statusCode && g.statusCode !== g.type && (
                    <Badge text={g.statusCode} color="red" className={styles.badge} />
                  )}
                </div>
                {g.message && (
                  <div className={styles.errorMessage} title={g.message}>
                    {g.message}
                  </div>
                )}
              </td>
              <td className={styles.mono}>{g.where || whereFallback}</td>
              <td className={styles.num}>{Math.round(g.count)}</td>
              <td>
                <Sparkline buckets={g.buckets} />
              </td>
              <td title={dateTimeFormat(g.lastSeen)}>{timeAgo(g.lastSeen)}</td>
              <td title={dateTimeFormat(g.firstSeen)}>{timeAgo(g.firstSeen)}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

/** Spans inside the endpoint's requests (downstream) or around them (upstream). */
export function SpanSummary({ downstream, upstream }: { downstream: EndpointSpanRow[]; upstream: EndpointSpanRow[] }) {
  const styles = useStyles2(getStyles);
  const [side, setSide] = useState<'downstream' | 'upstream'>('downstream');
  const rows = side === 'downstream' ? downstream : upstream;
  return (
    <>
      <RadioButtonGroup
        size="sm"
        value={side}
        onChange={(v) => setSide(v === 'upstream' ? 'upstream' : 'downstream')}
        options={[
          { label: 'Downstream', value: 'downstream', description: 'Spans inside each request' },
          { label: 'Upstream', value: 'upstream', description: 'Spans that contain each request' },
        ]}
      />
      {rows.length === 0 ? (
        <p className={styles.empty}>No {side} spans in the window.</p>
      ) : (
        <table className={styles.table}>
          <thead>
            <tr>
              <th>Service</th>
              <th>Span</th>
              <th>Kind</th>
              <th className={styles.num}>Avg spans/request</th>
              <th className={styles.num}>Avg duration</th>
              <th className={styles.num}>Error rate</th>
              {side === 'downstream' && <th className={styles.shareCol}>% of endpoint time</th>}
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={`${r.service}|${r.span}|${r.kind}`}>
                <td>{r.service}</td>
                <td className={styles.mono} title={r.span}>
                  {r.span}
                </td>
                <td>{r.kind}</td>
                <td className={styles.num}>{r.perRequest.toFixed(2)}</td>
                <td className={styles.num}>{formatMs(r.avgMs)}</td>
                <td className={r.errorRate > 0 ? styles.numError : styles.num}>{formatErrorRate(r.errorRate)}</td>
                {side === 'downstream' && (
                  <td>
                    <ShareBar share={r.timeShare} />
                  </td>
                )}
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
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
    max-width: 420px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  clickable: css`
    cursor: pointer;
    &:hover {
      background: ${theme.colors.action.hover};
    }
  `,
  link: css`
    color: ${theme.colors.text.link};
  `,
  empty: css`
    color: ${theme.colors.text.secondary};
    margin: ${theme.spacing(1, 0)};
  `,
  caption: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin-top: ${theme.spacing(1)};
  `,
  errorTitle: css`
    font-weight: ${theme.typography.fontWeightMedium};
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
  `,
  errorMessage: css`
    color: ${theme.colors.text.secondary};
    max-width: 560px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  badge: css`
    margin-left: ${theme.spacing(0.5)};
  `,
  shareCol: css`
    width: 22%;
  `,
  shareCell: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
  `,
  shareTrack: css`
    flex: 1;
    height: 8px;
    border-radius: 2px;
    background: ${theme.colors.background.canvas};
    overflow: hidden;
  `,
  shareFill: css`
    height: 100%;
    background: ${theme.colors.primary.main};
  `,
  shareText: css`
    width: 48px;
    text-align: right;
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.text.secondary};
  `,
});
