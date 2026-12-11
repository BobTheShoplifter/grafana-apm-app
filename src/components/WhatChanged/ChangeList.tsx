import React, { useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, Button, Icon, Tooltip, useStyles2, useTheme2 } from '@grafana/ui';
import { TrackedChange, TrackedChangeSource } from '../../api/whatChanged';
import { CHANGE_KIND_META } from '../../pages/endpoint/changeMarkers';
import { changeSubject, changeTimeLabel, durationLabel, offsetLabel, sortChanges } from './changeRows';

interface Props {
  changes: TrackedChange[];
  /** The picked moment (unix seconds): the list starts with the nearest change and says how far each is. */
  atSec?: number;
  emptyText?: string;
  /** Rows shown before "Show all". */
  limit?: number;
}

const SCOPE_LABEL: Record<TrackedChange['scope'], string> = {
  service: '',
  node: 'node',
  namespace: 'namespace',
};

/**
 * Changes as a list, like an APM tool's change tracking: the nearest to a picked moment first,
 * or the newest first. Each row: when, what kind, what changed and to what, and why.
 */
export function ChangeList({ changes, atSec, emptyText = 'No changes.', limit = 50 }: Props) {
  const styles = useStyles2(getStyles);
  const [all, setAll] = useState(false);
  if (changes.length === 0) {
    return <p className={styles.empty}>{emptyText}</p>;
  }
  const sorted = sortChanges(changes, atSec);
  const shown = all ? sorted : sorted.slice(0, limit);
  return (
    <>
      <ul className={styles.list} aria-label="Changes">
        {shown.map((c, i) => (
          <ChangeRow key={`${c.time}-${c.kind}-${c.object ?? ''}-${c.title}-${i}`} change={c} atSec={atSec} />
        ))}
      </ul>
      {sorted.length > shown.length && (
        <Button size="sm" variant="secondary" fill="text" onClick={() => setAll(true)}>
          Show all {sorted.length}
        </Button>
      )}
    </>
  );
}

function ChangeRow({ change: c, atSec }: { change: TrackedChange; atSec?: number }) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const meta = CHANGE_KIND_META[c.kind];
  const color = theme.visualization.getColorByName(meta.color);
  const subject = changeSubject(c);
  const scope = SCOPE_LABEL[c.scope];
  const approx = c.approx
    ? `Seen between two points of the metrics: in the ${durationLabel(c.approx)} up to this time.`
    : '';
  return (
    <li className={styles.row}>
      <Tooltip content={meta.label}>
        <span className={styles.kind} style={{ color, borderColor: color }} aria-label={meta.label}>
          <Icon name={meta.icon} size="sm" />
        </span>
      </Tooltip>
      <div className={styles.when}>
        <span className={styles.time} title={approx || undefined}>
          {c.approx ? '≈ ' : ''}
          {changeTimeLabel(c.time)}
        </span>
        {atSec !== undefined && <span className={styles.offset}>{offsetLabel(c.time, atSec)}</span>}
      </div>
      <div className={styles.what}>
        <div className={styles.titleLine}>
          {c.severity !== 'info' && (
            <Icon
              name={c.severity === 'critical' ? 'exclamation-circle' : 'exclamation-triangle'}
              className={c.severity === 'critical' ? styles.critical : styles.warning}
              aria-label={c.severity}
            />
          )}
          <span className={styles.title}>{c.title}</span>
          {c.faulty && <Badge text="Faulty" color="red" icon="exclamation-triangle" />}
          {c.count && c.count > 1 && !c.title.includes(String(c.count)) ? (
            <span className={styles.count}>×{c.count}</span>
          ) : null}
          {scope && <span className={styles.scope}>{scope}</span>}
          {subject && <span className={styles.subject}>{subject}</span>}
        </div>
        {c.detail && <div className={styles.detail}>{c.detail}</div>}
      </div>
    </li>
  );
}

/** What the list could not look at: sources without data, and failed queries. */
export function ChangeSourcesNote({
  sources,
  incomplete,
  eventsFrom,
  eventsTruncated,
}: {
  sources?: TrackedChangeSource[];
  incomplete?: string[];
  eventsFrom?: number;
  eventsTruncated?: boolean;
}) {
  const styles = useStyles2(getStyles);
  const missing = (sources ?? []).filter((s) => !s.available);
  const notes: string[] = [];
  if (incomplete && incomplete.length > 0) {
    notes.push(`No answer for ${incomplete.join(', ')}: those changes are missing, not absent.`);
  }
  if (missing.length > 0) {
    notes.push(
      `Not available here: ${missing.map((s) => `${CHANGE_KIND_META[s.kind].label} (${s.source})`).join(', ')}.`
    );
  }
  if (eventsFrom) {
    notes.push(`Kubernetes events from ${changeTimeLabel(eventsFrom)} on only.`);
  }
  if (eventsTruncated) {
    notes.push('More Kubernetes events than the list holds: the newest are shown.');
  }
  const config = (sources ?? []).find((s) => s.kind === 'config');
  if (config?.note) {
    notes.push(config.note);
  }
  if (notes.length === 0) {
    return null;
  }
  return (
    <div className={styles.note}>
      {notes.map((n) => (
        <p key={n}>{n}</p>
      ))}
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  list: css`
    list-style: none;
    margin: 0;
    padding: 0;
  `,
  row: css`
    display: grid;
    grid-template-columns: 24px 132px 1fr;
    gap: ${theme.spacing(1)};
    align-items: start;
    padding: ${theme.spacing(0.75, 0)};
    border-bottom: 1px solid ${theme.colors.border.weak};
    &:last-child {
      border-bottom: none;
    }
  `,
  kind: css`
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 22px;
    height: 22px;
    border: 1px solid;
    border-radius: ${theme.shape.radius.circle};
  `,
  when: css`
    display: flex;
    flex-direction: column;
    font-variant-numeric: tabular-nums;
  `,
  time: css`
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  offset: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  what: css`
    min-width: 0;
  `,
  titleLine: css`
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: ${theme.spacing(0.75)};
  `,
  title: css`
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  count: css`
    color: ${theme.colors.text.secondary};
  `,
  scope: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    border: 1px solid ${theme.colors.border.medium};
    border-radius: ${theme.shape.radius.default};
    padding: ${theme.spacing(0, 0.5)};
  `,
  subject: css`
    color: ${theme.colors.text.secondary};
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    overflow-wrap: anywhere;
  `,
  detail: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    overflow-wrap: anywhere;
  `,
  critical: css`
    color: ${theme.colors.error.text};
    align-self: center;
  `,
  warning: css`
    color: ${theme.colors.warning.text};
    align-self: center;
  `,
  empty: css`
    color: ${theme.colors.text.secondary};
    margin: ${theme.spacing(1, 0)};
  `,
  note: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin-top: ${theme.spacing(1)};
    p {
      margin: 0 0 ${theme.spacing(0.5)} 0;
    }
  `,
});
