import React, { useMemo } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, Button, Icon, Input, useStyles2 } from '@grafana/ui';
import { EndpointKind, ServiceEndpointRow } from '../../../api/client';
import { formatErrorRate, formatRate } from '../../../utils/format';
import { useUrlParams, useUrlString } from '../../../utils/useUrlState';
import { formatMs } from '../../endpoint/format';
import { formatTotal } from '../../dependency/DependencyViews';

type SortKey = 'name' | 'requests' | 'totalSec' | 'p50Ms' | 'p95Ms' | 'p99Ms' | 'errors' | 'errorRate';

const COLUMNS: Array<{ key: SortKey; label: string; num: boolean }> = [
  { key: 'name', label: 'Endpoint', num: false },
  { key: 'requests', label: 'Requests', num: true },
  { key: 'totalSec', label: 'Total time', num: true },
  { key: 'p50Ms', label: 'p50', num: true },
  { key: 'p95Ms', label: 'p95', num: true },
  { key: 'p99Ms', label: 'p99', num: true },
  { key: 'errors', label: 'Errors', num: true },
  { key: 'errorRate', label: 'Error rate', num: true },
];

const PAGE = 25;

/** "GET /v1/users/:id" → ["GET", "/v1/users/:id"]. */
function splitMethod(name: string): [string, string] {
  const m = name.match(/^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+(.+)$/);
  return m ? [m[1], m[2]] : ['', name];
}

/** A row as the endpoint panel steps through it. Pure. */
function endpointRefOf(r: ServiceEndpointRow): { name: string; kind: EndpointKind } {
  return { name: r.name, kind: r.kind === 'consumer' ? 'consumer' : 'server' };
}

/** Sorts rows; pure, for tests. Names sort A-Z first, numbers largest first. */
export function sortEndpoints(rows: ServiceEndpointRow[], key: SortKey, dir: 'asc' | 'desc'): ServiceEndpointRow[] {
  const sign = dir === 'asc' ? 1 : -1;
  return [...rows].sort((a, b) => {
    const av = a[key];
    const bv = b[key];
    const c = typeof av === 'string' && typeof bv === 'string' ? av.localeCompare(bv) : (av as number) - (bv as number);
    return c * sign || a.name.localeCompare(b.name);
  });
}

/**
 * Every endpoint of the service, from every span: sortable by any column (the sort and the
 * search live in the URL, so Back returns to the same view), with the total-time column drawn
 * as a bar like an APM resource list. A row opens the endpoint page.
 */
