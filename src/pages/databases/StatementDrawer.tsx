import React from 'react';
import { css, cx } from '@emotion/css';
import { scrollWideTables } from '../../components/ScrollWideTables';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Alert, Badge, Drawer, LoadingPlaceholder, Spinner, TextLink, useStyles2 } from '@grafana/ui';
import { openTraceOnClick, traceDrawerHref } from '../../components/TraceDrawer/traceLinks';
import { fetchStatementTraces, StatementTrace } from './statementTraces';
import {
  DBStatementDetailResponse,
  DBStatementRow,
  DBStatementService,
  getDatabaseStatement,
} from '../../api/databases';
import { useFetch } from '../../utils/useFetch';
import { getTableStyles } from '../../components/SortableTable';
import { formatMs } from '../endpoint/format';
import { useStableScene } from '../endpoint/useStableScene';
import { formatCount } from '../queues/queueModel';
import { queryTracesUrl } from '../tabs/database/queryLinks';
import { buildDbScene, DbSceneInput, sceneKey, updateDbScene } from './dbScene';
import { flagColor, formatShare } from './dbModel';

/**
 * One statement of a server (a MySQL digest or a Postgres queryid): its full text, its numbers
 * over the window, the charts of its calls, time and rows per call, and the services that run it
 * (where the match is unambiguous), each with its latest runs: a run opens its trace in the
 * drawer on the statement's span, and Explore has them all.
 */
