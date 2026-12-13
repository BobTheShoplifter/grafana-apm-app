import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, BadgeColor, Icon, Spinner, Tooltip, useStyles2, useTheme2 } from '@grafana/ui';
import { QueueRole, QueueRow, QueueService, QueueState } from '../../api/queues';
import { Sparkline } from '../../components/Sparkline';
import { formatMs } from '../endpoint/format';
import { formatCount, formatPerSecond, roleLabel, serviceNames, stateLabel } from './queueModel';

/** The pieces the Queues list, a queue's page and a service's Queues section share. */

const STATE_COLORS: Record<QueueState['severity'], BadgeColor> = {
  critical: 'red',
  warning: 'orange',
  info: 'darkgrey',
};

const STATE_ICONS: Record<QueueState['kind'], 'users-alt' | 'arrow-up' | 'exclamation-triangle' | 'envelope'> = {
  'no-consumers': 'users-alt',
  'backlog-growing': 'arrow-up',
  errors: 'exclamation-triangle',
  'dead-letters': 'envelope',
};

const ROLE_TOOLTIPS: Record<QueueRole, string> = {
  'dead-letter':
    'Holds the messages a consumer gave up on (rejected after its retries, expired or overflowed). Anything here is a message that was never processed.',
  retry: 'Holds messages waiting out a delay before they go back to their queue. No consumer here is normal.',
};

/** What a queue is for, when its name says it holds another queue's failed or delayed messages. */
export function QueueRoleBadge({ role }: { role?: QueueRole }) {
  if (!role) {
    return null;
  }
  return (
    <Badge
      text={roleLabel(role)}
      color={role === 'dead-letter' ? 'purple' : 'darkgrey'}
      tooltip={ROLE_TOOLTIPS[role]}
      data-testid={`queue-role-${role}`}
    />
  );
}

/** The states a queue is in, as pills: red when it needs action now, orange to watch, grey for information. */
export function QueueStatePills({ states }: { states: QueueState[] }) {
  const styles = useStyles2(getStyles);
  if (states.length === 0) {
    return null;
  }
  return (
    <span className={styles.pills}>
      {states.map((s) => (
        <Badge
          key={s.kind}
          text={stateLabel(s)}
          color={STATE_COLORS[s.severity] ?? 'darkgrey'}
          icon={STATE_ICONS[s.kind]}
          tooltip={s.detail}
          data-testid={`queue-state-${s.kind}`}
        />
      ))}
    </span>
  );
}

/** A rate with its sparkline. */
export function RateCell({
  value,
  series,
  color,
  prefix,
  title,
}: {
  value: number;
  series?: number[];
  color: string;
  prefix?: string;
  title?: string;
}) {
  const styles = useStyles2(getStyles);
  return (
    <span className={styles.rateCell} title={title}>
      <span className={styles.num}>
        {prefix}
        {formatPerSecond(value)}
      </span>
      <Sparkline data={series} color={color} width={56} height={18} />
    </span>
  );
}

/** The broker's backlog with its trend, or a dash when the broker exports nothing for the queue. */
export function BacklogCell({ row }: { row: QueueRow }) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const b = row.broker;
  if (!b) {
    return (
      <span className={styles.muted} title="The broker exports no metrics for this queue">
        –
      </span>
    );
  }
  const series = b.backlogSeries.map((v) => v ?? 0);
  const color = b.growing ? theme.colors.warning.main : theme.colors.text.secondary;
  const brokers =
    b.instances.length > 1
      ? b.instances.map((i) => `${i.broker || 'broker'}: ${formatCount(i.backlog)}`).join(', ')
      : '';
  return (
    <span
      className={styles.rateCell}
      title={`${formatCount(b.ready)} ready, ${formatCount(b.unacked)} unacknowledged${brokers ? ` (${brokers})` : ''}`}
    >
      <span className={styles.num}>{formatCount(b.backlog)}</span>
      <Sparkline data={series} color={color} width={56} height={18} />
    </span>
  );
}

