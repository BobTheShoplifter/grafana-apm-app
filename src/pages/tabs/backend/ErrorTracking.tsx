import React, { useMemo, useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Alert, Badge, Button, FilterPill, useStyles2, useTheme2 } from '@grafana/ui';
import { ErrorDeploy, ErrorTrackingGroup, ErrorTrackingResponse, getServiceErrors } from '../../../api/analytics';
import { TriageAction, TriageState } from '../../../api/client';
import { CodeLocation } from '../../../components/CodeLink';
import { openTraceOnClick, traceDrawerHref } from '../../../components/TraceDrawer/traceLinks';
import { CodeVersion, anySourcePath, onlyCompiledPaths } from '../../../utils/sourceLinks';
import { useCodeVersions } from '../../../utils/useCodeVersions';
import { useFetch } from '../../../utils/useFetch';
import { SectionLoading } from '../../endpoint/Section';
import { shortVersion, timeAgo } from '../../endpoint/format';
import { GroupStatus, TriageMenu, TriagePills, TriageView, groupStatus, inView, useErrorTriage } from './ErrorTriage';

/** Groups shown before "Show all". */
export const ERROR_GROUP_ROWS = 10;

interface Props {
  namespace: string;
  service: string;
  tracesUid: string;
  fromMs: number;
  toMs: number;
}

/**
 * Error tracking on the service page, like an APM tool's: the service's errors grouped by
 * stack trace (exception type and the top in-app frames), counted over every error span in
 * the window, with when each group was first seen (up to 7 days back) and whether it is new
 * since the latest deploy. A row opens the newest example in the trace drawer.
 */
export function ErrorTracking({ namespace, service, tracesUid, fromMs, toMs }: Props) {
  const styles = useStyles2(getStyles);
  const [showAll, setShowAll] = useState(false);
  const [view, setView] = useState<TriageView>('open');
  const { data, loading, error } = useFetch<ErrorTrackingResponse>(
    () => getServiceErrors(namespace, service, fromMs, toMs, tracesUid),
    [namespace, service, fromMs, toMs, tracesUid],
    { skip: !tracesUid }
  );
  const triage = useErrorTriage(namespace, service);
  // Each group with its triage status; regressed ones first, the rest in the server's order.
  const rows = useMemo(() => {
    const all = (data?.groups ?? []).map((g) => ({
      g,
      status: groupStatus(g, data?.bucketMs ?? 0, triage.states[g.fingerprint]),
    }));
    return [...all.filter((r) => r.status === 'regressed'), ...all.filter((r) => r.status !== 'regressed')];
  }, [data, triage.states]);
  const counts = useMemo(() => {
    const c: Record<GroupStatus, number> = { open: 0, regressed: 0, resolved: 0, ignored: 0 };
    rows.forEach((r) => c[r.status]++);
    return c;
  }, [rows]);
  const visible = rows.filter((r) => inView(r.status, view));
  const shown = showAll ? visible : visible.slice(0, ERROR_GROUP_ROWS);
  const groups = shown.map((r) => r.g);
  // The commits behind the shown stacks, asked only when a frame can link at all.
  const files = groups.flatMap((g) => (g.stack ?? []).map((f) => f.file ?? ''));
  const linkable = groups.filter((g) => anySourcePath((g.stack ?? []).map((f) => f.file ?? '')));
  const code = useCodeVersions(
    namespace,
    service,
    linkable.map((g) => g.stackVersion),
    { enabled: linkable.length > 0, fromMs, toMs, tracesUid }
  );

  if (!data) {
    return (
      <>
        <SectionLoading loading={loading} text="Counting every error in the window…" />
        {error && <p className={styles.empty}>Could not load errors: {error}</p>}
      </>
    );
  }
  if (data.mode === 'unavailable') {
    return <p className={styles.empty}>{data.note || 'Tempo did not answer.'}</p>;
  }
  const groupCount = data.groupCount ?? data.groups.length;
  return (
    <>
      {error && (
        <Alert severity="error" title="Could not load the errors">
          {error} The list below is from the previous load.
        </Alert>
      )}
      {data.incomplete && data.incomplete.length > 0 && (
        <Alert severity="warning" title="Some details are missing">
          Tempo did not answer in time for: {data.incomplete.join(', ')}. Reload to try again.
        </Alert>
      )}
      <p className={styles.summary}>
        {Math.round(data.errors).toLocaleString()} {data.errors === 1 ? 'error' : 'errors'} in {groupCount}{' '}
        {groupCount === 1 ? 'group' : 'groups'}
        {groupCount > data.groups.length && ` (the ${data.groups.length} largest listed)`}
        <DeployNote deploy={data.deploy} newGroups={data.groups.filter((g) => g.new).length} />
      </p>
      {triage.available && rows.length > 0 && (
        <div className={styles.views} role="group" aria-label="Error groups by state">
          <FilterPill
            label={`Open (${counts.open + counts.regressed})`}
            selected={view === 'open'}
            onClick={() => setView('open')}
          />
          <FilterPill
            label={`Resolved (${counts.resolved})`}
            selected={view === 'resolved'}
            onClick={() => setView('resolved')}
          />
          <FilterPill
            label={`Ignored (${counts.ignored})`}
            selected={view === 'ignored'}
            onClick={() => setView('ignored')}
          />
          <FilterPill label={`All (${rows.length})`} selected={view === 'all'} onClick={() => setView('all')} />
          {counts.regressed > 0 && (
            <span className={styles.regressedNote}>
              {counts.regressed} resolved {counts.regressed === 1 ? 'group is' : 'groups are'} back
            </span>
          )}
        </div>
      )}
      {triage.failure && (
        <Alert severity="error" title="The change was not saved">
          {triage.failure}
        </Alert>
      )}
      {groups.length === 0 ? (
        <p className={styles.empty}>
          {rows.length === 0 ? 'No errors in the window.' : 'No error groups in this view.'}
        </p>
      ) : (
        <table className={styles.table} aria-label="Error groups">
          <thead>
            <tr>
              <th>Error</th>
              <th>Endpoints</th>
              <th className={styles.num}>Count</th>
              <th>Trend</th>
              <th>Last seen</th>
              <th>First seen</th>
              {triage.available && <th aria-label="Actions" />}
            </tr>
          </thead>
          <tbody>
            {shown.map(({ g, status }) => (
              <ErrorRow
                key={g.fingerprint}
                group={g}
                deploy={data.deploy}
                code={g.stackVersion ? code.get(g.stackVersion) : undefined}
                triage={
                  triage.available ? { status, state: triage.states[g.fingerprint], onAction: triage.act } : undefined
                }
              />
            ))}
          </tbody>
        </table>
      )}
      {visible.length > ERROR_GROUP_ROWS && (
        <Button size="sm" variant="secondary" fill="text" onClick={() => setShowAll(!showAll)}>
          {showAll ? 'Show fewer' : `Show all ${visible.length} groups`}
        </Button>
      )}
      <p className={styles.footnote}>
        Every error in the window is counted, grouped by exception type and the top frames of its stack trace.
        Endpoints, messages and traces come from the newest errors. First seen looks back to{' '}
        {dateTimeFormat(data.lookbackFrom)}.
        {onlyCompiledPaths(files) && (
          <>
            {' '}
            The stack frames point at compiled JavaScript (dist/), so they cannot open the source: run Node with
            --enable-source-maps and ship the source maps in the image.
          </>
        )}
      </p>
    </>
  );
}