export function ServiceEndpointsTable({
  rows,
  onOpen,
}: {
  rows: ServiceEndpointRow[];
  /** Opens an endpoint; order is the table's endpoints as sorted and searched, for stepping. */
  onOpen?: (name: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
}) {
  const styles = useStyles2(getStyles);
  const [sortRaw] = useUrlString('seSort', 'totalSec');
  const [dirRaw] = useUrlString('seDir', 'desc');
  const [search] = useUrlString('seQ', '');
  const [pageRaw] = useUrlString('sePage', '0');
  const setUrl = useUrlParams();
  const sortKey = (COLUMNS.some((c) => c.key === sortRaw) ? sortRaw : 'totalSec') as SortKey;
  const dir: 'asc' | 'desc' = dirRaw === 'asc' ? 'asc' : 'desc';

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    return q ? rows.filter((r) => r.name.toLowerCase().includes(q)) : rows;
  }, [rows, search]);
  const sorted = useMemo(() => sortEndpoints(filtered, sortKey, dir), [filtered, sortKey, dir]);
  const pages = Math.max(1, Math.ceil(sorted.length / PAGE));
  // The page in the URL can be past the end after the window or search narrows the list.
  const page = Math.min(Math.max(0, Math.floor(Number(pageRaw)) || 0), pages - 1);
  const shown = sorted.slice(page * PAGE, page * PAGE + PAGE);
  const maxTotal = Math.max(1e-9, ...rows.map((r) => r.totalSec));

  // One URL update per change (two in a row would undo each other).
  const onSort = (key: SortKey) => {
    const nextDir = key === sortKey ? (dir === 'asc' ? 'desc' : 'asc') : key === 'name' ? 'asc' : 'desc';
    setUrl({ seSort: key === 'totalSec' ? null : key, seDir: nextDir === 'desc' ? null : nextDir, sePage: null });
  };

  return (
    <div>
      <div className={styles.toolbar}>
        <Input
          prefix={<Icon name="search" />}
          placeholder="Search endpoints"
          value={search}
          // Replace, so typing does not add a history entry per keystroke.
          onChange={(e) => setUrl({ seQ: e.currentTarget.value || null, sePage: null }, { replace: true })}
          width={40}
        />
        <span className={styles.muted}>
          {filtered.length} of {rows.length} endpoints
        </span>
      </div>
      <table className={styles.table}>
        <thead>
          <tr>
            {COLUMNS.map((c) => (
              <th
                key={c.key}
                className={`${c.num ? styles.num : ''} ${styles.sortable}`}
                onClick={() => onSort(c.key)}
                aria-sort={sortKey === c.key ? (dir === 'asc' ? 'ascending' : 'descending') : undefined}
              >
                {c.label}
                {sortKey === c.key && <Icon name={dir === 'asc' ? 'arrow-up' : 'arrow-down'} size="sm" />}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {shown.length === 0 && (
            <tr>
              <td colSpan={COLUMNS.length} className={styles.muted}>
                {rows.length === 0 ? 'No requests in this window.' : 'No endpoint matches the search.'}
              </td>
            </tr>
          )}
          {shown.map((r) => {
            const [method, path] = splitMethod(r.name);
            const kind: EndpointKind = r.kind === 'consumer' ? 'consumer' : 'server';
            return (
              <tr
                key={`${r.kind}|${r.name}`}
                className={onOpen ? styles.row : undefined}
                onClick={onOpen ? () => onOpen(r.name, kind, sorted.map(endpointRefOf)) : undefined}
                title={onOpen ? `Open ${r.name}` : undefined}
              >
                <td className={styles.name}>
                  {method ? (
                    <Badge text={method} color="blue" className={styles.method} />
                  ) : (
                    r.kind === 'consumer' && <Badge text="consumer" color="purple" className={styles.method} />
                  )}
                  <span className={styles.path} title={r.name}>
                    {path}
                  </span>
                </td>
                <td className={styles.num} title={formatRate(r.rate)}>
                  {Math.round(r.requests).toLocaleString()}
                </td>
                <td className={styles.num}>
                  <div className={styles.totalCell}>
                    <span>{formatTotal(r.totalSec)}</span>
                    <div className={styles.track}>
                      <div className={styles.fill} style={{ width: `${(r.totalSec / maxTotal) * 100}%` }} />
                    </div>
                  </div>
                </td>
                <td className={styles.num}>{formatMs(r.p50Ms)}</td>
                <td className={styles.num}>{formatMs(r.p95Ms)}</td>
                <td className={styles.num}>{formatMs(r.p99Ms)}</td>
                <td className={r.errors > 0 ? styles.numError : styles.num}>{Math.round(r.errors).toLocaleString()}</td>
                <td className={r.errorRate > 0 ? styles.numError : styles.num}>{formatErrorRate(r.errorRate)}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {pages > 1 && (
        <div className={styles.pager}>
          <Button
            size="sm"
            variant="secondary"
            disabled={page <= 0}
            onClick={() => setUrl({ sePage: page - 1 > 0 ? String(page - 1) : null })}
          >
            Previous
          </Button>
          <span className={styles.muted}>
            Page {page + 1} of {pages}
          </span>
          <Button
            size="sm"
            variant="secondary"
            disabled={page >= pages - 1}
            onClick={() => setUrl({ sePage: String(page + 1) })}
          >
            Next
          </Button>
        </div>
      )}
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  toolbar: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(2)};
    margin: ${theme.spacing(1.5, 0, 1)};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  table: css`
    width: 100%;
    border-collapse: collapse;
    font-size: ${theme.typography.bodySmall.fontSize};
    th {
      text-align: left;
      color: ${theme.colors.text.secondary};
      font-weight: ${theme.typography.fontWeightMedium};
      padding: ${theme.spacing(0.5, 1)};
      border-bottom: 1px solid ${theme.colors.border.medium};
      white-space: nowrap;
    }
    td {
      padding: ${theme.spacing(0.75, 1)};
      border-bottom: 1px solid ${theme.colors.border.weak};
      vertical-align: middle;
    }
  `,
  sortable: css`
    cursor: pointer;
    user-select: none;
    &:hover {
      color: ${theme.colors.text.primary};
    }
    svg {
      margin-left: ${theme.spacing(0.5)};
    }
  `,
  row: css`
    cursor: pointer;
    &:hover {
      background: ${theme.colors.action.hover};
    }
  `,
  name: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    max-width: 520px;
  `,
  method: css`
    flex-shrink: 0;
  `,
  path: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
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
  totalCell: css`
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: ${theme.spacing(1)};
  `,
  track: css`
    width: 80px;
    height: 8px;
    border-radius: 2px;
    background: ${theme.colors.background.canvas};
    overflow: hidden;
  `,
  fill: css`
    height: 100%;
    background: ${theme.colors.primary.main};
  `,
  pager: css`
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: ${theme.spacing(2)};
    margin-top: ${theme.spacing(1)};
  `,
});
