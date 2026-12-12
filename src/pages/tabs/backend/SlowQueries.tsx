import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Button, Icon, Tooltip, useStyles2 } from '@grafana/ui';
import { getTopQueries, TopQueriesResponse, TopQuery } from '../../../api/analytics';
import { DepTypeIcon } from '../../../components/DepTypeIcon';
import { useFetch } from '../../../utils/useFetch';
import { useUrlParams } from '../../../utils/useUrlState';
import { LoadWarnings, SectionLoading } from '../../endpoint/Section';
import { formatMs } from '../../endpoint/format';
import { queryTracesUrl, statementLabel } from '../database/queryLinks';
import { useNPlusOne } from '../database/NPlusOneSection';
import { NPlusOneChip } from '../database/NPlusOneChip';

/** How many statements the Backend tab shows; the Database tab lists the rest. */
export const SLOW_QUERY_ROWS = 10;

interface Props {
  namespace: string;
  service: string;
  tracesUid: string;
  fromMs: number;
  toMs: number;
}

/**
 * The service's slowest database statements by total time, like an APM tool's database
 * monitoring on the service page: every database call in the window counted (TraceQL
 * metrics), grouped by normalized statement. The Database tab has the full, sortable list.
 */
export function SlowQueries({ namespace, service, tracesUid, fromMs, toMs }: Props) {
  const styles = useStyles2(getStyles);
  const { data, loading, error } = useFetch<TopQueriesResponse>(
    () => getTopQueries(namespace, service, fromMs, toMs, tracesUid),
    [namespace, service, fromMs, toMs, tracesUid],
    { skip: !tracesUid }
  );

  if (!data) {
    return (
      <>
        <SectionLoading loading={loading} text="Counting every database call in the window…" />
        {error && <p className={styles.empty}>Could not load database queries: {error}</p>}
      </>
    );
  }
  if (data.mode === 'unavailable') {
    return <p className={styles.empty}>{data.note || 'Tempo did not answer.'}</p>;
  }
  const rows = data.queries.slice(0, SLOW_QUERY_ROWS);
  return (
    <>
      <LoadWarnings error={error} hasData incomplete={data.incomplete} />
      {rows.length === 0 ? (
        <p className={styles.empty}>No database calls in the window.</p>
      ) : (
        <table className={styles.table} aria-label="Slowest database queries">
          <thead>
            <tr>
              <th>Query</th>
              <th>Database</th>
              <th className={styles.num}>Calls</th>
              <th className={styles.num}>p95</th>
              <th className={styles.num}>Errors</th>
              <th className={styles.timeCol}>Total time</th>
              <th aria-label="Traces" />
            </tr>
          </thead>
          <tbody>
            {rows.map((q) => (
              <QueryRow
                key={`${q.dbSystem}|${q.statement}`}
                query={q}
                tracesUid={tracesUid}
                fromMs={fromMs}
                toMs={toMs}
              />
            ))}
          </tbody>
        </table>
      )}
      <p className={styles.footnote}>
        {data.spans.toLocaleString()} database calls, {formatMs(data.totalTimeMs)} in total, {data.statements}{' '}
        {data.statements === 1 ? 'statement' : 'statements'}. Values in statements are replaced by ?.
      </p>
    </>
  );
}

/**
 * The service's N+1 patterns as a chip above the slowest queries, so they show on the Backend
 * tab too. Reads the same kept scan as the Database tab; clicking opens that tab.
 */
export function NPlusOneNotice({ namespace, service, tracesUid, fromMs, toMs }: Props) {
  const styles = useStyles2(getStyles);
  const update = useUrlParams();
  const { data } = useNPlusOne(namespace, service, fromMs, toMs, tracesUid);
  if (!data || data.mode !== 'traceql' || data.patterns.length === 0) {
    return null;
  }
  const worst = data.patterns[0];
  return (
    <p className={styles.nplusone}>
      <NPlusOneChip data={data} onClick={() => update({ tab: 'database' })} />
      <span>
        Worst: <code>{worst.endpoint}</code> runs {worst.dbSystem} <code>{statementLabel(worst.statement)}</code>{' '}
        {worst.medianRepeats}× per request.
      </span>
    </p>
  );
}

