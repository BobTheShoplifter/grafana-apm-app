import React, { useMemo, useState } from 'react';
import { css, cx } from '@emotion/css';
import { dateTimeFormat, GrafanaTheme2 } from '@grafana/data';
import { Alert, Badge, FilterPill, Icon, Input, LoadingPlaceholder, TextLink, useStyles2 } from '@grafana/ui';
import {
  getServiceSecurity,
  isUrgentPriority,
  LoadedPackages,
  RuntimeEvent,
  RuntimeSecurity,
  SecurityCVE,
  SecurityImage,
  ServiceSecurityResponse,
} from '../../api/security';
import { getTableStyles } from '../../components/SortableTable';
import { SectionStatus, StatusLabel } from '../endpoint/Section';
import { useFetch } from '../../utils/useFetch';
import { useTimeRange } from '../../utils/timeRange';
import {
  MitreTags,
  PriorityBadge,
  SecurityTrend,
  SeverityBadge,
  SeverityCountCells,
  Stat,
} from '../security/SecurityParts';

interface SecurityTabProps {
  service: string;
  namespace: string;
  environment?: string;
}

/** CVE rows shown before "Show all". */
const CVE_PAGE = 50;
/** Events shown before "Show all". */
const EVENT_PAGE = 20;

/**
 * Security: the vulnerabilities in the images the service runs (Trivy Operator) and the runtime
 * threats Falco saw in its container. Each part shows only when its source exists.
 */
export function SecurityTab({ service, namespace, environment }: SecurityTabProps) {
  const styles = useStyles2(getStyles);
  const { fromMs, toMs } = useTimeRange();
  const { data, loading, error, stale } = useFetch<ServiceSecurityResponse>(
    () => getServiceSecurity(namespace, service, fromMs, toMs, environment),
    [namespace, service, fromMs, toMs, environment]
  );

  if (!namespace) {
    return (
      <Alert severity="info" title="No namespace">
        Images, scans and runtime events are found through the service&apos;s Kubernetes namespace, and this service has
        none.
      </Alert>
    );
  }
  if (loading && !data) {
    return <LoadingPlaceholder text="Reading the image scans and runtime events…" />;
  }
  if (error && !data) {
    return (
      <Alert severity="error" title="Could not load the security data">
        {error}
      </Alert>
    );
  }
  if (!data) {
    return null;
  }
  const missing = data.incomplete ?? [];
  // A new time range keeps the previous answer on screen, dimmed, until the new one arrives.
  const status: SectionStatus = stale || loading ? 'updating' : error ? 'outdated' : undefined;
  return (
    <div className={cx(styles.container, status === 'updating' && styles.dimmed)} data-testid="security-tab">
      {status && (
        <div className={styles.statusRow}>
          <StatusLabel status={status} />
        </div>
      )}
      {missing.length > 0 && (
        <Alert severity="warning" title="Some parts are missing">
          No answer for: {missing.join(', ')}. Those parts are missing here, not empty. Reload to try again.
        </Alert>
      )}
      {data.sources.vulnerabilities && <Vulnerabilities data={data} service={service} namespace={namespace} />}
      {data.sources.runtimeEvents && <RuntimeThreats runtime={data.runtime} />}
    </div>
  );
}