export function StatementDrawer({
  kind,
  serverId,
  environment,
  schema,
  digest,
  listed,
  services,
  servicesState,
  servicesWindow,
  tracesUid,
  fromMs,
  toMs,
  from,
  to,
  onClose,
}: {
  /** The server's database: mysql or postgres. */
  kind?: string;
  serverId: string;
  /** The page's environment: it picks the metrics datasource the statement is read from. */
  environment?: string;
  schema: string;
  digest: string;
  /** The row from the Top statements table, shown until the drawer's own answer comes. */
  listed?: DBStatementRow;
  services: DBStatementService[];
  /** Whether the services were matched yet: an empty list means "none" only once they are. */
  servicesState: StatementServicesState;
  /** The hour (unix ms) the services were read over. */
  servicesWindow?: { from: number; to: number };
  tracesUid: string;
  fromMs: number;
  toMs: number;
  from: string;
  to: string;
  onClose: () => void;
}) {
  const styles = useStyles2(getStyles);
  const detail = useFetch<DBStatementDetailResponse>(
    () => getDatabaseStatement(serverId, schema, digest, fromMs, toMs, environment),
    [serverId, schema, digest, fromMs, toMs, environment]
  );
  const d = detail.data;
  const s = d?.statement ?? listed;
  const input: DbSceneInput | undefined =
    d && d.timeline.panels.length > 0 ? { timeline: d.timeline, from, to, loading: detail.stale } : undefined;
  const scene = useStableScene(
    d ? `${serverId}|${digest}|${sceneKey(d.timeline)}` : null,
    input,
    buildDbScene,
    updateDbScene
  );
  const pg = kind === 'postgres' || s?.dbSystem === 'postgresql';
  const tracesFrom = servicesWindow?.from ?? fromMs;
  const tracesTo = servicesWindow?.to ?? toMs;

  return (
    <Drawer
      title="Statement"
      subtitle={
        pg
          ? `${schema ? `Database ${schema} · ` : ''}queryid ${digest}`
          : schema
            ? `Schema ${schema} · digest ${digest.slice(0, 12)}`
            : digest
      }
      onClose={onClose}
      size="lg"
    >
      <div className={cx(styles.container, scrollWideTables)}>
        {s && (
          <pre className={styles.sql}>
            {s.statement}
            {s.truncated ? '…' : ''}
          </pre>
        )}
        {s?.truncated && (
          <p className={styles.muted}>
            The exporter cut this text; the {pg ? 'numbers cover' : 'digest itself covers'} the whole statement.
          </p>
        )}
        {detail.error && !d && (
          <Alert severity="error" title="Could not load the statement">
            {detail.error}
          </Alert>
        )}
        {d && !d.found && (
          <Alert severity="info" title="Not in this window">
            {d.note}
          </Alert>
        )}
        {s && (
          <>
            <div className={styles.flags}>
              {(s.flags ?? []).map((f) => (
                <Badge key={f.kind} text={f.text} color={flagColor(f.kind)} />
              ))}
            </div>
            {pg ? (
              <dl className={styles.stats}>
                <StatItem label="Share of statement time" value={formatShare(s.timeShare || listed?.timeShare || 0)} />
                <StatItem label="Calls" value={formatCount(s.calls)} />
                <StatItem label="Avg time" value={formatMs(s.avgLatencyMs)} />
                <StatItem label="Rows / call" value={s.rowsPerCall !== undefined ? formatCount(s.rowsPerCall) : '–'} />
                {s.roles && s.roles.length > 0 && <StatItem label="Run by" value={s.roles.join(', ')} />}
                {s.cacheHitShare !== undefined && (
                  <StatItem label="Shared-buffer hits" value={formatShare(s.cacheHitShare)} />
                )}
                {s.blocksReadPerCall !== undefined && (
                  <StatItem label="Blocks read / call" value={formatCount(s.blocksReadPerCall)} />
                )}
                {(s.ioTimeMsPerCall ?? 0) > 0 && (
                  <StatItem label="Block I/O / call" value={formatMs(s.ioTimeMsPerCall!)} />
                )}
              </dl>
            ) : (
              <dl className={styles.stats}>
                <StatItem label="Share of statement time" value={formatShare(s.timeShare || listed?.timeShare || 0)} />
                <StatItem label="Calls" value={formatCount(s.calls)} />
                <StatItem label="Avg time" value={formatMs(s.avgLatencyMs)} />
                <StatItem label="Rows examined / call" value={formatCount(s.rowsExaminedPerCall)} />
                <StatItem label="Rows sent / call" value={formatCount(s.rowsSentPerCall)} />
                <StatItem
                  label="Examined per row returned"
                  value={s.rowsExaminedPerReturned > 0 ? formatCount(s.rowsExaminedPerReturned) : '–'}
                />
                <StatItem label="Scans without an index" value={formatShare(s.noIndexShare)} />
                <StatItem
                  label="Temp tables on disk"
                  value={`${formatCount(s.tmpDiskTables)} of ${formatCount(s.tmpTables)}`}
                />
                <StatItem label="Lock time / call" value={formatMs(s.lockTimeMsPerCall)} />
                <StatItem label="Errors" value={formatCount(s.errors)} />
              </dl>
            )}
          </>
        )}
        {detail.loading && !d && <LoadingPlaceholder text="Reading the statement over the window…" />}
        {scene && (
          <div className={styles.charts}>
            <scene.Component model={scene} />
          </div>
        )}
        <h4 className={styles.heading}>Services that run it</h4>
        {services.length === 0 ? (
          <NoServices state={servicesState} />
        ) : (
          <>
            <table className={styles.table}>
              <thead>
                <tr>
                  <th>Service</th>
                  <th>Calls (traces)</th>
                  <th>Traces</th>
                </tr>
              </thead>
              <tbody>
                {services.map((u) => (
                  <React.Fragment key={`${u.service}|${u.namespace ?? ''}`}>
                    <tr>
                      <td>
                        {u.service}
                        {u.namespace && <span className={styles.muted}> · {u.namespace}</span>}
                      </td>
                      <td className={styles.numCell}>{formatCount(u.calls)}</td>
                      <td className={styles.numCell}>
                        {u.traceQL && tracesUid ? (
                          <TextLink href={queryTracesUrl(tracesUid, u.traceQL, tracesFrom, tracesTo)} external={false}>
                            All in Explore
                          </TextLink>
                        ) : (
                          '–'
                        )}
                      </td>
                    </tr>
                    {u.traceQL && tracesUid && (
                      <tr className={styles.tracesRow}>
                        <td colSpan={3}>
                          <RecentRuns tracesUid={tracesUid} traceQL={u.traceQL} fromMs={tracesFrom} toMs={tracesTo} />
                        </td>
                      </tr>
                    )}
                  </React.Fragment>
                ))}
              </tbody>
            </table>
            {servicesWindow && (
              <p className={styles.muted}>
                Calls and traces from {dateTimeFormat(servicesWindow.from, { format: 'MMM DD HH:mm' })} to{' '}
                {dateTimeFormat(servicesWindow.to, { format: 'HH:mm' })}, the hour the ties are read over.
              </p>
            )}
          </>
        )}
      </div>
    </Drawer>
  );
}

export type StatementServicesState = 'loading' | 'no-traces' | 'failed' | 'ready';