/** Opens the Database tab, which lists and sorts every statement. */
export function AllQueriesLink() {
  const update = useUrlParams();
  return (
    <Button size="sm" variant="secondary" fill="text" icon="database" onClick={() => update({ tab: 'database' })}>
      All queries
    </Button>
  );
}

function QueryRow({
  query,
  tracesUid,
  fromMs,
  toMs,
}: { query: TopQuery; tracesUid: string } & Pick<Props, 'fromMs' | 'toMs'>) {
  const styles = useStyles2(getStyles);
  const pct = Math.round(query.timeShare * 100);
  const statement = statementLabel(query.statement);
  return (
    <tr>
      <td className={styles.statement} title={statement}>
        {statement}
      </td>
      <td>
        <span className={styles.system}>
          <DepTypeIcon type={query.dbSystem} size={16} />
          {query.dbSystem}
        </span>
      </td>
      <td className={styles.num}>{query.count.toLocaleString()}</td>
      <td className={styles.num}>{formatMs(query.p95Ms)}</td>
      <td className={query.errors > 0 ? styles.numError : styles.num}>{query.errors.toLocaleString()}</td>
      <td>
        <div className={styles.share} title={`${pct}% of the service's database time`}>
          <span className={styles.shareText}>{formatMs(query.totalTimeMs)}</span>
          <div className={styles.shareTrack}>
            <div className={styles.shareFill} style={{ width: `${Math.max(1, pct)}%` }} />
          </div>
        </div>
      </td>
      <td className={styles.linkCell}>
        {query.traceQL && (
          <Tooltip content="Traces that ran this query">
            <a
              href={queryTracesUrl(tracesUid, query.traceQL, fromMs, toMs)}
              className={styles.link}
              aria-label="Traces that ran this query"
            >
              <Icon name="gf-traces" size="sm" />
            </a>
          </Tooltip>
        )}
      </td>
    </tr>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  nplusone: css`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(1)};
    margin: 0 0 ${theme.spacing(1)} 0;
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    code {
      font-family: ${theme.typography.fontFamilyMonospace};
      color: ${theme.colors.text.primary};
    }
  `,
  table: css`
    width: 100%;
    /* Narrower than this (phones) the columns run into each other: the table scrolls instead. */
    min-width: 46rem;
    border-collapse: collapse;
    table-layout: fixed;
    font-size: ${theme.typography.bodySmall.fontSize};
    th {
      text-align: left;
      color: ${theme.colors.text.secondary};
      font-weight: ${theme.typography.fontWeightMedium};
      padding: ${theme.spacing(0.5, 1)};
      border-bottom: 1px solid ${theme.colors.border.medium};
    }
    td {
      padding: ${theme.spacing(0.75, 1)};
      border-bottom: 1px solid ${theme.colors.border.weak};
      vertical-align: middle;
    }
    th:nth-of-type(1) {
      width: auto;
    }
    th:nth-of-type(2) {
      width: 13%;
    }
    th:nth-of-type(3),
    th:nth-of-type(4),
    th:nth-of-type(5) {
      width: 9%;
    }
    th:nth-of-type(7) {
      width: 36px;
    }
  `,
  timeCol: css`
    width: 18%;
  `,
  statement: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  system: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.75)};
    color: ${theme.colors.text.secondary};
  `,
  num: css`
    text-align: right !important;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  numError: css`
    text-align: right !important;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    color: ${theme.colors.error.text};
  `,
  share: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
  `,
  shareText: css`
    min-width: 56px;
    text-align: right;
    font-variant-numeric: tabular-nums;
  `,
  shareTrack: css`
    flex: 1;
    height: 8px;
    border-radius: 2px;
    background: ${theme.colors.background.canvas};
    overflow: hidden;
  `,
  shareFill: css`
    height: 100%;
    background: ${theme.colors.primary.main};
  `,
  linkCell: css`
    text-align: center;
  `,
  link: css`
    color: ${theme.colors.text.secondary};
    &:hover {
      color: ${theme.colors.text.link};
    }
  `,
  empty: css`
    color: ${theme.colors.text.secondary};
    margin: ${theme.spacing(1, 0)};
  `,
  footnote: css`
    margin: ${theme.spacing(1, 0, 0)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
});
