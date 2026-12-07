import React, { useEffect, useMemo, useRef, useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Badge, RadioButtonGroup, useStyles2, useTheme2 } from '@grafana/ui';
import { EndpointTracePoint, EndpointTraceRow } from '../../api/client';
import { openTraceDrawer } from '../../components/TraceDrawer/traceLinks';
import { ProfileRequestButton, TracePointMenu, useProfilingAvailable } from '../../components/Profiles/ProfileActions';
import { formatMs } from './format';

const PALETTE = ['orange', 'purple', 'green', 'yellow', 'red', 'light-blue', 'dark-orange', 'dark-purple'];

/** One color per breakdown label, stable across the scatter, bars and legend. */
export function useBreakdownColors(rows: EndpointTraceRow[]): Map<string, string> {
  const theme = useTheme2();
  return useMemo(() => {
    const colors = new Map<string, string>([['self', theme.visualization.getColorByName('blue')]]);
    let i = 0;
    for (const row of rows) {
      for (const part of row.breakdown) {
        if (!colors.has(part.label)) {
          colors.set(part.label, theme.visualization.getColorByName(PALETTE[i++ % PALETTE.length]));
        }
      }
    }
    return colors;
  }, [rows, theme]);
}

function useWidth<T extends HTMLElement>(): [React.RefObject<T>, number] {
  const ref = useRef<T>(null);
  const [width, setWidth] = useState(800);
  useEffect(() => {
    const el = ref.current;
    if (!el) {
      return;
    }
    const observer = new ResizeObserver((entries) => setWidth(Math.max(320, entries[0].contentRect.width)));
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  return [ref, width];
}

const PAD = { left: 52, right: 12, top: 10, bottom: 26 };
const HEIGHT = 220;

/**
 * Sampled request durations over the window (the backend searches each slice of it
 * separately so the sample covers the whole range). Click a dot to open that trace.
 */
export function TraceScatter({ points, fromMs, toMs }: { points: EndpointTracePoint[]; fromMs: number; toMs: number }) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const [ref, width] = useWidth<HTMLDivElement>();
  const [scale, setScale] = useState<'log' | 'linear'>('log');
  // With profiles, a dot offers its trace or its profile; without, it opens the trace.
  const canProfile = useProfilingAvailable();
  const [menu, setMenu] = useState<{ p: EndpointTracePoint; x: number; y: number } | null>(null);

  const plotW = width - PAD.left - PAD.right;
  const plotH = HEIGHT - PAD.top - PAD.bottom;
  const maxD = Math.max(1, ...points.map((p) => p.d));
  const minD = Math.max(0.01, Math.min(...points.map((p) => p.d), maxD));
  const logMin = Math.floor(Math.log10(minD));
  const logMax = Math.ceil(Math.log10(maxD));
  const y = (d: number) => {
    if (scale === 'linear') {
      return PAD.top + plotH - (d / maxD) * plotH;
    }
    const span = Math.max(1, logMax - logMin);
    return PAD.top + plotH - ((Math.log10(Math.max(d, 0.001)) - logMin) / span) * plotH;
  };
  const x = (t: number) => PAD.left + ((t - fromMs) / Math.max(1, toMs - fromMs)) * plotW;

  const yTicks =
    scale === 'log'
      ? Array.from({ length: Math.max(1, logMax - logMin) + 1 }, (_, i) => Math.pow(10, logMin + i))
      : [0, 0.25, 0.5, 0.75, 1].map((f) => f * maxD);
  const xTicks = Array.from({ length: 6 }, (_, i) => fromMs + ((toMs - fromMs) * i) / 5);
  const spanDays = (toMs - fromMs) / 86400000;
  const xFormat = spanDays > 2 ? 'MMM D HH:mm' : 'HH:mm';
  const errors = points.filter((p) => p.e).length;

  return (
    <div className={styles.scatterWrap}>
      <div className={styles.scatterHead}>
        <span className={styles.muted}>
          {points.length} sampled requests{errors > 0 ? `, ${errors} with errors` : ''}. Click a dot to open its trace
          {canProfile ? ' or profile' : ''}.
        </span>
        <RadioButtonGroup
          size="sm"
          value={scale}
          onChange={(v) => setScale(v === 'linear' ? 'linear' : 'log')}
          options={[
            { label: 'Linear', value: 'linear' },
            { label: 'Log', value: 'log' },
          ]}
        />
      </div>
      <div ref={ref}>
        <svg
          width={width}
          height={HEIGHT}
          role="img"
          aria-label="Request duration over time, one dot per sampled request"
        >
          {yTicks.map((v) => (
            <g key={`y${v}`}>
              <line x1={PAD.left} x2={width - PAD.right} y1={y(v)} y2={y(v)} stroke={theme.colors.border.weak} />
              <text x={PAD.left - 6} y={y(v) + 4} textAnchor="end" className={styles.axis}>
                {formatMs(v)}
              </text>
            </g>
          ))}
          {xTicks.map((t) => (
            <text key={`x${t}`} x={x(t)} y={HEIGHT - 6} textAnchor="middle" className={styles.axis}>
              {dateTimeFormat(t, { format: xFormat })}
            </text>
          ))}
          {points.map((p) => (
            <circle
              key={`${p.traceId}-${p.spanId}`}
              cx={x(p.t)}
              cy={y(p.d)}
              r={3}
              fill={p.e ? theme.colors.error.main : theme.colors.success.main}
              fillOpacity={0.7}
              className={styles.dot}
              onClick={(e) =>
                canProfile ? setMenu({ p, x: e.clientX, y: e.clientY }) : openTraceDrawer(p.traceId, p.spanId)
              }
            >
              <title>{`${dateTimeFormat(p.t, { format: 'YYYY-MM-DD HH:mm:ss' })} · ${formatMs(p.d)}${p.e ? ' · error' : ''}`}</title>
            </circle>
          ))}
        </svg>
      </div>
      {menu && (
        <TracePointMenu
          x={menu.x}
          y={menu.y}
          traceId={menu.p.traceId}
          spanId={menu.p.spanId}
          onClose={() => setMenu(null)}
        />
      )}
    </div>
  );
}

/** A request's time split into the service's own time and each kind of call. */
export function BreakdownBar({ row, colors }: { row: EndpointTraceRow; colors: Map<string, string> }) {
  const styles = useStyles2(getStyles);
  const total = row.breakdown.reduce((s, p) => s + p.ms, 0) || 1;
  return (
    <div className={styles.bar} title={row.breakdown.map((p) => `${p.label}: ${formatMs(p.ms)}`).join('\n')}>
      {row.breakdown
        .filter((p) => p.ms > 0)
        .map((p) => (
          <span key={p.label} style={{ width: `${(p.ms / total) * 100}%`, background: colors.get(p.label) }} />
        ))}
    </div>
  );
}

export function BreakdownLegend({ colors }: { colors: Map<string, string> }) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.legend}>
      {Array.from(colors.entries()).map(([label, color]) => (
        <span key={label} className={styles.legendItem}>
          <span className={styles.swatch} style={{ background: color }} />
          {label}
        </span>
      ))}
    </div>
  );
}

