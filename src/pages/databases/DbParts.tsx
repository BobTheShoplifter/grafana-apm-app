import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, BadgeColor, IconName, useStyles2 } from '@grafana/ui';
import { DBServerRow, DBServiceCall } from '../../api/databases';
import { connectionRatio, formatConnections, stateLabel } from './dbModel';

/** The pieces the Databases list and a server's page share. */

const STATE_COLORS: Record<string, BadgeColor> = { critical: 'red', warning: 'orange', info: 'darkgrey' };

const STATE_ICONS: Record<string, IconName> = {
  down: 'times-circle',
  'not-reporting': 'question-circle',
  busy: 'fire',
  locks: 'lock',
  'replica-lagging': 'clock-nine',
  'replication-stopped': 'exclamation-triangle',
  'near-max-connections': 'plug',
  evicting: 'trash-alt',
  'near-max-memory': 'database',
  ambiguous: 'question-circle',
};

/**
 * A server's states as pills: red when it needs action now, orange to watch, grey for
 * information; a green "OK" when it is up and nothing is wrong.
 */
export function DBStatePills({ row }: { row: DBServerRow }) {
  const styles = useStyles2(getStyles);
  if (row.states.length === 0) {
    return row.up ? (
      <span className={styles.pills}>
        <Badge
          text="OK"
          color="green"
          icon="check"
          tooltip="Up, and no limit, lock, replication or memory problem in the window."
        />
      </span>
    ) : null;
  }
  return (
    <span className={styles.pills}>
      {row.states.map((s) => (
        <Badge
          key={s.kind}
          text={stateLabel(s)}
          color={STATE_COLORS[s.severity] ?? 'darkgrey'}
          icon={STATE_ICONS[s.kind]}
          tooltip={s.detail}
          data-testid={`db-state-${s.kind}`}
        />
      ))}
    </span>
  );
}

/** Peak connections against the limit, with a bar that turns orange then red near it. */
export function ConnectionsCell({ row }: { row: DBServerRow }) {
  const styles = useStyles2(getStyles);
  const ratio = connectionRatio(row);
  if (row.connections === undefined) {
    return <span className={styles.muted}>–</span>;
  }
  const cls =
    ratio === undefined
      ? styles.barFill
      : ratio >= 0.95
        ? styles.barBad
        : ratio >= 0.8
          ? styles.barWarn
          : styles.barFill;
  return (
    <span className={styles.connections} title={`Peak ${row.connectionsLabel.toLowerCase()} in the window`}>
      <span className={styles.num}>{formatConnections(row)}</span>
      {ratio !== undefined && (
        <span className={styles.bar} aria-hidden>
          <span className={cls} style={{ width: `${Math.min(100, Math.max(2, ratio * 100))}%` }} />
        </span>
      )}
    </span>
  );
}

/** Service names as links to their pages, at most `max` and "+n". */
export function UserChips({
  users,
  onOpen,
  max = 3,
}: {
  users: DBServiceCall[];
  onOpen: (s: DBServiceCall) => void;
  max?: number;
}) {
  const styles = useStyles2(getStyles);
  const names: DBServiceCall[] = [];
  const seen = new Set<string>();
  for (const u of users) {
    if (!seen.has(u.service)) {
      seen.add(u.service);
      names.push(u);
    }
  }
  if (names.length === 0) {
    return <span className={styles.muted}>–</span>;
  }
  return (
    <span className={styles.chips}>
      {names.slice(0, max).map((u) => (
        <button
          key={u.service}
          type="button"
          className={styles.chip}
          onClick={(e) => {
            e.stopPropagation();
            onOpen(u);
          }}
          title={`Open ${u.service}`}
        >
          {u.service}
        </button>
      ))}
      {names.length > max && (
        <span
          className={styles.muted}
          title={names
            .slice(max)
            .map((u) => u.service)
            .join(', ')}
        >
          +{names.length - max}
        </span>
      )}
    </span>
  );
}

/** A labelled number of a page's stat row. */
export function Stat({
  label,
  value,
  hint,
  bad,
  warn,
}: {
  label: string;
  value: string;
  hint?: string;
  bad?: boolean;
  warn?: boolean;
}) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.stat} title={hint}>
      <span className={styles.statLabel}>{label}</span>
      <span className={bad ? styles.statValueBad : warn ? styles.statValueWarn : styles.statValue}>{value}</span>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  pills: css`
    display: inline-flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5)};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  num: css`
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  connections: css`
    display: inline-flex;
    flex-direction: column;
    align-items: flex-end;
    gap: 2px;
  `,
  bar: css`
    display: block;
    width: 72px;
    height: 4px;
    border-radius: 2px;
    background: ${theme.colors.background.secondary};
    overflow: hidden;
  `,
  barFill: css`
    display: block;
    height: 100%;
    background: ${theme.colors.text.secondary};
  `,
  barWarn: css`
    display: block;
    height: 100%;
    background: ${theme.colors.warning.main};
  `,
  barBad: css`
    display: block;
    height: 100%;
    background: ${theme.colors.error.main};
  `,
  chips: css`
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(0.5)};
  `,
  chip: css`
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.pill};
    background: ${theme.colors.background.secondary};
    color: ${theme.colors.text.link};
    font-size: ${theme.typography.bodySmall.fontSize};
    padding: 0 ${theme.spacing(1)};
    cursor: pointer;
    white-space: nowrap;
    &:hover {
      background: ${theme.colors.action.hover};
    }
  `,
  stat: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.5)};
    min-width: 0;
  `,
  statLabel: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  statValue: css`
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
  `,
  statValueWarn: css`
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.warning.text};
  `,
  statValueBad: css`
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.error.text};
  `,
});