/**
 * The broker's consumer count: red at 0 while messages wait, except on a dead-letter or retry
 * queue, which usually has no consumer (its own state says what its messages mean).
 */
export function ConsumersCell({ row }: { row: QueueRow }) {
  const styles = useStyles2(getStyles);
  const b = row.broker;
  if (!b) {
    return <span className={styles.muted}>–</span>;
  }
  if (consumersUnknown(b)) {
    return (
      <span className={styles.muted} title={UNKNOWN_CONSUMERS}>
        ?
      </span>
    );
  }
  return (
    <span
      className={starving(b, row.role) ? styles.bad : styles.num}
      title={`Most in the window: ${formatCount(b.consumersSeen)}`}
    >
      {formatCount(b.consumers)}
    </span>
  );
}

export const UNKNOWN_CONSUMERS = 'The broker reports no consumer count for this queue';

/** No count at all: the broker's consumers gauge isn't scraped, so 0 means nothing. */
export function consumersUnknown(b: { consumers: number; consumersUnknown?: boolean }): boolean {
  return !!b.consumersUnknown && b.consumers === 0;
}

/** A backlog nobody consumes: the red 0. Never for an unknown count or a dead-letter/retry queue. */
export function starving(
  b: { consumers: number; consumersUnknown?: boolean; backlog: number },
  role?: string
): boolean {
  return b.consumers === 0 && !b.consumersUnknown && b.backlog > 0 && !role;
}

/** p50 / p95 time in queue from sampled traces; a spinner while the sample loads. */
export function TimeInQueueCell({ row, pending }: { row: QueueRow; pending: boolean }) {
  const styles = useStyles2(getStyles);
  const t = row.timeInQueue;
  if (t) {
    return (
      <Tooltip
        content={`From ${t.samples} producer/consumer span pair${t.samples === 1 ? '' : 's'} in sampled traces: publish to the consumer starting. Max ${formatMs(t.maxMs)}.`}
      >
        <span className={styles.num}>
          {formatMs(t.p50Ms)} / {formatMs(t.p95Ms)}
          <Icon name="gf-traces" size="xs" className={styles.sampled} />
        </span>
      </Tooltip>
    );
  }
  if (pending && row.kind === 'queue') {
    return <Spinner inline size="xs" />;
  }
  return (
    <span className={styles.muted} title="No producer/consumer pair in the sampled traces">
      –
    </span>
  );
}

/** Service names as links to their pages, at most `max` and "+n". */
export function ServiceChips({
  services,
  onOpen,
  max = 2,
}: {
  services: QueueService[];
  onOpen: (s: QueueService) => void;
  max?: number;
}) {
  const styles = useStyles2(getStyles);
  const names = serviceNames(services);
  if (names.length === 0) {
    return <span className={styles.muted}>–</span>;
  }
  const byName = new Map(services.map((s) => [s.service, s]));
  return (
    <span className={styles.chips}>
      {names.slice(0, max).map((n) => (
        <button
          key={n}
          type="button"
          className={styles.chip}
          onClick={(e) => {
            e.stopPropagation();
            onOpen(byName.get(n)!);
          }}
          title={`Open ${n}`}
        >
          {n}
        </button>
      ))}
      {names.length > max && (
        <span className={styles.muted} title={names.slice(max).join(', ')}>
          +{names.length - max}
        </span>
      )}
    </span>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  pills: css`
    display: inline-flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5)};
  `,
  rateCell: css`
    display: inline-flex;
    align-items: center;
    justify-content: flex-end;
    gap: ${theme.spacing(1)};
    white-space: nowrap;
  `,
  num: css`
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  bad: css`
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.error.text};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  sampled: css`
    margin-left: ${theme.spacing(0.5)};
    color: ${theme.colors.text.secondary};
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
});