function Vulnerabilities({
  data,
  service,
  namespace,
}: {
  data: ServiceSecurityResponse;
  service: string;
  namespace: string;
}) {
  const styles = useStyles2(getStyles);
  const current = data.current;
  if (data.images.length === 0) {
    return (
      <section className={styles.section}>
        <SectionHeader title="Vulnerabilities" subtitle="From Trivy Operator's scans of the images the service runs" />
        <p className={styles.muted}>
          No pods with a container named <code>{service}</code> ran in <code>{namespace}</code> in this window, so there
          is no image to look up.
        </p>
      </section>
    );
  }
  return (
    <section className={styles.section} data-testid="security-vulnerabilities">
      <SectionHeader title="Vulnerabilities" subtitle="From Trivy Operator's scans of the images the service runs" />
      {current ? (
        <div className={styles.summary}>
          <div className={styles.imageBox}>
            <span className={styles.imageLabel}>Running now</span>
            <span className={styles.imageName} title={`${current.image}\n${current.digest}`}>
              {current.image}
            </span>
            <span className={styles.muted}>
              {current.pods ?? 0} pod{current.pods === 1 ? '' : 's'}
            </span>
          </div>
          {current.scanned ? (
            <>
              <Stat
                label="Critical"
                value={current.counts.critical}
                color={current.counts.critical > 0 ? 'red' : undefined}
              />
              <Stat label="High" value={current.counts.high} color={current.counts.high > 0 ? 'orange' : undefined} />
              <Stat label="Medium" value={current.counts.medium} />
              <Stat label="Low" value={current.counts.low} />
              {current.fixable !== undefined && (
                <Stat
                  label="Fixable"
                  value={`${current.fixable} of ${current.counts.critical + current.counts.high}`}
                  hint="Critical and High CVEs whose package has a fixed version: bump the package or the base image."
                />
              )}
              <Stat
                label="Exposed secrets"
                value={current.exposedSecrets ?? 0}
                color={(current.exposedSecrets ?? 0) > 0 ? 'red' : undefined}
                hint="Keys, tokens and passwords Trivy found in the image's files."
              />
            </>
          ) : (
            <p className={styles.muted}>
              Trivy has no report for this image yet. It scans an image when a workload starts running it, so a new
              deploy shows up after its scan.
            </p>
          )}
          <SecurityTrend points={data.trend} />
        </div>
      ) : (
        <p className={styles.muted}>No pod runs the service at the end of this window; the images it ran are below.</p>
      )}
      {data.sources.cveDetail ? (
        <CVETable
          cves={data.cves}
          truncated={!!data.cvesTruncated}
          current={current}
          multiImage={runningCount(data.images) > 1}
          loaded={data.loaded}
        />
      ) : (
        <p className={styles.muted}>
          The list of CVEs needs Trivy Operator&apos;s per-vulnerability metric (
          <code>operator.metricsVulnIdEnabled</code>
          ). The counts above cover every severity without it.
        </p>
      )}
      <ImagesTable images={data.images} />
    </section>
  );
}

function runningCount(images: SecurityImage[]): number {
  return images.filter((i) => i.running).length;
}

