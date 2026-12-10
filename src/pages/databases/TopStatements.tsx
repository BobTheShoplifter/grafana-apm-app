import React, { useMemo, useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, Button, LoadingPlaceholder, Spinner, useStyles2 } from '@grafana/ui';
import {
  DBStatementRow,
  DBStatementService,
  DBStatementServicesResponse,
  DBStatementsResponse,
} from '../../api/databases';
import { SortHeader, getTableStyles, useTableSort } from '../../components/SortableTable';
import { formatMs } from '../endpoint/format';
import { formatCount } from '../queues/queueModel';
import { formatShare } from './dbModel';

/**
 * A MySQL server's Top statements, from every client: each digest's share of the server's
 * statement time, calls, average time, rows examined per row returned, scans without an index,
 * temporary tables on disk, lock time and errors, sortable, with its flags as pills and the
 * services that run it where the digest match is unambiguous. A row opens the statement drawer.
 */

export type StatementSortField =
  | 'timeShare'
  | 'calls'
  | 'avgLatencyMs'
  | 'rowsExaminedPerReturned'
  | 'noIndexShare'
  | 'tmpDiskTables'
  | 'lockTimeMsPerCall'
  | 'errors';

const SHOWN = 25;

/** The services that run each digest, by schema and digest. */
export function servicesByDigest(
  resp: DBStatementServicesResponse | null | undefined
): Map<string, DBStatementService[]> {
  const out = new Map<string, DBStatementService[]>();
  for (const s of resp?.statements ?? []) {
    out.set(`${s.schema}\u0000${s.digest}`, s.services);
  }
  return out;
}

