import React, { useMemo } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { PluginPage } from '@grafana/runtime';
import { Alert, Badge, LoadingPlaceholder, Tooltip, useStyles2 } from '@grafana/ui';
import { GrafanaTheme2, PageLayoutType, dateTimeFormat } from '@grafana/data';
import { css } from '@emotion/css';
import {
  DBServerDetailResponse,
  DBServerRow,
  DBServiceCall,
  DBStatementServicesResponse,
  DBStatementsResponse,
  DBTablesResponse,
  DBTiesResponse,
  getDatabaseServer,
  getDatabaseStatementServices,
  getDatabaseStatements,
  getDatabaseTables,
  getDatabaseTies,
} from '../api/databases';
import { ServerStat } from '../api/analytics';
import { useTimeRange } from '../utils/timeRange';
import { sanitizeParam, useAppNavigate } from '../utils/navigation';
import { useFetch } from '../utils/useFetch';
import { useSettled } from '../utils/useSettled';
import { useInView } from '../utils/useInView';
import { useUrlParams } from '../utils/useUrlState';
import { usePluginDatasources, usePluginLabelOverrides } from '../utils/datasources';
import { datasourceStatus, useCapabilities } from '../utils/capabilities';
import { TraceDrawer } from '../components/TraceDrawer/TraceDrawer';
import { BackButton } from '../components/BackButton';
import { HeaderTimeControls } from '../components/HeaderTimeControls';
import { DepTypeIcon } from '../components/DepTypeIcon';
import { getTableStyles, SortHeader, useTableSort } from '../components/SortableTable';
import { LoadWarnings, PageNote, Section, useFetchStatus } from './endpoint/Section';
import { formatMs } from './endpoint/format';
import { useStableScene } from './endpoint/useStableScene';
import { formatAge, formatCount, formatPerSecond } from './queues/queueModel';
import { statValue } from './tabs/database/DatabaseServersSection';
import { DBStatePills, Stat } from './databases/DbParts';
import { buildDbScene, DbSceneInput, sceneKey, updateDbScene } from './databases/dbScene';
import {
  formatBytes,
  formatConnections,
  formatShare,
  formatUs,
  hostsOf,
  kindIcon,
  kindLabel,
  parseStatementParam,
  statementParam,
  usersOf,
  whereText,
} from './databases/dbModel';
import { StatementsLoading, TopStatements, servicesByDigest, servicesNote } from './databases/TopStatements';
import { StatementDrawer, StatementServicesState } from './databases/StatementDrawer';
import { TablesSection } from './databases/TablesSection';

/** The stats the header already shows as throughput, latency or connections. */
const HEADER_KEYS = new Set(['qps', 'ops', 'connections', 'clients', 'backends']);

/**
 * One database server, as a DBM host page: its states, its numbers over time, the services that
 * use it, and per kind what matters: a MySQL server's statements from every client and its
 * tables, a Redis server's commands and keyspaces, a Postgres cluster's databases.
 */