/** Why no service is listed: not matched yet, no traces to match from, or none fits. */
function NoServices({ state }: { state: StatementServicesState }) {
  const styles = useStyles2(getStyles);
  switch (state) {
    case 'loading':
      return (
        <p className={styles.muted}>
          <Spinner inline size="xs" /> Matching the services that run it from their traces…
        </p>
      );
    case 'no-traces':
      return (
        <p className={styles.muted}>
          No traces datasource: the services that run a statement are matched from their traces.
        </p>
      );
    case 'failed':
      return <p className={styles.muted}>Could not match the services that run it: their traces did not load.</p>;
    default:
      return (
        <p className={styles.muted}>
          No service is matched to this statement with certainty: none of the tied services&apos; statements fits it, or
          it fits more than one of theirs. A monitoring query from an exporter has no service.
        </p>
      );
  }
}

/** A service's latest runs of the statement; each opens its trace in the drawer on the statement's span. */
function RecentRuns({
  tracesUid,
  traceQL,
  fromMs,
  toMs,
}: {
  tracesUid: string;
  traceQL: string;
  fromMs: number;
  toMs: number;
}) {
  const styles = useStyles2(getStyles);
  const runs = useFetch<StatementTrace[]>(
    () => fetchStatementTraces(tracesUid, traceQL, fromMs, toMs),
    [tracesUid, traceQL, fromMs, toMs]
  );
  if (runs.loading && !runs.data) {
    return <Spinner inline size="xs" />;
  }
  if (runs.error && !runs.data) {
    return <span className={styles.muted}>Could not search its traces.</span>;
  }
  if (!runs.data?.length) {
    return <span className={styles.muted}>No trace of it in the window.</span>;
  }
  return (
    <ul className={styles.runs} aria-label="Recent runs">
      {runs.data.map((r) => (
        <li key={r.traceId}>
          <a href={traceDrawerHref(r.traceId, r.spanId)} onClick={openTraceOnClick(r.traceId, r.spanId)}>
            <span className={styles.runTime}>{dateTimeFormat(r.startMs, { format: 'HH:mm:ss' })}</span>
            <span className={styles.runRoot}>{r.root || r.traceId.slice(0, 12)}</span>
            <span className={styles.runDur}>{formatMs(r.durationMs)}</span>
            {r.error && <Badge text="error" color="red" />}
          </a>
        </li>
      ))}
    </ul>
  );
}

function StatItem({ label, value }: { label: string; value: string }) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.stat}>
      <dt>{label}</dt>
      <dd>{value}</dd>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  tracesRow: css`
    td {
      padding-top: 0;
      border-top: none;
    }
  `,
  runs: css`
    list-style: none;
    margin: 0 0 ${theme.spacing(0.5)} ${theme.spacing(1)};
    padding: 0;
    font-size: ${theme.typography.bodySmall.fontSize};
    a {
      display: flex;
      align-items: center;
      gap: ${theme.spacing(1)};
      padding: ${theme.spacing(0.25, 0.5)};
      border-radius: ${theme.shape.radius.default};
      color: ${theme.colors.text.primary};
      &:hover {
        background: ${theme.colors.action.hover};
      }
    }
  `,
  runTime: css`
    color: ${theme.colors.text.secondary};
    font-variant-numeric: tabular-nums;
  `,
  runRoot: css`
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    color: ${theme.colors.text.link};
  `,
  runDur: css`
    font-variant-numeric: tabular-nums;
  `,
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1.5)};
  `,
  sql: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    white-space: pre-wrap;
    word-break: break-word;
    margin: 0;
    padding: ${theme.spacing(1, 1.5)};
    background: ${theme.colors.background.secondary};
    border-radius: ${theme.shape.radius.default};
  `,
  flags: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5)};
  `,
  stats: css`
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
    gap: ${theme.spacing(1, 1.5)};
    margin: 0;
  `,
  stat: css`
    display: flex;
    flex-direction: column;
    gap: 2px;
    dt {
      font-size: ${theme.typography.bodySmall.fontSize};
      color: ${theme.colors.text.secondary};
    }
    dd {
      margin: 0;
      font-variant-numeric: tabular-nums;
    }
  `,
  charts: css`
    min-height: 220px;
  `,
  heading: css`
    margin: ${theme.spacing(1, 0, 0)};
    font-size: ${theme.typography.h5.fontSize};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
});
