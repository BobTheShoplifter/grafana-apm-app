import React, { useMemo } from 'react';
import { useSearchParams } from 'react-router-dom';
import { PluginPage } from '@grafana/runtime';
import {
  Alert,
  Combobox,
  FilterPill,
  Icon,
  Input,
  LoadingPlaceholder,
  Spinner,
  useStyles2,
  useTheme2,
} from '@grafana/ui';
import { GrafanaTheme2, PageLayoutType } from '@grafana/data';
import { css } from '@emotion/css';
import { DatabasesResponse, DBServiceCall, DBTiesResponse, getDatabases, getDatabaseTies } from '../api/databases';
import { useTimeRange } from '../utils/timeRange';
import { sanitizeParam, useAppNavigate } from '../utils/navigation';
import { useFetch } from '../utils/useFetch';
import { useSettled } from '../utils/useSettled';
import { useUrlParams } from '../utils/useUrlState';
import { useConfiguredEnvironments, usePluginDatasources } from '../utils/datasources';
import { HeaderTimeControls } from '../components/HeaderTimeControls';
import { DepTypeIcon } from '../components/DepTypeIcon';
import { Sparkline } from '../components/Sparkline';
import { SortHeader, getTableStyles, useTableSort } from '../components/SortableTable';
import { formatMs } from './endpoint/format';
import { LoadWarnings, PageNote, Section } from './endpoint/Section';
import { formatPerSecond } from './queues/queueModel';
import { ConnectionsCell, DBStatePills, UserChips } from './databases/DbParts';
import {
  DbSortField,
  hostsOf,
  kindIcon,
  kindLabel,
  matchesDbSearch,
  needsAttention,
  serverPagePath,
  sortRow,
  tieText,
  usersOf,
  whereText,
} from './databases/dbModel';

/**
 * The Databases page: every database server the exporters report (MySQL, Redis, CloudNativePG),
 * with its health in words, throughput, main latency, connections against the limit, and the
 * services that use it where the tie is certain. The servers' numbers come first; which services
 * use them (span metrics, and for MySQL the statements in traces) loads after.
 */
