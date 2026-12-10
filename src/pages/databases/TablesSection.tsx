import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { useStyles2 } from '@grafana/ui';
import { DBTablesResponse } from '../../api/databases';
import { getTableStyles, SortHeader, useTableSort } from '../../components/SortableTable';
import { formatMs } from '../endpoint/format';
import { formatCount } from '../queues/queueModel';
import { formatShare } from './dbModel';

/**
 * A MySQL server's hottest tables (I/O wait time, from performance_schema) and the indexes it
 * did not use in the window, listed only over a day or more and only for indexes that existed
 * the whole window.
 */
type TableSortField = 'name' | 'waitSeconds' | 'share' | 'fetch' | 'insert' | 'update' | 'delete';

export function TablesSection({ data, windowLabel }: { data: DBTablesResponse; windowLabel: string }) {
  const styles = useStyles2(getStyles);
  const { sortField, sortDir, toggleSort, comparator } = useTableSort<TableSortField>('waitSeconds', 'desc', 'tbl');
  const rows = data.tables.map((t) => ({ ...t, name: `${t.schema}.${t.table}` })).sort(comparator);
  const header = (field: TableSortField, label: string) => (
    <SortHeader field={field} label={label} sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
  );
  return (
    <div className={styles.container}>
      <div>
        <h4 className={styles.heading}>Hottest tables</h4>
        {data.tables.length === 0 ? (
          <p className={styles.muted}>
            No table I/O in the window (mysqld_exporter&apos;s perf_schema.tableiowaits collector reports it).
          </p>
        ) : (
          <table className={styles.table} data-testid="db-tables">
            <colgroup>
              <col style={{ width: '34%' }} />
              <col span={6} />
            </colgroup>
            <thead>
              <tr>
                {header('name', 'Table')}
                {header('waitSeconds', 'I/O wait')}
                {header('share', 'Share')}
                {header('fetch', 'Fetches')}
                {header('insert', 'Inserts')}
                {header('update', 'Updates')}
                {header('delete', 'Deletes')}
              </tr>
            </thead>
            <tbody>
              {rows.map((t) => (
                <tr key={t.name}>
                  <td className={styles.mono} title={`${t.schema}.${t.table}`}>
                    {t.schema}.{t.table}
                  </td>
                  <td className={styles.numCell}>{formatMs(t.waitSeconds * 1000)}</td>
                  <td className={styles.numCell}>{formatShare(t.share)}</td>
                  <td className={styles.numCell}>{formatCount(t.fetch)}</td>
                  <td className={styles.numCell}>{formatCount(t.insert)}</td>
                  <td className={styles.numCell}>{formatCount(t.update)}</td>
                  <td className={styles.numCell}>{formatCount(t.delete)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
      <div>
        <h4 className={styles.heading}>
          Indexes not used in the {windowLabel}
          {data.unusedIndexes ? ` (${data.unusedTotal})` : ''}
        </h4>
        {!data.unusedIndexes ? (
          <p className={styles.muted}>{data.unusedNote}</p>
        ) : data.unusedIndexes.length === 0 ? (
          <p className={styles.muted}>Every index was used in the window.</p>
        ) : (
          <>
            <p className={styles.muted}>
              No fetch, update or delete went through these indexes in the window, and each existed from its start to
              its end. They still cost every insert. The primary key is never listed. An index used only by a monthly
              job looks unused over a shorter window.
            </p>
            <ul className={styles.indexes}>
              {data.unusedIndexes.map((ix) => (
                <li key={`${ix.schema}.${ix.table}.${ix.index}`}>
                  <span className={styles.mono}>
                    {ix.schema}.{ix.table}.{ix.index}
                  </span>
                  {ix.tableIdle && <span className={styles.muted}> · the table saw no I/O either</span>}
                </li>
              ))}
            </ul>
            {data.unusedTotal > data.unusedIndexes.length && (
              <p className={styles.muted}>And {formatCount(data.unusedTotal - data.unusedIndexes.length)} more.</p>
            )}
          </>
        )}
      </div>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(2)};
  `,
  heading: css`
    margin: ${theme.spacing(0, 0, 1)};
    font-size: ${theme.typography.h5.fontSize};
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  indexes: css`
    margin: ${theme.spacing(1, 0, 0)};
    padding-left: ${theme.spacing(2)};
    columns: 2 320px;
    li {
      break-inside: avoid;
    }
  `,
});
