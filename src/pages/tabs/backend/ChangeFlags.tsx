import React from 'react';
import { css, cx } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Icon, IconName, useStyles2 } from '@grafana/ui';
import { EndpointKind } from '../../../api/client';
import { ChangeFlag, ServiceChangesResponse, getServiceChanges } from '../../../api/changes';
import { useFetch } from '../../../utils/useFetch';
import { timeAgo } from '../../endpoint/format';
import { Dimmed, SectionStatus, StatusLabel, useFetchStatus } from '../../endpoint/Section';
import { deployName, deployTime, scrollToBackendSection } from './changeLinks';

interface Props {
  service: string;
  namespace: string;
  environment?: string;
  fromMs: number;
  toMs: number;
  /** Without it the flags come from span metrics alone: no deploys, no new error types. */
  tracesUid?: string;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
  /** Opens the deployment comparison on a version. */
  onCompare: (version: string) => void;
}

/**
 * What changed, at the top of the Backend tab: a row of findings such as "p95 is 3.1× last
 * week" or "Errors up since 1.42.0", each opening what shows it. Computed by the backend from
 * every request (span metrics) against the same hours last week and the hour before the latest
 * deploy; a quiet service shows nothing.
 */
export function ChangeFlags({
  service,
  namespace,
  environment,
  fromMs,
  toMs,
  tracesUid,
  onOpenEndpoint,
  onCompare,
}: Props) {
  const changes = useFetch<ServiceChangesResponse>(
    () => getServiceChanges(namespace, service, fromMs, toMs, tracesUid || undefined, environment || undefined),
    [namespace, service, fromMs, toMs, tracesUid, environment]
  );
  const status = useFetchStatus(changes);
  return (
    <ChangeFlagsView
      data={changes.data}
      loading={changes.loading}
      error={changes.error}
      status={status}
      onOpenEndpoint={onOpenEndpoint}
      onCompare={onCompare}
    />
  );
}

export function ChangeFlagsView({
  data,
  loading,
  error,
  status,
  onOpenEndpoint,
  onCompare,
}: {
  data: ServiceChangesResponse | null;
  loading: boolean;
  error: string | null;
  /** Set while the flags are a previous window's (useFetchStatus): dimmed, and said. */
  status?: SectionStatus;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
  onCompare: (version: string) => void;
}) {
  const styles = useStyles2(getStyles);
  if (!data) {
    if (loading) {
      return <div className={styles.note}>Looking for changes…</div>;
    }
    return error ? <div className={styles.note}>Could not check for changes: {error}</div> : null;
  }
  if (data.quiet) {
    return null;
  }
  const deploy = data.deploy;
  const calm = calmText(data);
  const missing = data.incomplete ?? [];
  const notes = changeNotes(data);
  if (data.flags.length === 0 && !calm && missing.length === 0 && notes.length === 0) {
    return null;
  }
  const bar = (
    <div className={styles.bar} aria-label="What changed">
      {data.flags.length > 0 ? (
        data.flags.map((f, i) => {
          const action = flagAction(f, onOpenEndpoint, onCompare);
          return (
            <button
              key={`${f.kind}|${f.scope}|${f.endpoint ?? ''}|${f.errorType ?? ''}|${i}`}
              type="button"
              className={cx(styles.flag, styles[f.severity])}
              onClick={action.run}
              title={`${f.detail}. ${action.hint}.`}
            >
              <Icon name={flagIcon(f)} className={styles.icon} />
              <span className={styles.flagText}>
                <span className={styles.title}>{flagTitle(f)}</span>
                <span className={styles.detail}>{f.detail}</span>
              </span>
            </button>
          );
        })
      ) : calm ? (
        <span className={styles.calm}>
          <Icon name="check-circle" className={styles.calmIcon} />
          {calm}
        </span>
      ) : null}
      {deploy?.version && (
        <button
          type="button"
          className={styles.deploy}
          onClick={() => onCompare(deploy.version!)}
          title="Compare before and after this deploy"
        >
          <Icon name="code-branch" />
          Deployed {deployName(deploy)} {timeAgo(deploy.at)} · Compare
        </button>
      )}
      {missing.length > 0 && <span className={styles.note}>Could not check: {missing.join(', ')}.</span>}
      {notes.map((n) => (
        <span key={n} className={styles.note}>
          {n}
        </span>
      ))}
    </div>
  );
  if (!status) {
    return bar;
  }
  return (
    <div aria-busy={status === 'updating'}>
      <StatusLabel status={status} />
      <Dimmed when={status}>{bar}</Dimmed>
    </div>
  );
}

/**
 * The line for a window without flags, naming what it was compared with: "No unusual changes vs
 * last week or since 1.42.0.", or "No new error types." when that was the only check. Null when
 * nothing was compared (the notes say why). Pure, for tests.
 */
export function calmText(data: ServiceChangesResponse): string | null {
  const compared = [
    data.lastWeekChecked ? 'vs last week' : '',
    data.deployChecked && data.deploy ? `since ${deployName(data.deploy)}` : '',
  ].filter(Boolean);
  if (compared.length > 0) {
    return `No unusual changes ${compared.join(' or ')}.`;
  }
  return data.errorTypesChecked ? 'No new error types.' : null;
}