export function TopStatements({
  data,
  services,
  servicesPending,
  onOpen,
}: {
  data: DBStatementsResponse;
  services: Map<string, DBStatementService[]>;
  servicesPending: boolean;
  onOpen: (row: DBStatementRow) => void;
}) {
  const styles = useStyles2(getStyles);
  const [all, setAll] = useState(false);
  const { sortField, sortDir, toggleSort, comparator } = useTableSort<StatementSortField>('timeShare', 'desc', 'stmt');
  const rows = useMemo(
    () =>
      data.statements
        .map((s) => ({
          s,
          timeShare: s.timeShare,
          calls: s.calls,
          avgLatencyMs: s.avgLatencyMs,
          rowsExaminedPerReturned: s.rowsExaminedPerReturned,
          noIndexShare: s.noIndexShare,
          tmpDiskTables: s.tmpDiskTables,
          lockTimeMsPerCall: s.lockTimeMsPerCall,
          errors: s.errors,
        }))
        .sort(comparator),
    [data.statements, comparator]
  );
  if (data.statements.length === 0) {
    return (
      <p className={styles.muted}>{data.note ?? 'The server ran no statement the exporter reports in the window.'}</p>
    );
  }
  const shown = all ? rows : rows.slice(0, SHOWN);
  const header = (field: StatementSortField, label: string) => (
    <SortHeader field={field} label={label} sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
  );
  return (
    <>
      <table className={styles.table} data-testid="db-statements">
        <colgroup>
          <col style={{ width: '38%' }} />
          <col style={{ width: '9%' }} />
          <col span={7} />
        </colgroup>
        <thead>
          <tr>
            <th scope="col">Statement</th>
            {header('timeShare', 'Time')}
            {header('calls', 'Calls')}
            {header('avgLatencyMs', 'Avg')}
            {header('rowsExaminedPerReturned', 'Examined / row')}
            {header('noIndexShare', 'No index')}
            {header('tmpDiskTables', 'Tmp on disk')}
            {header('lockTimeMsPerCall', 'Lock/call')}
            {header('errors', 'Errors')}
          </tr>
        </thead>
        <tbody>
          {shown.map(({ s }) => {
            const users = services.get(`${s.schema}\u0000${s.digest}`) ?? [];
            return (
              <tr key={`${s.schema}|${s.digest}`} className={styles.clickableRow} onClick={() => onOpen(s)}>
                <td className={styles.stmtCell}>
                  <div className={styles.stmt} title={s.statement}>
                    {s.statement}
                    {s.truncated ? '…' : ''}
                  </div>
                  <div className={styles.stmtMeta}>
                    {s.schema && <span className={styles.muted}>{s.schema}</span>}
                    {(s.flags ?? []).map((f) => (
                      <Badge
                        key={f.kind}
                        text={f.text}
                        color={f.kind === 'errors' || f.kind === 'full_scan' ? 'red' : 'orange'}
                      />
                    ))}
                    {servicesPending ? (
                      <Spinner inline size="xs" />
                    ) : (
                      users.length > 0 && (
                        <span className={styles.muted} title="Services whose statements match this digest, and only it">
                          {users.map((u) => u.service).join(', ')}
                        </span>
                      )
                    )}
                  </div>
                </td>
                <td className={styles.numCell}>
                  <span className={styles.share}>
                    {formatShare(s.timeShare)}
                    <span className={styles.shareBar} aria-hidden>
                      <span style={{ width: `${Math.min(100, s.timeShare * 100)}%` }} />
                    </span>
                  </span>
                </td>
                <td className={styles.numCell}>{formatCount(s.calls)}</td>
                <td className={styles.numCell}>{formatMs(s.avgLatencyMs)}</td>
                <td className={s.rowsExaminedPerReturned >= 100 ? styles.warnCell : styles.numCell}>
                  {s.rowsExaminedPerReturned > 0 ? formatCount(s.rowsExaminedPerReturned) : '–'}
                </td>
                <td className={s.noIndexShare >= 0.5 ? styles.warnCell : styles.numCell}>
                  {s.noIndexShare > 0 ? formatShare(s.noIndexShare) : '–'}
                </td>
                <td className={s.tmpDiskTables > 0 ? styles.warnCell : styles.numCell}>
                  {formatCount(s.tmpDiskTables)}
                </td>
                <td className={styles.numCell}>{s.lockTimeMsPerCall > 0 ? formatMs(s.lockTimeMsPerCall) : '–'}</td>
                <td className={s.errors > 0 ? styles.errorCell : styles.numCell}>{formatCount(s.errors)}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {rows.length > SHOWN && (
        <Button variant="secondary" size="sm" fill="text" onClick={() => setAll(!all)}>
          {all ? `Show the top ${SHOWN}` : `Show all ${rows.length}`}
        </Button>
      )}
    </>
  );
}

/** The services-match line under the table. Pure. */
export function servicesNote(
  s: DBStatementServicesResponse | null | undefined,
  digestTextLimit?: number
): string | null {
  if (!s) {
    return null;
  }
  if (s.note) {
    return s.note;
  }
  const parts = [
    `Services from traces of the tied hosts (${s.hosts.join(', ') || 'none'}): ${s.matched} statement${s.matched === 1 ? '' : 's'} matched exactly one digest`,
  ];
  if (s.ambiguous > 0) {
    parts.push(`${s.ambiguous} fit more than one and are left out`);
  }
  if (s.unmatched > 0) {
    parts.push(`${s.unmatched} matched none`);
  }
  let text = parts.join(', ') + '.';
  if (digestTextLimit) {
    text += ` The exporter cuts digest texts at ${digestTextLimit} characters, which leaves long statements ambiguous: a higher perf_schema.eventsstatements.digest_text_limit would match more.`;
  }
  return text;
}

export function StatementsLoading() {
  return <LoadingPlaceholder text="Reading the server's statement digests…" />;
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  stmtCell: css`
    max-width: 560px;
  `,
  stmt: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  stmtMeta: css`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(0.5, 1)};
    margin-top: ${theme.spacing(0.25)};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  warnCell: css`
    text-align: right;
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.warning.text};
  `,
  share: css`
    display: inline-flex;
    flex-direction: column;
    align-items: flex-end;
    gap: 2px;
  `,
  shareBar: css`
    display: block;
    width: 56px;
    height: 4px;
    border-radius: 2px;
    background: ${theme.colors.background.secondary};
    overflow: hidden;
    span {
      display: block;
      height: 100%;
      background: ${theme.colors.primary.main};
    }
  `,
});