/** The newest requests; click one to open its trace. */
export function RecentTraces({ rows, showName }: { rows: EndpointTraceRow[]; showName?: boolean }) {
  const styles = useStyles2(getStyles);
  const colors = useBreakdownColors(rows);
  const hasIp = rows.some((r) => r.clientIp);
  const hasMethod = rows.some((r) => r.method);
  const canProfile = useProfilingAvailable();
  return (
    <>
      <BreakdownLegend colors={colors} />
      <table className={styles.table}>
        <thead>
          <tr>
            <th>Date</th>
            {showName && <th>Endpoint</th>}
            <th className={styles.num}>Duration</th>
            {hasMethod && <th>Method</th>}
            <th>Status</th>
            <th className={styles.barCol}>Latency breakdown</th>
            <th className={styles.num}>Calls</th>
            <th>Error</th>
            {hasIp && <th>Client IP</th>}
            {canProfile && <th aria-label="Profile" />}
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
              {showName && (
                <td className={styles.endpoint} title={r.name}>
                  {r.name}
                </td>
              )}
              <td className={styles.num}>{formatMs(r.durationMs)}</td>
              {hasMethod && <td>{r.method}</td>}
              <td>
                <Badge
                  text={r.statusCode || (r.error ? 'error' : 'ok')}
                  color={
                    r.error || Number(r.statusCode) >= 500 ? 'red' : Number(r.statusCode) >= 400 ? 'orange' : 'green'
                  }
                />
              </td>
              <td className={styles.barCol}>
                <BreakdownBar row={r} colors={colors} />
              </td>
              <td className={styles.num}>{r.calls}</td>
              <td className={styles.message} title={r.message}>
                {r.message}
              </td>
              {hasIp && <td className={styles.nowrap}>{r.clientIp}</td>}
              {canProfile && (
                <td>
                  <ProfileRequestButton traceId={r.traceId} spanId={r.spanId} />
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </table>
    </>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  scatterWrap: css`
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    padding: ${theme.spacing(1)};
    margin-bottom: ${theme.spacing(2)};
  `,
  scatterHead: css`
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-bottom: ${theme.spacing(0.5)};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  axis: css`
    font-size: 10px;
    fill: ${theme.colors.text.secondary};
    font-variant-numeric: tabular-nums;
  `,
  dot: css`
    cursor: pointer;
    &:hover {
      fill-opacity: 1;
      stroke: ${theme.colors.text.primary};
    }
  `,
  bar: css`
    display: flex;
    height: 10px;
    width: 100%;
    min-width: 120px;
    border-radius: 2px;
    overflow: hidden;
    background: ${theme.colors.background.canvas};
    span {
      display: block;
      height: 100%;
    }
  `,
  barCol: css`
    width: 28%;
  `,
  legend: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(2)};
    margin-bottom: ${theme.spacing(1)};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
  `,
  legendItem: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
  `,
  swatch: css`
    width: 10px;
    height: 10px;
    border-radius: 2px;
    display: inline-block;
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
    }
    td {
      padding: ${theme.spacing(0.5, 1)};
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
  nowrap: css`
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  `,
  endpoint: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    max-width: 280px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  message: css`
    max-width: 280px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    color: ${theme.colors.error.text};
  `,
});
