import React, { useMemo, useState } from 'react';
import { useStyles2, Icon, Badge, Tooltip } from '@grafana/ui';
import { GrafanaTheme2 } from '@grafana/data';
import { css } from '@emotion/css';
import { DatabaseServersResponse, getTopQueries, MySQLStatementStats, TopQuery } from '../../../api/analytics';
import { useFetch } from '../../../utils/useFetch';
import { DataState } from '../../../components/DataState';
import { SortHeader, useTableSort, getTableStyles } from '../../../components/SortableTable';
import { DepTypeIcon } from '../../../components/DepTypeIcon';
import { formatDuration } from '../../../utils/format';
import { formatMs } from '../../endpoint/format';
import { LoadWarnings } from '../../endpoint/Section';
import { queryTracesUrl, statementLabel } from './queryLinks';

type SortField = 'statement' | 'dbSystem' | 'count' | 'errors' | 'totalTimeMs' | 'avgTimeMs' | 'p95Ms';

interface TopQueriesSectionProps {
  namespace: string;
  service: string;
  fromMs: number;
  toMs: number;
  tracesUid: string;
  /** The database servers' answer: MySQL's own numbers for statements matched to one digest. */
  servers?: DatabaseServersResponse | null;
}

/** Key of a statement in the servers' answer. */
const statKey = (system: string, statement: string) => `${system.toLowerCase()}|${statement}`;

/**
 * "Top queries" — the Database tab's per-statement analysis (issue #119 §4.2).
 *
 * Answers the app-developer question "which of my queries should I optimize?"
 * with every database call in the window counted (TraceQL metrics on the
 * backend), grouped by normalized statement — never a raw literal (§6). The one
 * list is re-sortable by the three PRD lenses: total time (the expensive one),
 * count (the frequent one), and p95 (the tail).
 */
export function TopQueriesSection({ namespace, service, fromMs, toMs, tracesUid, servers }: TopQueriesSectionProps) {
  const styles = useStyles2(getStyles);
  const serverStats = useMemo(() => {
    const m = new Map<string, MySQLStatementStats>();
    for (const st of servers?.statements ?? []) {
      m.set(statKey(st.dbSystem, st.statement), st);
    }
    return m;
  }, [servers]);
  const { sortField, sortDir, toggleSort, comparator } = useTableSort<SortField>('totalTimeMs', 'desc');

  const {
    data,
    loading,
    error: fetchError,
  } = useFetch(
    () => getTopQueries(namespace, service, fromMs, toMs, tracesUid),
    [namespace, service, fromMs, toMs, tracesUid],
    { skip: !tracesUid }
  );

  const queries = useMemo(() => data?.queries ?? [], [data]);
  const sorted = useMemo(() => [...queries].sort(comparator), [queries, comparator]);

  const unavailable = data?.mode === 'unavailable';
  const isEmpty = !loading && !fetchError && !unavailable && queries.length === 0;

  return (
    <div className={styles.section}>
      <h4 className={styles.sectionTitle}>Top queries</h4>
      <p className={styles.sectionSubtitle}>
        Every database call in the window, grouped by statement. Sort by total time (the most expensive), calls (the
        most frequent), or P95 (the slow tail) to decide what to optimize. Values in statements are replaced by ?.
      </p>

      <DataState
        loading={loading}
        error={fetchError ?? null}
        empty={isEmpty}
        loadingText="Counting every database call in the window…"
        emptyTitle="No query statements found"
        emptyMessage="No database client spans were found in the window. Widen the range, or check that the service exports CLIENT spans with a db.system.name (or db.system) attribute."
      >
        {unavailable ? (
          <div className={styles.notice}>
            <Icon name="exclamation-triangle" />
            <span>
              {data?.note || 'Trace search is currently unavailable. Try again shortly or narrow the time range.'}
            </span>
          </div>
        ) : (
          <>
            <LoadWarnings error={null} hasData incomplete={data?.incomplete} />
            <table className={styles.table} aria-label="Top database queries">
              <colgroup>
                <col style={{ width: 'auto' }} />
                <col style={{ width: '12%' }} />
                <col style={{ width: '9%' }} />
                <col style={{ width: '8%' }} />
                <col style={{ width: '12%' }} />
                <col style={{ width: '10%' }} />
                <col style={{ width: '10%' }} />
                <col style={{ width: '44px' }} />
              </colgroup>
              <thead>
                <tr>
                  <SortHeader
                    field="statement"
                    label="Statement"
                    sortField={sortField}
                    sortDir={sortDir}
                    onSort={toggleSort}
                  />
                  <SortHeader
                    field="dbSystem"
                    label="System"
                    sortField={sortField}
                    sortDir={sortDir}
                    onSort={toggleSort}
                  />
                  <SortHeader field="count" label="Calls" sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
                  <SortHeader
                    field="errors"
                    label="Errors"
                    sortField={sortField}
                    sortDir={sortDir}
                    onSort={toggleSort}
                  />
                  <SortHeader
                    field="totalTimeMs"
                    label="Total time"
                    sortField={sortField}
                    sortDir={sortDir}
                    onSort={toggleSort}
                  />
                  <SortHeader
                    field="avgTimeMs"
                    label="Avg"
                    sortField={sortField}
                    sortDir={sortDir}
                    onSort={toggleSort}
                  />
                  <SortHeader field="p95Ms" label="P95" sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
                  <th scope="col" aria-label="Traces" />
                </tr>
              </thead>
              <tbody>
                {sorted.map((q, i) => (
                  <QueryRow
                    key={`${q.dbSystem}:${q.statement}:${i}`}
                    query={q}
                    tracesUid={tracesUid}
                    fromMs={fromMs}
                    toMs={toMs}
                    server={serverStats.get(statKey(q.dbSystem, q.statement))}
                  />
                ))}
              </tbody>
            </table>
            <p className={styles.footnote}>
              {data && (
                <>
                  {data.spans.toLocaleString()} database call{data.spans === 1 ? '' : 's'} counted over{' '}
                  {formatWindow(data.windowSeconds)}, {data.statements.toLocaleString()} statement
                  {data.statements === 1 ? '' : 's'}
                  {data.statements > queries.length && ` (the ${queries.length} with the most total time shown)`}.
                </>
              )}
              {servers && <ServerStatsNote servers={servers} />}
            </p>
          </>
        )}
      </DataState>
    </div>
  );
}