function Databases() {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const appNavigate = useAppNavigate();
  const [searchParams] = useSearchParams();
  const setUrl = useUrlParams();
  const envFilter = sanitizeParam(searchParams.get('environment') ?? '');
  const search = searchParams.get('dbQ') ?? '';
  const kindFilter = searchParams.get('dbKind') ?? '';
  const attentionOnly = searchParams.get('dbView') === 'attention';
  const { fromMs, toMs } = useTimeRange();
  const configuredEnvs = useConfiguredEnvironments();
  const ds = usePluginDatasources(envFilter || undefined);
  const tracesUid = ds.tracesUid ?? '';

  const list = useFetch<DatabasesResponse>(
    () => getDatabases(fromMs, toMs, envFilter || undefined),
    [fromMs, toMs, envFilter]
  );
  // The ties wait for the table: their Tempo reads would compete with the numbers.
  const listSettled = useSettled(!!list.data || !!list.error);
  const ties = useFetch<DBTiesResponse>(
    () => getDatabaseTies(fromMs, toMs, tracesUid, envFilter || undefined),
    [fromMs, toMs, tracesUid, envFilter],
    { skip: !listSettled }
  );
  const tiesPending = !ties.data && !ties.error;

  const rows = useMemo(() => list.data?.servers ?? [], [list.data]);
  const kinds = useMemo(() => {
    const counts = new Map<string, number>();
    for (const r of rows) {
      counts.set(r.kind, (counts.get(r.kind) ?? 0) + 1);
    }
    return [...counts.entries()].sort((a, b) => b[1] - a[1]);
  }, [rows]);
  const attentionCount = rows.filter(needsAttention).length;

  const { sortField, sortDir, toggleSort, comparator } = useTableSort<DbSortField>('attention', 'desc', 'db');
  const shown = rows
    .filter((r) => (!kindFilter || r.kind === kindFilter) && (!attentionOnly || needsAttention(r)))
    .map((r) => ({ r, users: usersOf(ties.data, r.id), hosts: hostsOf(ties.data, r.id) }))
    .filter(({ r, users, hosts }) => matchesDbSearch(r, users, hosts, search))
    .map(({ r, users, hosts }) => ({ ...sortRow(r, users), userList: users, hostList: hosts }))
    .sort(comparator);

  const untied = (ties.data?.hosts ?? []).filter((h) => !h.serverId);
  const openService = (s: DBServiceCall) =>
    appNavigate(`services/${encodeURIComponent(s.namespace || '_')}/${encodeURIComponent(s.service)}`, {
      tab: 'database',
      ...(envFilter ? { environment: envFilter } : {}),
    });
  const openServer = (id: string) =>
    appNavigate(serverPagePath(id), envFilter ? { environment: envFilter } : undefined);
  const header = (field: DbSortField, label: string) => (
    <SortHeader field={field} label={label} sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
  );

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.container}>
        <div className={styles.headerRow}>
          <p className={styles.description}>
            The database servers your services use, as their own exporters see them: are they healthy, how busy, how
            close to their limits, and who uses them.
          </p>
          <HeaderTimeControls />
        </div>

        <div className={styles.filters}>
          <Input
            prefix={<Icon name="search" />}
            placeholder="Search servers, hosts and services…"
            width={34}
            value={search}
            onChange={(e) => setUrl({ dbQ: e.currentTarget.value }, { replace: true })}
          />
          {configuredEnvs.length > 0 && (
            <Combobox
              options={[
                { label: 'All environments', value: '' },
                ...configuredEnvs.map((e) => ({ label: e, value: e })),
              ]}
              value={envFilter}
              onChange={(v) => setUrl({ environment: v?.value ?? '' }, { replace: true })}
              width={24}
              placeholder="Environment"
            />
          )}
          {/* Also while a filter is on, so one that matches nothing here can still be cleared. */}
          {(kinds.length > 1 || !!kindFilter) && (
            <span className={styles.pills}>
              <FilterPill label="All kinds" selected={!kindFilter} onClick={() => setUrl({ dbKind: null })} />
              {kinds.map(([k, n]) => (
                <FilterPill
                  key={k}
                  label={`${kindLabel(k)} (${n})`}
                  selected={kindFilter === k}
                  onClick={() => setUrl({ dbKind: kindFilter === k ? null : k })}
                />
              ))}
            </span>
          )}
          <FilterPill
            label={`Needs attention (${attentionCount} of ${rows.length})`}
            selected={attentionOnly}
            onClick={() => setUrl({ dbView: attentionOnly ? null : 'attention' })}
          />
        </div>

        <LoadWarnings
          error={list.error}
          hasData={!!list.data}
          incomplete={list.data?.incomplete}
          source="spanmetrics"
        />
        <PageNote text={list.data?.note ?? null} />

        {list.loading && !list.data && <LoadingPlaceholder text="Reading the database exporters…" />}

        {list.data && rows.length === 0 && (
          <Alert severity="info" title="No database servers in this window">
            No mysqld_exporter, redis_exporter or CloudNativePG metrics in the metrics store for this window. Servers
            show up here when their exporter is scraped into it.
          </Alert>
        )}

        {rows.length > 0 && (
          <div className={list.stale ? styles.dimmed : undefined}>
            <table className={styles.table} data-testid="databases-table">
              <thead>
                <tr>
                  {header('name', 'Server')}
                  {header('users', 'Used by')}
                  {header('throughput', 'Throughput')}
                  {header('latency', 'Latency')}
                  {header('connections', 'Connections')}
                </tr>
              </thead>
              <tbody>
                {shown.map(({ row, userList: users, hostList: hosts }) => (
                  <tr key={row.id} className={styles.clickableRow} onClick={() => openServer(row.id)}>
                    <td className={styles.serverCell}>
                      <div className={styles.serverName}>
                        <DepTypeIcon type={kindIcon(row.kind)} size={16} />
                        <span className={styles.serverNameText} title={`${row.name}\n${row.id}`}>
                          {row.name}
                        </span>
                      </div>
                      <div className={styles.meta}>
                        <span title={row.source ? `Read from ${row.source}` : undefined}>
                          {kindLabel(row.kind)}
                          {row.version ? ` ${row.version}` : ''}
                          {whereText(row) ? ` · ${whereText(row)}` : ''}
                          {row.members.length > 1 ? ` · ${row.members.length} instances` : ''}
                        </span>
                        <DBStatePills row={row} />
                      </div>
                      {hosts.length > 0 && (
                        <div className={styles.hosts} title={tieText(hosts)}>
                          {[...new Set(hosts.map((h) => h.address))].join(', ')}
                        </div>
                      )}
                    </td>
                    <td>
                      {tiesPending ? <Spinner inline size="xs" /> : <UserChips users={users} onOpen={openService} />}
                    </td>
                    <td className={styles.numCell}>
                      {row.throughput !== undefined ? (
                        <span className={styles.rateCell}>
                          <span>
                            {formatPerSecond(row.throughput)}
                            <span className={styles.unit}> {row.throughputUnit.replace('/s', '')}</span>
                          </span>
                          <Sparkline
                            data={row.throughputSeries.map((v) => v ?? 0)}
                            color={theme.visualization.getColorByName('blue')}
                            width={56}
                            height={18}
                          />
                        </span>
                      ) : (
                        <span className={styles.muted}>–</span>
                      )}
                    </td>
                    <td className={styles.numCell}>
                      {row.latencyMs !== undefined ? (
                        <span title={row.latencyLabel}>
                          {formatMs(row.latencyMs)}
                          <div className={styles.unit}>{row.latencyLabel.toLowerCase()}</div>
                        </span>
                      ) : (
                        <span className={styles.muted}>–</span>
                      )}
                    </td>
                    <td className={styles.numCell}>
                      <ConnectionsCell row={row} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {shown.length === 0 && <p className={styles.muted}>No servers match the filters.</p>}
          </div>
        )}

        {ties.data?.note && <PageNote text={ties.data.note} />}
        {untied.length > 0 && (
          <Section title={`Hosts not tied to a server (${untied.length})`} icon="link" defaultOpen={false}>
            <p className={styles.muted}>
              Database hosts the services call that no exporter can be tied to with certainty. Their servers&apos;
              numbers are not shown rather than another server&apos;s.
            </p>
            <ul className={styles.untied}>
              {untied.map((h) => (
                <li key={`${h.address}|${h.scope ?? ''}`}>
                  <span className={styles.untiedHost}>
                    <DepTypeIcon type={h.system} size={14} />
                    <span className={styles.mono}>{h.address}</span>
                    {h.scope && <span className={styles.muted}>({h.scope})</span>}
                    <UserChips users={h.services} onOpen={openService} />
                  </span>
                  <span className={styles.reason}>{h.reason}</span>
                </li>
              ))}
            </ul>
          </Section>
        )}
      </div>
    </PluginPage>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1.5)};
  `,
  headerRow: css`
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: ${theme.spacing(1)};
    flex-wrap: wrap;
  `,
  description: css`
    color: ${theme.colors.text.secondary};
    margin: 0;
  `,
  filters: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1.5)};
    flex-wrap: wrap;
  `,
  pills: css`
    display: inline-flex;
    gap: ${theme.spacing(0.5)};
    flex-wrap: wrap;
  `,
  serverCell: css`
    max-width: 440px;
  `,
  serverName: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    font-weight: ${theme.typography.fontWeightMedium};
    color: ${theme.colors.text.link};
    overflow: hidden;
    white-space: nowrap;
    & > :first-child {
      flex-shrink: 0;
    }
  `,
  // A flex item does not shrink below its text unless told to: without min-width the name was
  // cut off at the cell's edge with no ellipsis.
  serverNameText: css`
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
  `,
  meta: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin-top: ${theme.spacing(0.25)};
  `,
  hosts: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    margin-top: ${theme.spacing(0.25)};
  `,
  rateCell: css`
    display: inline-flex;
    align-items: center;
    justify-content: flex-end;
    gap: ${theme.spacing(1)};
    white-space: nowrap;
  `,
  unit: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  dimmed: css`
    opacity: 0.6;
    transition: opacity 150ms;
  `,
  untied: css`
    list-style: none;
    margin: ${theme.spacing(1, 0, 0)};
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
    li {
      display: flex;
      flex-direction: column;
      gap: 2px;
    }
  `,
  untiedHost: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  reason: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    padding-left: ${theme.spacing(3)};
  `,
});

export default Databases;