function DatabaseServer() {
  const { id = '' } = useParams<{ id: string }>();
  const [searchParams] = useSearchParams();
  const setUrl = useUrlParams();
  const envFilter = sanitizeParam(searchParams.get('environment') ?? '');
  const stmtParam = parseStatementParam(searchParams.get('stmt'));
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const { from, to, fromMs, toMs } = useTimeRange();
  const ds = usePluginDatasources(envFilter || undefined);
  const labelOverrides = usePluginLabelOverrides();
  const { caps } = useCapabilities();
  const tracesUid = ds.tracesUid ?? '';

  const detail = useFetch<DBServerDetailResponse>(
    () => getDatabaseServer(id, fromMs, toMs, envFilter || undefined),
    [id, fromMs, toMs, envFilter],
    { skip: !id }
  );
  const d = detail.data;
  const row = d?.server;
  const status = useFetchStatus(detail);
  const topSettled = useSettled(!!d || !!detail.error || !id);
  const ties = useFetch<DBTiesResponse>(
    () => getDatabaseTies(fromMs, toMs, tracesUid, envFilter || undefined),
    [fromMs, toMs, tracesUid, envFilter],
    { skip: !topSettled }
  );
  const users = useMemo(() => usersOf(ties.data, id), [ties.data, id]);
  const hosts = useMemo(() => hostsOf(ties.data, id), [ties.data, id]);

  const isMySQL = row?.kind === 'mysql' && !row.ambiguous;
  const isPostgres = row?.kind === 'postgres' && !row.ambiguous;
  const hasStatements = isMySQL || isPostgres;
  const [stmtRef, stmtVisible] = useInView('400px', topSettled && hasStatements);
  // A deep-linked statement's drawer matches its services from the statements: they load at once
  // then, not when their section scrolls into view.
  const statements = useFetch<DBStatementsResponse>(
    () => getDatabaseStatements(id, fromMs, toMs, envFilter || undefined),
    [id, fromMs, toMs, envFilter],
    { skip: !hasStatements || (!stmtVisible && !stmtParam) }
  );
  const stmtServices = useFetch<DBStatementServicesResponse>(
    () => getDatabaseStatementServices(id, fromMs, toMs, tracesUid, envFilter || undefined),
    [id, fromMs, toMs, tracesUid, envFilter],
    { skip: !hasStatements || !tracesUid || !statements.data || !ties.data }
  );
  const [tablesRef, tablesVisible] = useInView('300px', topSettled && isMySQL);
  const tables = useFetch<DBTablesResponse>(
    () => getDatabaseTables(id, fromMs, toMs, envFilter || undefined),
    [id, fromMs, toMs, envFilter],
    { skip: !isMySQL || !tablesVisible }
  );
  const byDigest = useMemo(() => servicesByDigest(stmtServices.data), [stmtServices.data]);

  const sceneInput: DbSceneInput | undefined =
    d && d.timeline.panels.length > 0 ? { timeline: d.timeline, from, to, loading: detail.stale } : undefined;
  const scene = useStableScene(
    d && id ? `${id}|${sceneKey(d.timeline)}` : null,
    sceneInput,
    buildDbScene,
    updateDbScene
  );

  const openService = (s: DBServiceCall) =>
    appNavigate(`services/${encodeURIComponent(s.namespace || '_')}/${encodeURIComponent(s.service)}`, {
      tab: 'database',
      ...(envFilter ? { environment: envFilter } : {}),
    });
  const openStatement = (schema: string, digest: string) => setUrl({ stmt: statementParam(schema, digest) });
  const listedStatement = stmtParam
    ? statements.data?.statements.find((s) => s.schema === stmtParam.schema && s.digest === stmtParam.digest)
    : undefined;
  // The services are matched from the statements and the ties: when either cannot come, neither can they.
  const stmtServicesState: StatementServicesState = !tracesUid
    ? 'no-traces'
    : stmtServices.data
      ? 'ready'
      : stmtServices.error || statements.error || ties.error || detail.error || (d && !hasStatements)
        ? 'failed'
        : 'loading';
  const windowDays = (toMs - fromMs) / 86_400_000;
  const windowLabel =
    windowDays >= 1 ? `window (${Math.round(windowDays)} day${Math.round(windowDays) === 1 ? '' : 's'})` : 'window';

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.container}>
        <div className={styles.header}>
          <BackButton
            label="Databases"
            onClick={() => appNavigate('databases', envFilter ? { environment: envFilter } : undefined)}
          />
          <div className={styles.headerRight}>
            <HeaderTimeControls />
          </div>
        </div>

        {row && (
          <div className={styles.titleRow}>
            <DepTypeIcon type={kindIcon(row.kind)} size={24} />
            <h2 className={styles.title} title={row.id}>
              {row.name}
            </h2>
            <Badge text={`${kindLabel(row.kind)}${row.version ? ` ${row.version}` : ''}`} color="blue" />
            <DBStatePills row={row} />
          </div>
        )}
        {row && (
          <div className={styles.meta}>
            {whereText(row) && <span>{whereText(row)}</span>}
            {row.source && <span>read from {row.source}</span>}
            {hosts.length > 0 && (
              <Tooltip content={hosts.map((h) => `${h.address}: ${h.matchedBy ?? ''}`).join(' ')}>
                <span className={styles.mono}>{[...new Set(hosts.map((h) => h.address))].join(', ')}</span>
              </Tooltip>
            )}
          </div>
        )}

        <LoadWarnings error={detail.error} hasData={!!d} incomplete={d?.incomplete} source="spanmetrics" />
        {detail.loading && !d && <LoadingPlaceholder text="Reading the server's exporter…" />}
        {d && !d.found && (
          <Alert severity="info" title="No such database server in this window">
            {d.note}
          </Alert>
        )}
        {row?.ambiguous && (
          <Alert severity="warning" title="Numbers not shown">
            {row.note}
          </Alert>
        )}

        {d?.found && row && !row.ambiguous && (
          <>
            <div className={status ? styles.statsDimmed : styles.stats} data-testid="db-stats">
              <Stat
                label="Throughput"
                value={
                  row.throughput !== undefined
                    ? `${formatPerSecond(row.throughput)} ${row.throughputUnit.replace('/s', '')}`
                    : '–'
                }
              />
              <Stat label={row.latencyLabel} value={row.latencyMs !== undefined ? formatMs(row.latencyMs) : '–'} />
              <Stat label={`${row.connectionsLabel} (peak)`} value={formatConnections(row)} />
              {headerStats(row).map((s) => (
                <Stat
                  key={s.key}
                  label={s.label}
                  value={statValue(s)}
                  hint={s.help}
                  bad={s.status === 'bad'}
                  warn={s.status === 'warn'}
                />
              ))}
            </div>

            {scene && (
              <div className={styles.charts}>
                <scene.Component model={scene} />
              </div>
            )}

            <Section title="Used by" icon="sitemap" status={status}>
              <UsersTable
                users={users}
                hosts={hosts.map((h) => h.address)}
                pending={!ties.data && !ties.error}
                onOpen={openService}
              />
            </Section>

            {hasStatements && (
              <Section title="Top statements" icon="list-ul" id="statements">
                <div ref={stmtRef} />
                <p className={styles.muted}>
                  {isPostgres ? (
                    <>
                      Every client&apos;s statements, from pg_stat_statements (the busiest the exporter reports at each
                      scrape), summed over the roles that ran them
                      {row.source === 'CloudNativePG' ? ' and the cluster’s instances' : ''}. Rows/call counts rows
                      returned or changed; Cache hit is the part of block reads served by shared buffers.
                    </>
                  ) : (
                    <>
                      Every client&apos;s statements, from performance_schema digests (the busiest the exporter
                      reports). Examined / row is rows examined per row returned; Tmp on disk counts temporary tables
                      written to disk.
                    </>
                  )}
                </p>
                {statements.loading && !statements.data && <StatementsLoading />}
                {statements.data && (
                  <TopStatements
                    data={statements.data}
                    services={byDigest}
                    servicesPending={!!tracesUid && !stmtServices.data && !stmtServices.error}
                    onOpen={(s) => openStatement(s.schema, s.digest)}
                  />
                )}
                <PageNote text={servicesNote(stmtServices.data, statements.data?.digestTextLimit, row.kind)} />
              </Section>
            )}

            {isMySQL && (
              <Section title="Tables and indexes" icon="table" defaultOpen>
                <div ref={tablesRef} />
                {tables.loading && !tables.data && <LoadingPlaceholder text="Reading table I/O…" />}
                {tables.data && <TablesSection data={tables.data} windowLabel={windowLabel} />}
              </Section>
            )}

            {d.commands && d.commands.length > 0 && (
              <Section title="Commands" icon="bolt" status={status}>
                <table className={styles.table} data-testid="db-commands">
                  <thead>
                    <tr>
                      <th>Command</th>
                      <th>Calls</th>
                      <th>Rate</th>
                      <th>Time share</th>
                      <th>Avg</th>
                      <th>p50</th>
                      <th>p99</th>
                      <th>Failed</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.commands.map((c) => (
                      <tr key={c.command}>
                        <td className={styles.mono}>{c.command}</td>
                        <td className={styles.numCell}>{formatCount(c.calls)}</td>
                        <td className={styles.numCell}>{formatPerSecond(c.rate)}</td>
                        <td className={styles.numCell}>{formatShare(c.share)}</td>
                        <td className={styles.numCell}>{formatUs(c.avgUs)}</td>
                        <td className={styles.numCell}>{c.p50Us ? formatUs(c.p50Us) : '–'}</td>
                        <td className={styles.numCell}>{c.p99Us ? formatUs(c.p99Us) : '–'}</td>
                        <td className={c.failed ? styles.errorCell : styles.numCell}>{formatCount(c.failed ?? 0)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
                <p className={styles.muted}>
                  On the instances that served as primary in the window; p50 and p99 from the exporter&apos;s latency
                  histograms (time on the server, not the network).
                </p>
              </Section>
            )}

            {d.keyspaces && d.keyspaces.length > 0 && (
              <Section title="Keyspaces" icon="key-skeleton-alt" status={status} defaultOpen={false}>
                <table className={styles.table}>
                  <thead>
                    <tr>
                      <th>Database</th>
                      <th>Keys</th>
                      <th>With a TTL</th>
                      <th>Average TTL</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.keyspaces.map((k) => (
                      <tr key={k.db}>
                        <td className={styles.mono}>{k.db}</td>
                        <td className={styles.numCell}>{formatCount(k.keys)}</td>
                        <td className={styles.numCell}>{formatCount(k.expiring)}</td>
                        <td className={styles.numCell}>{k.avgTtlSec ? formatAge(k.avgTtlSec) : '–'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </Section>
            )}

            {d.databases && d.databases.length > 0 && (
              <Section title="Databases" icon="database" status={status}>
                <table className={styles.table} data-testid="db-databases">
                  <thead>
                    <tr>
                      <th>Database</th>
                      <th>Size</th>
                      <th>Transactions</th>
                      <th>Rollbacks</th>
                      <th>Deadlocks</th>
                      <th>Cache hit</th>
                      <th>Temp files</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.databases.map((db) => (
                      <tr key={db.name}>
                        <td className={styles.mono}>{db.name}</td>
                        <td className={styles.numCell}>{formatBytes(db.sizeBytes)}</td>
                        <td className={styles.numCell}>{formatPerSecond(db.transactionsPerSec)}</td>
                        <td className={styles.numCell}>{formatCount(db.rollbacks)}</td>
                        <td className={db.deadlocks > 0 ? styles.errorCell : styles.numCell}>
                          {formatCount(db.deadlocks)}
                        </td>
                        <td className={styles.numCell}>{db.cacheHitPct ? `${db.cacheHitPct.toFixed(2)}%` : '–'}</td>
                        <td className={styles.numCell}>{db.tempBytes ? formatBytes(db.tempBytes) : '–'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </Section>
            )}

            <Section
              title={`Instances (${row.members.length})`}
              icon="layer-group"
              defaultOpen={row.members.length > 1}
            >
              <table className={styles.table}>
                <thead>
                  <tr>
                    <th>Instance</th>
                    <th>Role</th>
                    <th>Status</th>
                    <th>Last seen</th>
                  </tr>
                </thead>
                <tbody>
                  {row.members.map((m) => (
                    <tr key={m.name}>
                      <td className={styles.mono} title={m.instances.join(', ')}>
                        {m.name}
                      </td>
                      <td>{m.role ?? '–'}</td>
                      <td className={m.up ? undefined : styles.errorCell}>
                        {m.up ? 'up' : m.reporting ? 'down at the end' : 'not reporting at the end'}
                      </td>
                      <td className={styles.numCell}>
                        {m.lastSeenMs ? dateTimeFormat(m.lastSeenMs, { format: 'MMM DD HH:mm' }) : '–'}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </Section>
          </>
        )}
      </div>

      {stmtParam && id && (
        <StatementDrawer
          kind={row?.kind}
          serverId={id}
          environment={envFilter || undefined}
          schema={stmtParam.schema}
          digest={stmtParam.digest}
          listed={listedStatement}
          services={byDigest.get(`${stmtParam.schema}\u0000${stmtParam.digest}`) ?? []}
          servicesState={stmtServicesState}
          servicesWindow={
            stmtServices.data?.tieFrom && stmtServices.data.tieTo
              ? { from: stmtServices.data.tieFrom, to: stmtServices.data.tieTo }
              : undefined
          }
          tracesUid={tracesUid}
          fromMs={fromMs}
          toMs={toMs}
          from={from}
          to={to}
          onClose={() => setUrl({ stmt: null })}
        />
      )}
      {/* After the statement drawer, so a trace opened from it lies on top; Back closes the trace. */}
      <TraceDrawer
        tracesUid={tracesUid}
        logsUid={datasourceStatus(caps?.lokiByEnv, caps?.loki, envFilter)?.available !== false ? ds.logsUid : undefined}
        logsServiceLabel={labelOverrides.logsServiceNameLabel}
        clusterFilter={!ds.isLogsEnvSpecific ? envFilter || undefined : undefined}
        clusterLabel={labelOverrides.deploymentEnvLabel}
      />
    </PluginPage>
  );
}

/** The kind's own stats for the header, without what the header already shows. */
function headerStats(row: DBServerRow): ServerStat[] {
  return row.stats.filter((s) => !HEADER_KEYS.has(s.key)).slice(0, 4);
}

type UserSortField = 'service' | 'environment' | 'rate' | 'errorShare' | 'p95Ms';

/** The services tied to the server with their calls to it (span metrics). */
function UsersTable({
  users,
  hosts,
  pending,
  onOpen,
}: {
  users: DBServiceCall[];
  hosts: string[];
  pending: boolean;
  onOpen: (s: DBServiceCall) => void;
}) {
  const styles = useStyles2(getStyles);
  const { sortField, sortDir, toggleSort, comparator } = useTableSort<UserSortField>('rate', 'desc', 'users');
  const rows = users
    .map((u) => ({
      u,
      service: u.service,
      environment: u.environment ?? '',
      rate: u.rate,
      errorShare: u.calls > 0 ? u.errors / u.calls : 0,
      p95Ms: u.p95Ms ?? 0,
    }))
    .sort(comparator);
  const header = (field: UserSortField, label: string) => (
    <SortHeader field={field} label={label} sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
  );
  if (pending) {
    return <LoadingPlaceholder text="Finding the services that use this server…" />;
  }
  if (users.length === 0) {
    return (
      <p className={styles.muted}>
        No service is tied to this server with certainty. The Databases page lists the hosts the services call that no
        server is tied to, with the reason.
      </p>
    );
  }
  return (
    <>
      <table className={styles.table} data-testid="db-users">
        <thead>
          <tr>
            {header('service', 'Service')}
            {header('environment', 'Environment')}
            {header('rate', 'Calls')}
            {header('errorShare', 'Errors')}
            {header('p95Ms', 'p95')}
          </tr>
        </thead>
        <tbody>
          {rows.map(({ u }) => (
            <tr
              key={`${u.service}|${u.namespace ?? ''}|${u.environment ?? ''}`}
              className={styles.clickableRow}
              onClick={() => onOpen(u)}
            >
              <td>
                {u.service}
                {u.namespace && <span className={styles.muted}> · {u.namespace}</span>}
              </td>
              <td>{u.environment ?? '–'}</td>
              <td className={styles.numCell}>{formatPerSecond(u.rate)}</td>
              <td className={u.errors > 0 ? styles.errorCell : styles.numCell}>
                {u.calls > 0 ? `${((u.errors / u.calls) * 100).toFixed(u.errors / u.calls < 0.01 ? 2 : 1)}%` : '–'}
              </td>
              <td className={styles.numCell}>{u.p95Ms ? formatMs(u.p95Ms) : '–'}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <p className={styles.muted}>
        Their calls to {hosts.join(', ')}, from span metrics (every call). A service is listed only when its host is
        tied to this server with certainty.
      </p>
    </>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(2)};
  `,
  header: css`
    display: flex;
    align-items: center;
  `,
  headerRight: css`
    margin-left: auto;
  `,
  titleRow: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
  `,
  title: css`
    margin: 0;
    font-size: ${theme.typography.h2.fontSize};
    word-break: break-all;
  `,
  meta: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(2)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin-top: -${theme.spacing(1)};
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  stats: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(4)};
    padding: ${theme.spacing(2, 3)};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
  `,
  statsDimmed: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(4)};
    padding: ${theme.spacing(2, 3)};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
    opacity: 0.6;
  `,
  charts: css`
    min-height: 420px;
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin: ${theme.spacing(0.5, 0)};
  `,
});

export default DatabaseServer;
