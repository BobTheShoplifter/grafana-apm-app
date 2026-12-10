import React, { useMemo } from 'react';
import { css, cx } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, BadgeColor, useStyles2 } from '@grafana/ui';
import {
  getServiceHandlers,
  HandlerException,
  HandlerRow,
  handlerTypeLabel,
  ServiceHandlersResponse,
} from '../../../api/handlers';
import { getTableStyles, SortHeader, useTableSort } from '../../../components/SortableTable';
import { useFetch } from '../../../utils/useFetch';
import { formatErrorRate, formatPerTime } from '../../../utils/format';
import { formatLatency } from '../../endpoint/format';

interface JobsAndHandlersProps {
  service: string;
  namespace: string;
  fromMs: number;
  toMs: number;
  environment?: string;
}

type SortField = 'type' | 'name' | 'calls' | 'errorRate' | 'p50Ms' | 'p95Ms' | 'p99Ms';

const TYPE_COLORS: Record<string, BadgeColor> = {
  cron: 'purple',
  ws: 'blue',
  rpc: 'orange',
  rmq: 'orange',
  event: 'green',
  queue: 'darkgrey',
};

/**
 * Jobs & handlers: the service's entry points other than HTTP (cron jobs, WebSocket, RPC,
 * RabbitMQ, event and queue handlers), from the counters the NestJS instrumentation exports.
 * They count every call, so work that is not traced (a broadcast on a timer) shows here too.
 * Renders nothing for a service without such counters, and nothing while it looks, since most
 * services have none.
 */
export function JobsAndHandlers({ service, namespace, fromMs, toMs, environment }: JobsAndHandlersProps) {
  const styles = useStyles2(getStyles);
  const { data, loading, error } = useFetch<ServiceHandlersResponse>(
    () => getServiceHandlers(namespace, service, fromMs, toMs, environment),
    [namespace, service, fromMs, toMs, environment]
  );
  const { sortField, sortDir, toggleSort, comparator } = useTableSort<SortField>('calls', 'desc');
  const rows = useMemo(() => [...(data?.handlers ?? [])].sort(comparator), [data, comparator]);

  if (loading && !data) {
    return null;
  }
  if (error && !data) {
    return (
      <section className={styles.section} data-testid="jobs-and-handlers">
        <Header styles={styles} />
        <p className={styles.muted}>Could not load the jobs and handlers: {error}</p>
      </section>
    );
  }
  if (rows.length === 0) {
    return null;
  }

  const header = (field: SortField, label: string) => (
    <SortHeader field={field} label={label} sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
  );
  const latency = (r: HandlerRow, ms: number) => (r.calls > 0 && ms > 0 ? formatLatency(ms, r.latencyCapMs) : '–');

  return (
    <section className={styles.section} data-testid="jobs-and-handlers">
      <Header styles={styles} />
      <table className={styles.table}>
        <colgroup>
          <col className={styles.typeCol} />
          <col />
          <col className={styles.numCol} />
          <col className={styles.numCol} />
          <col className={styles.numCol} />
          <col className={styles.numCol} />
          <col className={styles.numCol} />
        </colgroup>
        <thead>
          <tr>
            {header('type', 'Type')}
            {header('name', 'Handler')}
            {header('calls', 'Calls')}
            {header('errorRate', 'Errors')}
            {header('p50Ms', 'p50')}
            {header('p95Ms', 'p95')}
            {header('p99Ms', 'p99')}
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={`${r.type}|${r.controller}|${r.handler}`} className={cx(r.calls === 0 && styles.idleRow)}>
              <td>
                <Badge
                  text={handlerTypeLabel(r.type)}
                  color={TYPE_COLORS[r.type] ?? 'darkgrey'}
                  className={styles.pill}
                />
              </td>
              <td className={styles.handlerCell} title={`${r.controller}.${r.handler}`}>
                {r.name}
              </td>
              <td className={styles.numCell}>
                <div>{count(r.calls)}</div>
                <div className={styles.sub}>{formatPerTime(r.rate)}</div>
              </td>
              <td className={r.errors > 0 ? styles.errorCell : styles.numCell} title={errorsTitle(r)}>
                {r.calls > 0 ? formatErrorRate(r.errorRate) : '–'}
              </td>
              <td className={styles.numCell}>{latency(r, r.p50Ms)}</td>
              <td className={styles.numCell}>{latency(r, r.p95Ms)}</td>
              <td className={styles.numCell}>{latency(r, r.p99Ms)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {data && data.exceptions.length > 0 && <Exceptions exceptions={data.exceptions} styles={styles} />}
      {data?.incomplete && data.incomplete.length > 0 && (
        <p className={styles.muted}>
          The metrics store did not answer for the {data.incomplete.join(' and ')}: those read – here, not zero.
        </p>
      )}
    </section>
  );
}

function Header({ styles }: { styles: ReturnType<typeof getStyles> }) {
  return (
    <div className={styles.sectionHeader}>
      <h3 className={styles.sectionTitle}>Jobs &amp; handlers</h3>
      <span className={styles.sectionSubtitle}>
        Counted from every call, including handlers that aren&apos;t traced
      </span>
    </div>
  );
}

/** A whole count as "1,234", whatever the browser's locale (as the queue and database pages). */
function count(v: number): string {
  return Math.round(v).toLocaleString('en-US');
}

function errorsTitle(r: HandlerRow): string {
  const calls = count(r.calls);
  const parts = [`${count(r.errors)} errors of ${calls} calls`];
  if (r.rejected >= 0.5) {
    parts.push(`${count(r.rejected)} rejected (expected client errors, not counted as errors)`);
  }
  return parts.join('; ');
}

/** The exceptions thrown by the handlers, per handler type (the counter has no handler label). */
function Exceptions({ exceptions, styles }: { exceptions: HandlerException[]; styles: ReturnType<typeof getStyles> }) {
  const byType = new Map<string, HandlerException[]>();
  for (const e of exceptions) {
    byType.set(e.type, [...(byType.get(e.type) ?? []), e]);
  }
  return (
    <div className={styles.exceptions} data-testid="handler-exceptions">
      <span className={styles.exceptionsLabel}>Exceptions thrown, by handler type:</span>
      {[...byType.entries()].map(([type, list]) => (
        <span key={type} className={styles.exceptionGroup}>
          <strong>{handlerTypeLabel(type)}</strong>{' '}
          {list.map((e) => `${e.exception} ${count(e.count)}${e.expected ? ' (expected)' : ''}`).join(', ')}
        </span>
      ))}
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  section: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
  `,
  sectionHeader: css`
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
    margin-bottom: ${theme.spacing(1)};
  `,
  sectionTitle: css`
    margin: 0;
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    color: ${theme.colors.text.primary};
  `,
  sectionSubtitle: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  typeCol: css`
    width: 120px;
  `,
  numCol: css`
    width: 11%;
  `,
  pill: css`
    white-space: nowrap;
  `,
  handlerCell: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  `,
  sub: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  idleRow: css`
    color: ${theme.colors.text.secondary};
  `,
  muted: css`
    margin: 0;
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  exceptions: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5, 2)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  exceptionsLabel: css`
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  exceptionGroup: css`
    strong {
      color: ${theme.colors.text.primary};
      font-weight: ${theme.typography.fontWeightMedium};
    }
  `,
});