function QueryRow({
  query,
  tracesUid,
  fromMs,
  toMs,
  server,
}: {
  query: TopQuery;
  tracesUid: string;
  fromMs: number;
  toMs: number;
  server?: MySQLStatementStats;
}) {
  const styles = useStyles2(getStyles);
  const [expanded, setExpanded] = useState(false);
  const isKeyValue = /redis|valkey|keydb|memcached|dragonfly/i.test(query.dbSystem);
  const opWord = isKeyValue ? 'command' : 'query';
  const traceHref = tracesUid && query.traceQL ? queryTracesUrl(tracesUid, query.traceQL, fromMs, toMs) : undefined;

  return (
    <tr>
      <td>
        <button
          type="button"
          className={expanded ? styles.statementExpanded : styles.statement}
          onClick={() => setExpanded((v) => !v)}
          title={
            expanded
              ? 'Collapse'
              : server
                ? "Expand: full statement and the database server's numbers"
                : 'Expand full statement'
          }
        >
          {statementLabel(query.statement)}
        </button>
        {server && server.flags && server.flags.length > 0 && (
          <span className={styles.flags}>
            {server.flags.map((f) => (
              <Badge
                key={f.kind}
                text={f.text}
                color={f.kind === 'errors' || f.kind === 'full_scan' ? 'red' : 'orange'}
              />
            ))}
          </span>
        )}
        {expanded && server && <ServerNumbers stats={server} />}
      </td>
      <td>
        <span className={styles.systemCell}>
          <DepTypeIcon type={query.dbSystem} size={16} />
          <span>{query.dbSystem}</span>
        </span>
      </td>
      <td className={styles.numCell}>{query.count.toLocaleString()}</td>
      <td className={query.errors > 0 ? styles.numCellError : styles.numCell}>{query.errors.toLocaleString()}</td>
      <td className={styles.numCell}>{formatDuration(query.totalTimeMs, 'ms')}</td>
      <td className={styles.numCell}>{formatDuration(query.avgTimeMs, 'ms')}</td>
      <td className={styles.numCell}>{formatDuration(query.p95Ms, 'ms')}</td>
      <td className={styles.linkCell}>
        {traceHref ? (
          <Tooltip content={`Traces that ran this ${opWord}`}>
            <a href={traceHref} className={styles.traceLink} aria-label={`Traces that ran this ${opWord}`}>
              <Icon name="compass" size="sm" />
            </a>
          </Tooltip>
        ) : (
          <Badge text="—" color="darkgrey" />
        )}
      </td>
    </tr>
  );
}

