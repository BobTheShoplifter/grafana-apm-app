import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, BadgeColor, Tooltip, useStyles2, useTheme2 } from '@grafana/ui';
import { isUrgentPriority, mitreTags, SecurityTrendPoint, SeverityCounts } from '../../api/security';

/** The severities Trivy counts, most severe first, with the theme color each is drawn in. */
export const SEVERITIES: Array<{ key: keyof SeverityCounts; label: string; color: string }> = [
  { key: 'critical', label: 'Critical', color: 'red' },
  { key: 'high', label: 'High', color: 'orange' },
  { key: 'medium', label: 'Medium', color: 'yellow' },
  { key: 'low', label: 'Low', color: 'blue' },
  { key: 'unknown', label: 'Unknown', color: 'text' },
];

const SEVERITY_BADGE: Record<string, BadgeColor> = {
  Critical: 'red',
  High: 'orange',
  Medium: 'brand',
  Low: 'blue',
};

/** A vulnerability severity as a pill. */
export function SeverityBadge({ severity }: { severity: string }) {
  return <Badge text={severity} color={SEVERITY_BADGE[severity] ?? 'darkgrey'} />;
}

/** A Falco priority as a pill: red from Critical up, orange for Error and Warning, grey below. */
export function PriorityBadge({ priority }: { priority: string }) {
  const p = priority.toLowerCase();
  const color: BadgeColor =
    p === 'emergency' || p === 'alert' || p === 'critical' ? 'red' : isUrgentPriority(priority) ? 'orange' : 'darkgrey';
  return <Badge text={priority} color={color} />;
}

/** A rule's MITRE ATT&CK tags as small chips. */
export function MitreTags({ tags }: { tags?: string[] }) {
  const styles = useStyles2(getStyles);
  const list = mitreTags(tags);
  if (list.length === 0) {
    return null;
  }
  return (
    <span className={styles.tags}>
      {list.map((t) => (
        <span key={t} className={styles.tag}>
          {t.startsWith('mitre_') ? t.slice(6).replace(/_/g, ' ') : t}
        </span>
      ))}
    </span>
  );
}

/** Counts per severity as table cells, Critical to Low, each in its severity's color when above zero. */
export function SeverityCountCells({ counts, scanned }: { counts: SeverityCounts; scanned: boolean }) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  return (
    <>
      {SEVERITIES.slice(0, 4).map((s) => {
        const n = counts[s.key];
        return (
          <td
            key={s.key}
            className={styles.num}
            style={scanned && n > 0 ? { color: theme.visualization.getColorByName(s.color) } : undefined}
          >
            {scanned ? n.toLocaleString('en-US') : '–'}
          </td>
        );
      })}
    </>
  );
}

/** A headline number with its label, as the tiles at the top of a tab. */
export function Stat({
  label,
  value,
  color,
  hint,
}: {
  label: string;
  value: React.ReactNode;
  color?: string;
  hint?: string;
}) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const body = (
    <div className={styles.stat}>
      <span
        className={styles.statValue}
        style={color ? { color: theme.visualization.getColorByName(color) } : undefined}
      >
        {value}
      </span>
      <span className={styles.statLabel}>{label}</span>
    </div>
  );
  return hint ? (
    <Tooltip content={hint} placement="bottom">
      {body}
    </Tooltip>
  ) : (
    body
  );
}

/**
 * The Critical and High CVEs of the running images over the window, as two step lines on one
 * scale from zero, so a deploy that adds some shows as a step up.
 */
export function SecurityTrend({
  points,
  width = 260,
  height = 56,
}: {
  points: SecurityTrendPoint[];
  width?: number;
  height?: number;
}) {
  const theme = useTheme2();
  const styles = useStyles2(getStyles);
  if (points.length < 2) {
    return null;
  }
  const max = Math.max(1, ...points.map((p) => Math.max(p.critical, p.high)));
  const t0 = points[0].t;
  const span = points[points.length - 1].t - t0 || 1;
  const x = (t: number) => ((t - t0) / span) * width;
  const y = (v: number) => height - 2 - (v / max) * (height - 4);
  const step = (key: 'critical' | 'high') =>
    points.map((p, i) => (i === 0 ? `M${x(p.t)},${y(p[key])}` : `H${x(p.t)}V${y(p[key])}`)).join('');
  const last = points[points.length - 1];
  const first = points[0];
  return (
    <div className={styles.trend}>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        width={width}
        height={height}
        role="img"
        aria-label={`High CVEs went from ${first.high} to ${last.high}, Critical from ${first.critical} to ${last.critical}`}
      >
        <line x1={0} x2={width} y1={height - 1} y2={height - 1} stroke={theme.colors.border.weak} />
        <path d={step('high')} fill="none" stroke={theme.visualization.getColorByName('orange')} strokeWidth={1.5} />
        <path d={step('critical')} fill="none" stroke={theme.visualization.getColorByName('red')} strokeWidth={1.5} />
      </svg>
      <span className={styles.trendLabel}>
        Critical and High in the running images over the window (peak {max.toLocaleString('en-US')})
      </span>
    </div>
  );
}

export const getStyles = (theme: GrafanaTheme2) => ({
  tags: css`
    display: inline-flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5)};
    margin-left: ${theme.spacing(1)};
  `,
  tag: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    padding: 0 ${theme.spacing(0.5)};
    white-space: nowrap;
  `,
  num: css`
    text-align: right;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  stat: css`
    display: flex;
    flex-direction: column;
    min-width: 88px;
  `,
  statValue: css`
    font-size: ${theme.typography.h3.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
    line-height: 1.2;
  `,
  statLabel: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  trend: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.5)};
  `,
  trendLabel: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
});