function CVETable({
  cves,
  truncated,
  current,
  multiImage,
  loaded,
}: {
  cves: SecurityCVE[];
  truncated: boolean;
  current?: SecurityImage;
  multiImage: boolean;
  /** The processes' loaded-packages reports; undefined when none came in. */
  loaded?: LoadedPackages;
}) {
  const styles = useStyles2(getStyles);
  const [view, setView] = useState<'all' | 'fixable' | 'loaded'>('all');
  const [search, setSearch] = useState('');
  const [showAll, setShowAll] = useState(false);
  const rows = useMemo(() => {
    const q = search.trim().toLowerCase();
    return cves.filter(
      (c) =>
        (view !== 'fixable' || !!c.fixed) &&
        (view !== 'loaded' || c.loaded === true) &&
        (!q ||
          c.id.toLowerCase().includes(q) ||
          c.package.toLowerCase().includes(q) ||
          (c.title ?? '').toLowerCase().includes(q))
    );
  }, [cves, view, search]);
  const fixable = cves.filter((c) => !!c.fixed).length;
  const loadedCount = cves.filter((c) => c.loaded === true).length;
  const notLoadedCount = cves.filter((c) => c.loaded === false).length;
  const listed = new Set(cves.map((c) => c.severity));
  // A store may keep the per-CVE series for some severities only (to save series): say which.
  const countsOnly =
    current && current.scanned
      ? (['Medium', 'Low'] as const).filter(
          (s) => current.counts[s.toLowerCase() as 'medium' | 'low'] > 0 && !listed.has(s)
        )
      : [];
  const shown = showAll ? rows : rows.slice(0, CVE_PAGE);

  return (
    <div className={styles.block}>
      <div className={styles.filters}>
        <h4 className={styles.blockTitle}>CVEs in the running image{multiImage ? 's' : ''}</h4>
        <Input
          prefix={<Icon name="search" />}
          placeholder="CVE, package or title…"
          width={28}
          value={search}
          onChange={(e) => setSearch(e.currentTarget.value)}
        />
        <FilterPill label={`All (${cves.length})`} selected={view === 'all'} onClick={() => setView('all')} />
        <FilterPill label={`Fixable (${fixable})`} selected={view === 'fixable'} onClick={() => setView('fixable')} />
        {loaded && (
          <FilterPill
            label={`Loaded at runtime (${loadedCount})`}
            selected={view === 'loaded'}
            onClick={() => setView('loaded')}
          />
        )}
      </div>
      {loaded && (
        <p className={styles.muted}>
          {loadedCount} of {cves.length} are in packages the service&apos;s processes load ({loaded.pods} process
          {loaded.pods === 1 ? '' : 'es'} reported {loaded.count.toLocaleString('en-US')} packages); {notLoadedCount}{' '}
          sit in the image without being loaded. OS packages are not in the reports.
        </p>
      )}
      {countsOnly.length > 0 && (
        <p className={styles.muted}>
          {countsOnly.join(' and ')} CVEs are counted above but not listed: the per-CVE series is kept for the other
          severities only.
        </p>
      )}
      {rows.length === 0 ? (
        <p className={styles.muted}>
          {cves.length === 0 ? 'No CVEs listed for the running images.' : 'No CVE matches.'}
        </p>
      ) : (
        <table className={cx(styles.table, styles.leftTable)} data-testid="security-cves">
          <colgroup>
            <col className={styles.sevCol} />
            <col />
            <col className={styles.pkgCol} />
            <col className={styles.verCol} />
            <col className={styles.verCol} />
            <col className={styles.scoreCol} />
            {loaded && <col className={styles.runsCol} />}
            {multiImage && <col className={styles.pkgCol} />}
          </colgroup>
          <thead>
            <tr>
              <th>Severity</th>
              <th>Vulnerability</th>
              <th>Package</th>
              <th>Installed</th>
              <th>Fixed in</th>
              <th className={styles.right}>Score</th>
              {loaded && <th>Runtime</th>}
              {multiImage && <th>Images</th>}
            </tr>
          </thead>
          <tbody>
            {shown.map((c) => (
              <tr key={`${c.id}|${c.package}|${c.installed}`}>
                <td>
                  <SeverityBadge severity={c.severity} />
                </td>
                <td className={styles.wrapCell}>
                  {c.url ? (
                    <TextLink href={c.url} external inline={false}>
                      {c.id}
                    </TextLink>
                  ) : (
                    <span className={styles.mono}>{c.id}</span>
                  )}
                  {c.title && <div className={styles.sub}>{c.title}</div>}
                </td>
                <td className={styles.wrapCell}>
                  <span className={styles.mono}>{c.package}</span>
                  {c.packageType && <div className={styles.sub}>{c.packageType}</div>}
                </td>
                <td className={styles.mono} title={c.installed}>
                  {c.installed}
                </td>
                <td className={cx(styles.mono, !c.fixed && styles.muted)} title={c.fixed || 'No fixed version yet'}>
                  {c.fixed || 'no fix yet'}
                </td>
                <td className={styles.num}>{c.score ? c.score.toFixed(1) : '–'}</td>
                {loaded && (
                  <td>
                    {c.loaded ? (
                      <Badge
                        text="Loaded"
                        color="orange"
                        tooltip="A process of the service loads this package version"
                      />
                    ) : c.loaded === false ? (
                      <span className={styles.muted}>Not loaded</span>
                    ) : (
                      <span className={styles.muted} title="OS packages are not in the processes' reports">
                        –
                      </span>
                    )}
                  </td>
                )}
                {multiImage && <td className={styles.sub}>{c.images.join(', ')}</td>}
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {(rows.length > CVE_PAGE || truncated) && (
        <p className={styles.muted}>
          {rows.length > CVE_PAGE && (
            <button type="button" className={styles.linkButton} onClick={() => setShowAll(!showAll)}>
              {showAll ? 'Show fewer' : `Show all ${rows.length}`}
            </button>
          )}
          {truncated && ' The list holds the most severe CVEs only; the counts above cover all of them.'}
        </p>
      )}
    </div>
  );
}

function ImagesTable({ images }: { images: SecurityImage[] }) {
  const styles = useStyles2(getStyles);
  // Old images whose ReplicaSets are gone have no report left: one line says how many.
  const listed = images.filter((i) => i.running || i.scanned);
  const unscanned = images.length - listed.length;
  if (listed.length < 2) {
    return unscanned > 0 ? <p className={styles.muted}>{olderNote(unscanned)}</p> : null;
  }
  const withFixable = listed.some((i) => i.fixable !== undefined);
  return (
    <div className={styles.block}>
      <h4 className={styles.blockTitle}>Images in this window</h4>
      <p className={styles.muted}>The images the service ran in the window: compare a deploy with the one before it.</p>
      <table className={styles.table} data-testid="security-images">
        <colgroup>
          <col />
          <col className={styles.podsCol} />
          <col className={styles.numCol} />
          <col className={styles.numCol} />
          <col className={styles.numCol} />
          <col className={styles.numCol} />
          {withFixable && <col className={styles.numCol} />}
          <col className={styles.numCol} />
        </colgroup>
        <thead>
          <tr>
            <th>Image</th>
            <th>Pods now</th>
            <th>Critical</th>
            <th>High</th>
            <th>Medium</th>
            <th>Low</th>
            {withFixable && <th>Fixable</th>}
            <th>Secrets</th>
          </tr>
        </thead>
        <tbody>
          {listed.map((img) => (
            <tr key={img.digest} className={cx(!img.running && styles.idleRow)}>
              <td className={styles.mono} title={`${img.image}\n${img.digest}`}>
                {img.image}
                {!img.scanned && (
                  <div className={styles.sub}>No Trivy report: its workload is gone or not scanned yet.</div>
                )}
              </td>
              <td className={styles.num}>{img.running ? (img.pods ?? 0) : '–'}</td>
              <SeverityCountCells counts={img.counts} scanned={img.scanned} />
              {withFixable && <td className={styles.num}>{img.fixable ?? '–'}</td>}
              <td className={styles.num}>{img.scanned ? (img.exposedSecrets ?? 0) : '–'}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {unscanned > 0 && <p className={styles.muted}>{olderNote(unscanned)}</p>}
    </div>
  );
}

function olderNote(n: number): string {
  return `${n} older image${n === 1 ? '' : 's'} ran in the window too, without a Trivy report left: Trivy reports per ReplicaSet and drops the report with it.`;
}

function RuntimeThreats({ runtime }: { runtime?: RuntimeSecurity }) {
  const styles = useStyles2(getStyles);
  const [showAll, setShowAll] = useState(false);
  const header = (
    <SectionHeader
      title="Runtime threats"
      subtitle="Falco's alerts on what ran in the service's container: shells, unexpected files, network and API calls"
    />
  );
  if (!runtime || runtime.total === 0) {
    return (
      <section className={styles.section} data-testid="security-runtime">
        {header}
        <p className={styles.muted}>No Falco events in the service&apos;s container in this window.</p>
      </section>
    );
  }
  const urgent = runtime.rules.filter((r) => isUrgentPriority(r.priority)).reduce((n, r) => n + r.count, 0);
  const events = showAll ? runtime.events : runtime.events.slice(0, EVENT_PAGE);
  return (
    <section className={styles.section} data-testid="security-runtime">
      {header}
      <div className={styles.summary}>
        <Stat label="Events" value={runtime.total.toLocaleString('en-US')} />
        <Stat
          label="Warning and above"
          value={urgent.toLocaleString('en-US')}
          color={urgent > 0 ? 'red' : undefined}
          hint="Events of priority Warning, Error, Critical, Alert or Emergency."
        />
        <Stat label="Rules" value={runtime.rules.length} />
      </div>
      <table className={cx(styles.table, styles.leftTable)} data-testid="security-rules">
        <colgroup>
          <col className={styles.sevCol} />
          <col />
          <col className={styles.numCol} />
          <col className={styles.timeCol} />
          <col className={styles.pkgCol} />
        </colgroup>
        <thead>
          <tr>
            <th>Priority</th>
            <th>Rule</th>
            <th className={styles.right}>Events</th>
            <th>Last seen</th>
            <th>Pods</th>
          </tr>
        </thead>
        <tbody>
          {runtime.rules.map((r) => (
            <tr key={`${r.rule}|${r.priority}`}>
              <td>
                <PriorityBadge priority={r.priority} />
              </td>
              <td className={styles.wrapCell}>
                {r.rule}
                <MitreTags tags={r.tags} />
              </td>
              <td className={styles.num}>{r.count.toLocaleString('en-US')}</td>
              <td className={styles.sub}>
                {r.lastSeen ? dateTimeFormat(r.lastSeen, { format: 'MMM D, HH:mm:ss' }) : '–'}
              </td>
              <td className={styles.sub} title={(r.pods ?? []).join('\n')}>
                {(r.pods ?? []).join(', ')}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <div className={styles.block}>
        <h4 className={styles.blockTitle}>Latest events</h4>
        <ul className={styles.events} data-testid="security-events">
          {events.map((e, i) => (
            <EventRow key={`${e.time}|${e.pod}|${i}`} event={e} />
          ))}
        </ul>
        {(runtime.events.length > EVENT_PAGE || runtime.truncated) && (
          <p className={styles.muted}>
            {runtime.events.length > EVENT_PAGE && (
              <button type="button" className={styles.linkButton} onClick={() => setShowAll(!showAll)}>
                {showAll ? 'Show fewer' : `Show all ${runtime.events.length}`}
              </button>
            )}
            {runtime.truncated && ' Only the newest events are read; the counts above cover all of them.'}
          </p>
        )}
      </div>
    </section>
  );
}

/** The fields worth reading first, in this order; the rest follow. */
const LEAD_FIELDS = ['process', 'command', 'user', 'parent', 'file', 'connection', 'evt_type'];
/** Fields the row already shows, or that repeat the stream's labels. */
const HIDDEN_FIELDS = new Set(['k8s_pod_name', 'k8s_ns_name', 'container_name', 'cluster', 'ns', 'pod']);

function EventRow({ event }: { event: RuntimeEvent }) {
  const styles = useStyles2(getStyles);
  const fields = Object.entries(event.fields ?? {}).filter(([k]) => !HIDDEN_FIELDS.has(k));
  fields.sort(([a], [b]) => {
    const ia = LEAD_FIELDS.indexOf(a);
    const ib = LEAD_FIELDS.indexOf(b);
    return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib) || a.localeCompare(b);
  });
  return (
    <li className={styles.event}>
      <details>
        <summary className={styles.eventSummary}>
          <span className={styles.eventTime}>{dateTimeFormat(event.time, { format: 'MMM D, HH:mm:ss' })}</span>
          <PriorityBadge priority={event.priority} />
          <span className={styles.eventRule}>{event.rule}</span>
          {event.pod && <span className={styles.sub}>{event.pod}</span>}
        </summary>
        <div className={styles.eventBody}>
          <div>{event.message}</div>
          {fields.length > 0 && (
            <dl className={styles.fields}>
              {fields.map(([k, v]) => (
                <React.Fragment key={k}>
                  <dt>{k}</dt>
                  <dd className={styles.mono}>{v}</dd>
                </React.Fragment>
              ))}
            </dl>
          )}
        </div>
      </details>
    </li>
  );
}

function SectionHeader({ title, subtitle }: { title: string; subtitle: string }) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.sectionHeader}>
      <h3 className={styles.sectionTitle}>{title}</h3>
      <span className={styles.sectionSubtitle}>{subtitle}</span>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(4)};
    padding-top: ${theme.spacing(2)};
    position: relative;
  `,
  dimmed: css`
    > *:not(:first-child) {
      opacity: 0.55;
      transition: opacity 0.2s;
    }
  `,
  statusRow: css`
    position: absolute;
    top: ${theme.spacing(2)};
    right: 0;
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  section: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(2)};
  `,
  sectionHeader: css`
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
  `,
  sectionTitle: css`
    margin: 0;
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  sectionSubtitle: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  summary: css`
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    gap: ${theme.spacing(3)};
    padding: ${theme.spacing(2)};
    background: ${theme.colors.background.secondary};
    border-radius: ${theme.shape.radius.default};
  `,
  imageBox: css`
    display: flex;
    flex-direction: column;
    min-width: 0;
    max-width: 320px;
  `,
  imageLabel: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    text-transform: uppercase;
    letter-spacing: 0.04em;
  `,
  imageName: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-weight: ${theme.typography.fontWeightMedium};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  block: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
  `,
  blockTitle: css`
    margin: 0;
    font-size: ${theme.typography.body.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  filters: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(1.5)};
  `,
  // Text columns stay left-aligned here (the shared table right-aligns from the third column).
  leftTable: css`
    th:nth-child(n + 3) {
      text-align: left;
    }
  `,
  right: css`
    text-align: right !important;
  `,
  sevCol: css`
    width: 104px;
  `,
  pkgCol: css`
    width: 20%;
  `,
  verCol: css`
    width: 13%;
  `,
  scoreCol: css`
    width: 72px;
  `,
  runsCol: css`
    width: 104px;
  `,
  numCol: css`
    width: 9%;
  `,
  podsCol: css`
    width: 10%;
  `,
  timeCol: css`
    width: 150px;
  `,
  num: css`
    text-align: right;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  wrapCell: css`
    white-space: normal;
    overflow-wrap: anywhere;
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  `,
  sub: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    white-space: normal;
    overflow-wrap: anywhere;
  `,
  muted: css`
    margin: 0;
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  idleRow: css`
    color: ${theme.colors.text.secondary};
  `,
  linkButton: css`
    background: none;
    border: none;
    padding: 0;
    color: ${theme.colors.text.link};
    cursor: pointer;
    font: inherit;
  `,
  events: css`
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    border-top: 1px solid ${theme.colors.border.weak};
  `,
  event: css`
    border-bottom: 1px solid ${theme.colors.border.weak};
  `,
  eventSummary: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
    padding: ${theme.spacing(0.75, 0.5)};
    cursor: pointer;
    &:hover {
      background: ${theme.colors.background.secondary};
    }
  `,
  eventTime: css`
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    min-width: 120px;
  `,
  eventRule: css`
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  eventBody: css`
    padding: ${theme.spacing(0.5, 1, 1.5, 4)};
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
  `,
  fields: css`
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: ${theme.spacing(0.25, 2)};
    margin: 0;
    dt {
      color: ${theme.colors.text.secondary};
      font-size: ${theme.typography.bodySmall.fontSize};
    }
    dd {
      margin: 0;
      white-space: pre-wrap;
      overflow-wrap: anywhere;
    }
  `,
});
