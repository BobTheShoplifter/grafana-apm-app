import React, { useState } from 'react';
import { css, cx } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Alert, Icon, IconButton, LoadingPlaceholder, Spinner, useStyles2 } from '@grafana/ui';
import { useDelayedFlag } from '../../utils/useSettled';

/**
 * Whether what a section shows is the current window's: `updating` while a new window's
 * answer is on its way (the previous one still on screen), `outdated` when it did not come.
 */
export type SectionStatus = 'updating' | 'outdated' | undefined;

/**
 * The status of what a fetch (useFetch) has on screen: `updating` while it refetches for a new
 * window (shown only past 150ms, so a quick answer does not flash), `outdated` when that refetch
 * failed and the previous numbers stay.
 */
export function useFetchStatus(f: { stale: boolean; error: string | null; data: unknown }): SectionStatus {
  const updating = useDelayedFlag(f.stale);
  if (updating) {
    return 'updating';
  }
  return f.error && f.data ? 'outdated' : undefined;
}

/** A collapsible page section with a title row, like the sections of an APM service page. */
export function Section({
  title,
  icon,
  right,
  defaultOpen = true,
  id,
  status,
  children,
}: {
  title: string;
  icon: React.ComponentProps<typeof Icon>['name'];
  right?: React.ReactNode;
  defaultOpen?: boolean;
  /** DOM id, for links that scroll to the section. */
  id?: string;
  /** Set while the section shows a previous window's numbers: dimmed, and said in the title row. */
  status?: SectionStatus;
  children: React.ReactNode;
}) {
  const styles = useStyles2(getStyles);
  const [open, setOpen] = useState(defaultOpen);
  return (
    <section className={styles.section} id={id} aria-busy={status === 'updating'}>
      <div className={styles.head}>
        <IconButton
          name={open ? 'angle-down' : 'angle-right'}
          onClick={() => setOpen(!open)}
          tooltip={open ? 'Collapse' : 'Expand'}
        />
        <Icon name={icon} className={styles.icon} />
        <h3 className={styles.title}>{title}</h3>
        <StatusLabel status={status} />
        <div className={styles.right}>{right}</div>
      </div>
      {open && <div className={status ? styles.dimmed : styles.body}>{children}</div>}
    </section>
  );
}

/** "Updating…" with a spinner, or "Not updated", next to a title. */
export function StatusLabel({ status }: { status?: SectionStatus }) {
  const styles = useStyles2(getStyles);
  if (status === 'updating') {
    return (
      <span className={styles.status} role="status">
        <Spinner inline size="sm" /> Updating…
      </span>
    );
  }
  if (status === 'outdated') {
    return (
      <span className={styles.status} role="status">
        Not updated: showing the previous numbers
      </span>
    );
  }
  return null;
}

/** Dims what it wraps while it shows a previous window's numbers (a part of a section). */
export function Dimmed({ when, children }: { when?: SectionStatus | boolean; children: React.ReactNode }) {
  const styles = useStyles2(getStyles);
  return <div className={when ? styles.dimmedPart : undefined}>{children}</div>;
}

/**
 * Says when a page's numbers are stale or missing: a failed load keeps the previous load's
 * numbers on screen, and a partial answer shows some numbers as 0.
 */
export function LoadWarnings({
  error,
  hasData,
  incomplete,
  source,
}: {
  error: string | null;
  hasData: boolean;
  incomplete?: string[];
  /** Where the numbers come from: 'spanmetrics' over a long window. */
  source?: string;
}) {
  return (
    <>
      {error && (
        <Alert severity="error" title="Could not load the numbers">
          {error}
          {hasData ? ' The numbers below are from the previous load.' : ''}
        </Alert>
      )}
      {incomplete && incomplete.length > 0 && (
        <Alert severity="warning" title="Some numbers are missing">
          {source === 'spanmetrics'
            ? `The metrics store or Tempo did not answer for: ${incomplete.join(', ')}. Those show as 0 here. Reload to try again.`
            : `Tempo did not answer in time for: ${incomplete.join(', ')}. Those show as 0 here. Reload to try again, or pick a shorter time range.`}
        </Alert>
      )}
    </>
  );
}

/**
 * A short warning inside a section that part of its answer did not come (a query got no
 * answer), so the rows or numbers left out do not read as none or 0. Say what is missing.
 */
export function MissingNote({ children, className }: { children: React.ReactNode; className?: string }) {
  const styles = useStyles2(getStyles);
  return (
    <div className={cx(styles.missing, className)}>
      <Icon name="exclamation-triangle" size="sm" className={styles.missingIcon} />
      <span>{children}</span>
    </div>
  );
}

/** One quiet line under a page's warnings, e.g. where its numbers come from. */
export function PageNote({ text }: { text: string | null }) {
  const styles = useStyles2(getStyles);
  return text ? <div className={styles.note}>{text}</div> : null;
}

/** Shown in a section while numbers over every span are being computed. */
export function SectionLoading({ loading, text }: { loading: boolean; text?: string }) {
  return loading ? <LoadingPlaceholder text={text ?? 'Counting every request in the window…'} /> : null;
}

const getStyles = (theme: GrafanaTheme2) => ({
  section: css`
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.primary};
  `,
  head: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    padding: ${theme.spacing(1, 1.5)};
    border-bottom: 1px solid ${theme.colors.border.weak};
  `,
  icon: css`
    color: ${theme.colors.text.secondary};
  `,
  title: css`
    margin: 0;
    font-size: ${theme.typography.h5.fontSize};
  `,
  right: css`
    margin-left: auto;
  `,
  body: css`
    padding: ${theme.spacing(1.5)};
  `,
  dimmed: css`
    padding: ${theme.spacing(1.5)};
    opacity: 0.5;
    transition: opacity 150ms;
  `,
  dimmedPart: css`
    opacity: 0.5;
    transition: opacity 150ms;
  `,
  status: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  note: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  missing: css`
    display: flex;
    align-items: flex-start;
    gap: ${theme.spacing(0.5)};
    color: ${theme.colors.warning.text};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  missingIcon: css`
    flex-shrink: 0;
    margin-top: 2px;
  `,
});