/** MySQL's own numbers for the statement (performance_schema digest, every client of the server). */
function ServerNumbers({ stats: s }: { stats: MySQLStatementStats }) {
  const styles = useStyles2(getStyles);
  const items: Array<[string, string]> = [
    ['Server calls (all clients)', s.calls.toLocaleString()],
    ['Server avg', formatDuration(s.avgLatencyMs, 'ms')],
    ['Rows examined / call', fmt(s.rowsExaminedPerCall)],
    ['Rows sent / call', fmt(s.rowsSentPerCall)],
    ['Rows affected / call', fmt(s.rowsAffectedPerCall)],
    ['Without an index', `${Math.round(s.noIndexShare * 100)}% of calls`],
    ['Temp tables (on disk)', `${fmt(s.tmpTables)} (${fmt(s.tmpDiskTables)})`],
    ['Lock time / call', formatMs(s.lockTimeMsPerCall)],
    ['Errors on the server', fmt(s.errors)],
  ];
  if (s.cpuTimeMsPerCall > 0) {
    items.splice(2, 0, ['CPU / call', formatMs(s.cpuTimeMsPerCall)]);
  }
  return (
    <dl className={styles.serverNumbers} aria-label="Database server numbers">
      {items.map(([k, v]) => (
        <div key={k}>
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}

function ServerStatsNote({ servers }: { servers: DatabaseServersResponse }) {
  const n = servers.statements.length;
  if (n === 0 && servers.ambiguousStatements === 0) {
    return null;
  }
  return (
    <>
      {' '}
      MySQL&apos;s own numbers (expand a row) for {n} statement{n === 1 ? '' : 's'} matched to exactly one digest.
      {servers.ambiguousStatements > 0 &&
        ` ${servers.ambiguousStatements} matched more than one digest${
          servers.digestTextLimit ? ` (the exporter cuts digest texts at ${servers.digestTextLimit} characters)` : ''
        } and show none.`}
    </>
  );
}

function fmt(v: number): string {
  return v.toLocaleString(undefined, { maximumFractionDigits: 1 });
}

function formatWindow(seconds: number): string {
  if (seconds >= 3600) {
    const h = seconds / 3600;
    return `${h % 1 === 0 ? h : h.toFixed(1)}h`;
  }
  if (seconds >= 60) {
    return `${Math.round(seconds / 60)}m`;
  }
  return `${seconds}s`;
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  numCellError: css`
    text-align: right;
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.error.text};
  `,
  section: css`
    display: flex;
    flex-direction: column;
  `,
  sectionTitle: css`
    font-size: ${theme.typography.h5.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    margin: 0 0 ${theme.spacing(0.5)} 0;
    color: ${theme.colors.text.primary};
  `,
  sectionSubtitle: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    margin: 0 0 ${theme.spacing(1)} 0;
  `,
  statement: css`
    display: block;
    width: 100%;
    text-align: left;
    background: none;
    border: none;
    padding: 0;
    margin: 0;
    cursor: pointer;
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.primary};
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    &:hover {
      color: ${theme.colors.text.link};
    }
  `,
  statementExpanded: css`
    display: block;
    width: 100%;
    text-align: left;
    background: none;
    border: none;
    padding: 0;
    margin: 0;
    cursor: pointer;
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.primary};
    white-space: pre-wrap;
    word-break: break-word;
  `,
  systemCell: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.75)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    text-transform: capitalize;
  `,
  linkCell: css`
    text-align: center;
  `,
  flags: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5)};
    margin-top: ${theme.spacing(0.5)};
  `,
  serverNumbers: css`
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
    gap: ${theme.spacing(0.5, 1.5)};
    margin: ${theme.spacing(1)} 0 0 0;
    padding: ${theme.spacing(1)};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    dt {
      color: ${theme.colors.text.secondary};
    }
    dd {
      margin: 0;
      font-variant-numeric: tabular-nums;
    }
  `,
  traceLink: css`
    color: ${theme.colors.text.secondary};
    &:hover {
      color: ${theme.colors.text.link};
    }
  `,
  notice: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    padding: ${theme.spacing(1.5)};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  footnote: css`
    margin: ${theme.spacing(1)} 0 0 0;
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
  `,
});
