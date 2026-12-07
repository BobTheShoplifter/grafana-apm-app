import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { useStyles2, useTheme2 } from '@grafana/ui';
import { EndpointPeer } from '../../api/client';
import { formatErrorRate, formatRate } from '../../utils/format';
import { formatMs } from './format';

const NODE_W = 230;
const NODE_H = 56;
const ROW_H = 72;
const WIDTH = 980;
const MAX_NODES = 8;

interface Props {
  endpoint: string;
  /** Second line of the center node: the service (endpoint page) or a summary (service page). */
  service: string;
  rate: number;
  errorRate: number;
  upstreams: EndpointPeer[];
  untracedRate: number;
  downstreams: EndpointPeer[];
  /** Span metrics: timeShare is a share of all call time (background jobs too), perRequest unknown. */
  callShares?: boolean;
  onOpenService?: (service: string) => void;
  onOpenDependency?: (address: string) => void;
}

interface MapNode {
  key: string;
  title: string;
  subtitle: string;
  stats: string;
  error: boolean;
  type: string;
  onClick?: () => void;
}

function column(nodes: MapNode[], x: number, height: number) {
  const top = (height - nodes.length * ROW_H) / 2 + (ROW_H - NODE_H) / 2;
  return nodes.map((n, i) => ({ ...n, x, y: top + i * ROW_H }));
}

/**
 * Callers → this endpoint → what it calls, like an APM dependency map. Edge labels carry the
 * call rate; a red edge has errors. Callers are the parent spans of the endpoint's requests;
 * requests without a traced parent show as "untraced callers".
 */