/** What the window could not be compared with, and why. Pure, for tests. */
export function changeNotes(data: ServiceChangesResponse): string[] {
  const out: string[] = [];
  if (data.lastWeekPartial) {
    const pct = Math.round((data.lastWeekCoverage ?? 0) * 100);
    out.push(
      pct > 0
        ? `Not compared with last week: span metrics cover only ${pct}% of those hours.`
        : 'Not compared with last week: span metrics have no data for those hours.'
    );
  }
  if (data.errorTypesChecked && data.errorTypesWindow) {
    out.push(`New error types checked over ${data.errorTypesWindow} (they need the traces before).`);
  }
  return out;
}

/** The flag's title, with the deploy's time when it is relative to one. */
export function flagTitle(f: ChangeFlag): string {
  return f.baseline === 'deploy' && f.deployedAt ? `${f.title} (deployed ${deployTime(f.deployedAt)})` : f.title;
}

function flagIcon(f: ChangeFlag): IconName {
  switch (f.kind) {
    case 'latency':
      return 'clock-nine';
    case 'errors':
      return 'exclamation-triangle';
    case 'traffic':
      return f.current < f.previous ? 'arrow-down' : 'arrow-up';
    default:
      return 'bug';
  }
}

/** Where a flag leads: the endpoint, the deploy's comparison, or the section that shows it. */
export function flagAction(
  f: ChangeFlag,
  onOpenEndpoint: ((spanName: string, kind: EndpointKind) => void) | undefined,
  onCompare: (version: string) => void
): { run: () => void; hint: string } {
  if (f.scope === 'endpoint' && f.endpoint && onOpenEndpoint) {
    const endpoint = f.endpoint;
    return {
      run: () => onOpenEndpoint(endpoint, f.endpointKind === 'consumer' ? 'consumer' : 'server'),
      hint: 'Open the endpoint',
    };
  }
  if (f.baseline === 'deploy' && f.version) {
    const version = f.version;
    return { run: () => onCompare(version), hint: 'Compare before and after the deploy' };
  }
  if (f.kind === 'new_error') {
    return { run: () => scrollToBackendSection('errors'), hint: 'Show the errors' };
  }
  if (f.scope === 'endpoint') {
    return { run: () => scrollToBackendSection('endpoints'), hint: 'Show the endpoints' };
  }
  if (f.baseline === 'deploy') {
    return { run: () => scrollToBackendSection('deployments'), hint: 'Show the deployments' };
  }
  return { run: () => scrollToBackendSection('summary'), hint: 'Show the charts' };
}

const getStyles = (theme: GrafanaTheme2) => {
  const flagBase = css`
    display: flex;
    align-items: flex-start;
    gap: ${theme.spacing(1)};
    max-width: 440px;
    padding: ${theme.spacing(0.75, 1.25)};
    border: 1px solid ${theme.colors.border.weak};
    border-left-width: 3px;
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
    color: ${theme.colors.text.primary};
    text-align: left;
    cursor: pointer;
    &:hover {
      background: ${theme.colors.action.hover};
    }
    &:focus-visible {
      outline: 2px solid ${theme.colors.primary.main};
      outline-offset: 1px;
    }
  `;
  return {
    bar: css`
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: ${theme.spacing(1)};
    `,
    flag: flagBase,
    critical: css`
      border-left-color: ${theme.colors.error.main};
      svg {
        color: ${theme.colors.error.text};
      }
    `,
    warning: css`
      border-left-color: ${theme.colors.warning.main};
      svg {
        color: ${theme.colors.warning.text};
      }
    `,
    info: css`
      border-left-color: ${theme.colors.info.main};
      svg {
        color: ${theme.colors.info.text};
      }
    `,
    icon: css`
      flex-shrink: 0;
      margin-top: 2px;
    `,
    flagText: css`
      display: flex;
      flex-direction: column;
      min-width: 0;
    `,
    title: css`
      font-weight: ${theme.typography.fontWeightMedium};
      font-variant-numeric: tabular-nums;
    `,
    detail: css`
      color: ${theme.colors.text.secondary};
      font-size: ${theme.typography.bodySmall.fontSize};
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    `,
    calm: css`
      display: inline-flex;
      align-items: center;
      gap: ${theme.spacing(0.75)};
      color: ${theme.colors.text.secondary};
    `,
    calmIcon: css`
      color: ${theme.colors.success.text};
    `,
    deploy: css`
      display: inline-flex;
      align-items: center;
      gap: ${theme.spacing(0.5)};
      padding: ${theme.spacing(0.5, 1)};
      border: none;
      background: none;
      color: ${theme.colors.text.link};
      font-size: ${theme.typography.bodySmall.fontSize};
      cursor: pointer;
      &:hover {
        text-decoration: underline;
      }
    `,
    note: css`
      color: ${theme.colors.text.secondary};
      font-size: ${theme.typography.bodySmall.fontSize};
    `,
  };
};