function DeployNote({ deploy, newGroups }: { deploy?: ErrorDeploy; newGroups: number }) {
  if (!deploy) {
    return null;
  }
  if (!deploy.at) {
    return <> · latest version {shortVersion(deploy.version)}, no deploy in the last day</>;
  }
  return (
    <>
      {' '}
      · latest version {shortVersion(deploy.version)} started serving{' '}
      <span title={dateTimeFormat(deploy.at)}>{timeAgo(deploy.at)}</span>
      {newGroups > 0 && `, ${newGroups} new ${newGroups === 1 ? 'group' : 'groups'} since`}
    </>
  );
}

interface RowTriage {
  status: GroupStatus;
  state?: TriageState;
  onAction: (fingerprint: string, action: TriageAction) => void;
}

function ErrorRow({
  group: g,
  deploy,
  code,
  triage,
}: {
  group: ErrorTrackingGroup;
  deploy?: ErrorDeploy;
  code?: CodeVersion;
  triage?: RowTriage;
}) {
  const styles = useStyles2(getStyles);
  const traceId = g.traceId ?? '';
  const open = traceId ? openTraceOnClick(traceId, g.spanId) : undefined;
  const endpoints = g.endpoints ?? [];
  return (
    <tr className={open ? styles.clickable : undefined} onClick={open}>
      <td className={styles.errorCell}>
        <div className={styles.title}>
          {traceId ? (
            <a
              href={traceDrawerHref(traceId, g.spanId)}
              className={styles.titleLink}
              onClick={(e) => {
                e.stopPropagation();
                open?.(e);
              }}
            >
              {g.type}
            </a>
          ) : (
            g.type
          )}
          {g.new && deploy && (
            <Badge
              text={`New in ${shortVersion(deploy.version)}`}
              color="orange"
              tooltip={`First seen after ${shortVersion(deploy.version)} started serving`}
            />
          )}
          {triage && <TriagePills status={triage.status} state={triage.state} />}
        </div>
        {g.message && (
          <div className={styles.message} title={g.message}>
            {g.message}
          </div>
        )}
        <WhereLine group={g} code={code} />
      </td>
      <td className={styles.endpoints}>
        {endpoints.length === 0 ? (
          <span className={styles.muted}>-</span>
        ) : (
          <>
            <span className={styles.mono} title={endpoints.join('\n')}>
              {endpoints[0]}
            </span>
            {endpoints.length > 1 && <span className={styles.muted}> +{endpoints.length - 1}</span>}
            {g.statusCode && <Badge text={g.statusCode} color={g.statusCode.startsWith('5') ? 'red' : 'blue'} />}
          </>
        )}
      </td>
      <td className={styles.num}>{Math.round(g.count).toLocaleString()}</td>
      <td>
        <Bars buckets={g.buckets} />
      </td>
      <td title={dateTimeFormat(g.lastSeen)}>{timeAgo(g.lastSeen)}</td>
      <td title={dateTimeFormat(g.firstSeen)}>
        {g.firstSeenBeyond ? `${timeAgo(g.firstSeen)} or earlier` : timeAgo(g.firstSeen)}
      </td>
      {triage && (
        <td className={styles.actions}>
          <TriageMenu
            group={g}
            status={triage.status}
            state={triage.state}
            version={deploy?.version}
            onAction={triage.onAction}
          />
        </td>
      )}
    </tr>
  );
}