export function DependencyMap(props: Props) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const left: MapNode[] = props.upstreams.slice(0, MAX_NODES).map((u) => ({
    key: u.key,
    title: u.name || 'unknown service',
    subtitle: 'calls this endpoint',
    stats: `${formatRate(u.rate)} · ${formatErrorRate(u.errorRate)} err`,
    error: u.errorRate > 0,
    type: 'service',
    onClick: u.service && props.onOpenService ? () => props.onOpenService!(u.service!) : undefined,
  }));
  if (props.untracedRate > 0.0001) {
    left.push({
      key: 'untraced',
      title: 'Untraced callers',
      subtitle: 'browsers, clients, probes',
      stats: formatRate(props.untracedRate),
      error: false,
      type: 'other',
    });
  }
  const right: MapNode[] = props.downstreams.slice(0, MAX_NODES).map((d) => ({
    key: d.key,
    title: d.name,
    subtitle: props.callShares
      ? `p95 ${formatMs(d.p95Ms)}`
      : `${d.perRequest.toFixed(1)} calls/request · p95 ${formatMs(d.p95Ms)}`,
    stats: `${formatRate(d.rate)} · ${formatErrorRate(d.errorRate)} err · ${Math.round(d.timeShare * 100)}% of ${
      props.callShares ? 'call time' : 'time'
    }`,
    error: d.errorRate > 0,
    type: d.type,
    onClick: d.address && props.onOpenDependency ? () => props.onOpenDependency!(d.address!) : undefined,
  }));

  const rows = Math.max(left.length, right.length, 1);
  const height = rows * ROW_H + 16;
  const lx = 8;
  const cx = (WIDTH - NODE_W) / 2;
  const rx = WIDTH - NODE_W - 8;
  const leftNodes = column(left, lx, height);
  const rightNodes = column(right, rx, height);
  const center = { x: cx, y: (height - NODE_H) / 2 };

  const typeColor = (type: string) =>
    ({
      service: theme.visualization.getColorByName('blue'),
      database: theme.visualization.getColorByName('orange'),
      http: theme.visualization.getColorByName('purple'),
      messaging: theme.visualization.getColorByName('green'),
    })[type] ?? theme.colors.text.secondary;

  const edge = (x1: number, y1: number, x2: number, y2: number, error: boolean, key: string) => {
    const mid = (x1 + x2) / 2;
    return (
      <path
        key={key}
        d={`M ${x1} ${y1} C ${mid} ${y1}, ${mid} ${y2}, ${x2} ${y2}`}
        fill="none"
        stroke={error ? theme.colors.error.main : theme.colors.border.strong}
        strokeWidth={1.5}
        markerEnd="url(#ep-arrow)"
      />
    );
  };

  const node = (n: MapNode & { x: number; y: number }, highlight = false) => (
    <g
      key={n.key}
      transform={`translate(${n.x}, ${n.y})`}
      className={n.onClick ? styles.clickable : undefined}
      onClick={n.onClick}
      role={n.onClick ? 'link' : undefined}
    >
      <title>{n.title}</title>
      <rect
        width={NODE_W}
        height={NODE_H}
        rx={4}
        fill={theme.colors.background.primary}
        stroke={
          highlight ? theme.colors.primary.main : n.error ? theme.colors.error.border : theme.colors.border.medium
        }
        strokeWidth={highlight ? 2 : 1}
      />
      <rect width={4} height={NODE_H} rx={2} fill={typeColor(n.type)} />
      <text x={14} y={20} className={styles.title}>
        {clip(n.title, 30)}
      </text>
      <text x={14} y={36} className={styles.sub}>
        {clip(n.subtitle, 38)}
      </text>
      <text x={14} y={50} className={n.error ? styles.statsError : styles.sub}>
        {clip(n.stats, 40)}
      </text>
    </g>
  );

  return (
    <div className={styles.wrap}>
      <svg
        viewBox={`0 0 ${WIDTH} ${height}`}
        className={styles.svg}
        role="img"
        aria-label={`Callers of ${props.endpoint} and the calls it makes`}
      >
        <defs>
          <marker id="ep-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto">
            <path d="M 0 0 L 10 5 L 0 10 z" fill={theme.colors.border.strong} />
          </marker>
        </defs>
        {leftNodes.map((n) =>
          edge(n.x + NODE_W, n.y + NODE_H / 2, center.x, center.y + NODE_H / 2, n.error, `e-${n.key}`)
        )}
        {rightNodes.map((n) =>
          edge(center.x + NODE_W, center.y + NODE_H / 2, n.x, n.y + NODE_H / 2, n.error, `e-${n.key}`)
        )}
        {leftNodes.map((n) => node(n))}
        {node(
          {
            key: 'self',
            title: props.endpoint,
            subtitle: props.service,
            stats: `${formatRate(props.rate)} · ${formatErrorRate(props.errorRate)} err`,
            error: props.errorRate > 0,
            type: 'service',
            x: center.x,
            y: center.y,
          },
          true
        )}
        {rightNodes.map((n) => node(n))}
        {left.length === 0 && (
          <text x={lx} y={center.y + NODE_H / 2} className={styles.sub}>
            No callers in the window
          </text>
        )}
        {right.length === 0 && (
          <text x={rx} y={center.y + NODE_H / 2} className={styles.sub}>
            Makes no outbound calls
          </text>
        )}
      </svg>
      {(props.upstreams.length > MAX_NODES || props.downstreams.length > MAX_NODES) && (
        <div className={styles.more}>Showing the {MAX_NODES} busiest on each side; the tables below list all.</div>
      )}
    </div>
  );
}

function clip(s: string, n: number): string {
  return s.length > n ? `${s.slice(0, n - 1)}…` : s;
}

const getStyles = (theme: GrafanaTheme2) => ({
  wrap: css`
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    padding: ${theme.spacing(1)};
    background: ${theme.colors.background.secondary};
    overflow-x: auto;
  `,
  svg: css`
    width: 100%;
    max-width: ${WIDTH}px;
    margin: 0 auto;
    min-width: 760px;
    height: auto;
    display: block;
  `,
  title: css`
    font-size: 13px;
    font-weight: ${theme.typography.fontWeightMedium};
    fill: ${theme.colors.text.primary};
  `,
  sub: css`
    font-size: 11px;
    fill: ${theme.colors.text.secondary};
    font-variant-numeric: tabular-nums;
  `,
  statsError: css`
    font-size: 11px;
    fill: ${theme.colors.error.text};
    font-variant-numeric: tabular-nums;
  `,
  clickable: css`
    cursor: pointer;
    &:hover rect:first-of-type {
      stroke: ${theme.colors.primary.border};
    }
  `,
  more: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    padding: ${theme.spacing(0.5, 1, 0)};
  `,
});