/**
 * Where the error happened. For an exception with its stack: the group's frames, innermost
 * first, each location opening the file and line at the commit the version ran.
 */
function WhereLine({ group: g, code }: { group: ErrorTrackingGroup; code?: CodeVersion }) {
  const styles = useStyles2(getStyles);
  const stack = g.kind === 'exception' ? (g.stack ?? []) : [];
  if (stack.length === 0) {
    return (
      <div className={styles.where} title={whereText(g)}>
        {whereText(g)}
      </div>
    );
  }
  return (
    <div className={styles.where} title={(g.frames ?? []).join('\n')}>
      at{' '}
      {stack.map((f, i) => (
        <React.Fragment key={i}>
          {i > 0 && <span className={styles.muted}> ← </span>}
          {f.function}
          {f.file && (
            <>
              {f.function ? ' (' : ''}
              <CodeLocation file={f.file} line={f.line} code={code} />
              {f.function ? ')' : ''}
            </>
          )}
        </React.Fragment>
      ))}
    </div>
  );
}

/** Where the error happened: the top stack frame, or the failed request or call. */
export function whereText(g: ErrorTrackingGroup): string {
  if (g.kind === 'exception') {
    return g.frames && g.frames.length > 0 ? `at ${g.frames[0]}` : `in ${g.where}`;
  }
  const what = g.spanKind === 'server' || g.spanKind === 'consumer' ? 'Request' : 'Call';
  return g.peer ? `${what} ${g.where} to ${g.peer}` : `${what} ${g.where}`;
}

function Bars({ buckets }: { buckets: number[] }) {
  const theme = useTheme2();
  const w = 120;
  const h = 24;
  const max = Math.max(1, ...buckets);
  const bw = w / Math.max(1, buckets.length);
  return (
    <svg width={w} height={h} role="img" aria-label="Errors over the window">
      {buckets.map((v, i) => (
        <rect
          key={i}
          x={i * bw}
          y={h - (v / max) * h}
          width={Math.max(1, bw - 1)}
          height={(v / max) * h}
          fill={theme.colors.error.main}
        />
      ))}
    </svg>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  views: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5)};
    margin-bottom: ${theme.spacing(1)};
  `,
  regressedNote: css`
    margin-left: ${theme.spacing(1)};
    color: ${theme.colors.error.text};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  actions: css`
    width: 40px;
    text-align: right;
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
  clickable: css`
    cursor: pointer;
    &:hover {
      background: ${theme.colors.action.hover};
    }
  `,
  errorCell: css`
    max-width: 520px;
  `,
  title: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  titleLink: css`
    color: ${theme.colors.text.primary};
    &:hover {
      color: ${theme.colors.text.link};
    }
  `,
  message: css`
    color: ${theme.colors.text.secondary};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  where: css`
    color: ${theme.colors.text.secondary};
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.pxToRem(11)};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  endpoints: css`
    max-width: 280px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    > span + span,
    > div {
      margin-left: ${theme.spacing(0.5)};
    }
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  num: css`
    text-align: right !important;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  summary: css`
    margin: ${theme.spacing(0, 0, 1)};
    color: ${theme.colors.text.secondary};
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
