import React, { useMemo } from 'react';
import { useSearchParams } from 'react-router-dom';
import { css, cx } from '@emotion/css';
import { GrafanaTheme2, PageLayoutType } from '@grafana/data';
import { PluginPage } from '@grafana/runtime';
import { Alert, Combobox, FilterPill, Icon, Input, LoadingPlaceholder, useStyles2 } from '@grafana/ui';
import { getSecurityFleet, SecurityFleetResponse, SecurityWorkload } from '../api/security';
import { HeaderTimeControls } from '../components/HeaderTimeControls';
import { getTableStyles, SortHeader, useTableSort } from '../components/SortableTable';
import { useCapabilities } from '../utils/capabilities';
import { useConfiguredEnvironments } from '../utils/datasources';
import { sanitizeParam, useAppNavigate } from '../utils/navigation';
import { useTimeRange } from '../utils/timeRange';
import { useFetch } from '../utils/useFetch';
import { useUrlParams } from '../utils/useUrlState';
import { SeverityCountCells, Stat } from './security/SecurityParts';
import { StatusLabel } from './endpoint/Section';

type SortField = 'name' | 'critical' | 'high' | 'medium' | 'fixable' | 'runtime';

/** A workload with its sort keys; fixable is -1 without the per-CVE series. */
type Row = Omit<SecurityWorkload, 'fixable'> & {
  key: string;
  name: string;
  critical: number;
  high: number;
  medium: number;
  fixable: number;
  runtime: number;
};

/** Rows shown before "Show all". */
const PAGE = 100;

/** The urgent filter's hover text: urgent is Warning and above, as the service's Security tab counts it. */
const URGENT_HINT =
  'Containers with Falco events of priority Warning or above (Warning, Error, Critical, Alert, Emergency).';

/** A runtime cell's hover text: every event, and how many of them are urgent. */
function runtimeTitle(events: number, urgent: number): string {
  const n = (v: number) => v.toLocaleString('en-US');
  return `${n(events)} Falco event${events === 1 ? '' : 's'} in the window, ${urgent > 0 ? n(urgent) : 'none'} of priority Warning or above`;
}

/**
 * The Security page: every container running in the clusters with its image's vulnerabilities
 * (Trivy Operator) and the Falco events seen in it, instrumented services and platform workloads
 * alike. A container named after an APM service links to that service's Security tab.
 */
function Security() {
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const [searchParams] = useSearchParams();
  const setUrl = useUrlParams();
  const envFilter = sanitizeParam(searchParams.get('environment') ?? '');
  const search = searchParams.get('securityQ') ?? '';
  const view = searchParams.get('securityView') ?? 'all';
  const showAll = searchParams.get('securityAll') === '1';
  const { fromMs, toMs } = useTimeRange();
  const configuredEnvs = useConfiguredEnvironments();
  const { caps } = useCapabilities();
  const services = useMemo(() => new Set(caps?.services ?? []), [caps]);
  const { data, loading, error, stale } = useFetch<SecurityFleetResponse>(
    () => getSecurityFleet(fromMs, toMs, envFilter || undefined),
    [fromMs, toMs, envFilter]
  );
  const { sortField, sortDir, toggleSort, comparator } = useTableSort<SortField>('critical', 'desc', 'security');

  const all: Row[] = useMemo(
    () =>
      (data?.workloads ?? []).map((w) => ({
        ...w,
        key: `${w.cluster ?? ''}|${w.namespace}|${w.container}`,
        name: `${w.namespace}/${w.container}`,
        critical: w.counts.critical,
        high: w.counts.high,
        medium: w.counts.medium,
        fixable: w.fixable ?? -1,
        runtime: w.runtimeUrgent * 1e6 + w.runtimeEvents,
      })),
    [data]
  );
  const multiCluster = useMemo(() => new Set(all.map((r) => r.cluster ?? '')).size > 1, [all]);
  const counts = useMemo(
    () => ({
      critical: all.filter((r) => r.critical > 0).length,
      fixable: all.filter((r) => r.fixable > 0).length,
      runtime: all.filter((r) => r.runtimeUrgent > 0).length,
      services: all.filter((r) => services.has(r.container)).length,
    }),
    [all, services]
  );
  const rows = useMemo(() => {
    const q = search.trim().toLowerCase();
    const filtered = all.filter((r) => {
      if (view === 'critical' && r.critical === 0) {
        return false;
      }
      if (view === 'fixable' && r.fixable <= 0) {
        return false;
      }
      if (view === 'runtime' && r.runtimeUrgent === 0) {
        return false;
      }
      if (view === 'services' && !services.has(r.container)) {
        return false;
      }
      return !q || r.name.toLowerCase().includes(q) || r.images.some((i) => i.toLowerCase().includes(q));
    });
    return [...filtered].sort(comparator);
  }, [all, view, search, services, comparator]);
  const shown = showAll ? rows : rows.slice(0, PAGE);
  const sources = data?.sources;
  const withFixable = !!sources?.cveDetail;

  const header = (field: SortField, label: string) => (
    <SortHeader field={field} label={label} sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
  );

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.container}>
        <div className={styles.headerRow}>
          <p className={styles.description}>
            Vulnerabilities in the images running in your clusters, and the runtime threats Falco saw in them.
          </p>
          <span className={styles.headerRight}>
            {data && (stale || loading) && <StatusLabel status="updating" />}
            <HeaderTimeControls />
          </span>
        </div>

        <div className={styles.filters}>
          <Input
            prefix={<Icon name="search" />}
            placeholder="Search namespaces, containers and images…"
            width={36}
            value={search}
            onChange={(e) => setUrl({ securityQ: e.currentTarget.value }, { replace: true })}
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
          <span className={styles.pills}>
            <FilterPill
              label={`All (${all.length})`}
              selected={view === 'all'}
              onClick={() => setUrl({ securityView: null })}
            />
            <FilterPill
              label={`Services (${counts.services})`}
              selected={view === 'services'}
              onClick={() => setUrl({ securityView: 'services' })}
            />
            <FilterPill
              label={`Critical (${counts.critical})`}
              selected={view === 'critical'}
              onClick={() => setUrl({ securityView: 'critical' })}
            />
            {withFixable && (
              <FilterPill
                label={`Fixable (${counts.fixable})`}
                selected={view === 'fixable'}
                onClick={() => setUrl({ securityView: 'fixable' })}
              />
            )}
            {/* Counts the containers with urgent events only, which the Runtime events column
                marks: the name must not read as a count of that column's numbers. */}
            {sources?.runtimeEvents && (
              <span title={URGENT_HINT}>
                <FilterPill
                  label={`Urgent runtime events (${counts.runtime})`}
                  selected={view === 'runtime'}
                  onClick={() => setUrl({ securityView: 'runtime' })}
                />
              </span>
            )}
          </span>
        </div>

        {error && (
          <Alert severity="error" title="Could not load the security overview">
            {error}
          </Alert>
        )}
        {data?.incomplete && data.incomplete.length > 0 && (
          <Alert severity="warning" title="Some parts are missing">
            No answer for: {data.incomplete.join(', ')}. Those parts are missing here, not zero. Reload to try again.
          </Alert>
        )}
        {loading && !data && <LoadingPlaceholder text="Reading the image scans and runtime events…" />}

        {data && !sources?.vulnerabilities && !sources?.runtimeEvents && (
          <Alert severity="info" title="No security sources found">
            This page reads Trivy Operator&apos;s Prometheus metrics (image vulnerabilities, with{' '}
            <code>operator.metricsVulnIdEnabled</code> for the CVE list) and Falco&apos;s events in Loki
            (falcosidekick&apos;s Loki output). Neither was found.
          </Alert>
        )}

        {data && sources?.vulnerabilities && (
          <div className={styles.summary}>
            <Stat label="Running images" value={data.images.toLocaleString('en-US')} />
            <Stat
              label="Critical"
              value={data.totals.critical.toLocaleString('en-US')}
              color={data.totals.critical > 0 ? 'red' : undefined}
            />
            <Stat
              label="High"
              value={data.totals.high.toLocaleString('en-US')}
              color={data.totals.high > 0 ? 'orange' : undefined}
            />
            <Stat label="Medium" value={data.totals.medium.toLocaleString('en-US')} />
            <Stat label="Low" value={data.totals.low.toLocaleString('en-US')} />
            <span className={styles.muted}>Each distinct image counted once.</span>
          </div>
        )}

        {rows.length > 0 && (
          <div className={stale ? styles.dimmed : undefined}>
            <table className={styles.table} data-testid="security-table">
              <colgroup>
                <col />
                {multiCluster && <col className={styles.clusterCol} />}
                <col className={styles.numCol} />
                <col className={styles.numCol} />
                <col className={styles.numCol} />
                <col className={styles.numCol} />
                {withFixable && <col className={styles.numCol} />}
                {sources?.runtimeEvents && <col className={styles.runtimeCol} />}
              </colgroup>
              <thead>
                <tr>
                  {header('name', 'Container')}
                  {multiCluster && <th>Cluster</th>}
                  {header('critical', 'Critical')}
                  {header('high', 'High')}
                  {header('medium', 'Medium')}
                  <th>Low</th>
                  {withFixable && header('fixable', 'Fixable')}
                  {sources?.runtimeEvents && header('runtime', 'Runtime events')}
                </tr>
              </thead>
              <tbody>
                {shown.map((r) => {
                  const isService = services.has(r.container);
                  // appNavigate keeps the time range; the tab and environment go as parameters.
                  const open = () =>
                    appNavigate(`services/${encodeURIComponent(r.namespace)}/${encodeURIComponent(r.container)}`, {
                      tab: 'security',
                      environment: envFilter,
                    });
                  return (
                    <tr
                      key={r.key}
                      className={cx(isService && styles.clickableRow)}
                      onClick={isService ? open : undefined}
                      data-testid="security-row"
                    >
                      <td className={styles.nameCellPlain}>
                        <div className={cx(isService && styles.link)}>
                          <span className={styles.ns}>{r.namespace}/</span>
                          {r.container}
                        </div>
                        <div className={styles.sub} title={r.images.join('\n')}>
                          {r.images.length > 0 ? r.images.join(', ') : r.running ? '' : 'No pod running now'}
                          {r.pods > 0 && ` · ${r.pods} pod${r.pods === 1 ? '' : 's'}`}
                        </div>
                      </td>
                      {multiCluster && <td className={styles.sub}>{r.cluster}</td>}
                      <SeverityCountCells counts={r.counts} scanned={r.scanned} />
                      {withFixable && <td className={styles.num}>{r.scanned && r.fixable >= 0 ? r.fixable : '–'}</td>}
                      {sources?.runtimeEvents && (
                        <td
                          className={cx(styles.num, r.runtimeUrgent > 0 && styles.alert)}
                          title={r.runtimeEvents > 0 ? runtimeTitle(r.runtimeEvents, r.runtimeUrgent) : undefined}
                        >
                          {r.runtimeEvents > 0
                            ? `${r.runtimeEvents.toLocaleString('en-US')}${r.runtimeUrgent > 0 ? ` (${r.runtimeUrgent} urgent)` : ''}`
                            : '–'}
                        </td>
                      )}
                    </tr>
                  );
                })}
              </tbody>
            </table>
            {rows.length > PAGE && (
              <p className={styles.muted}>
                <button
                  type="button"
                  className={styles.linkButton}
                  onClick={() => setUrl({ securityAll: showAll ? null : '1' })}
                >
                  {showAll ? 'Show fewer' : `Show all ${rows.length}`}
                </button>
              </p>
            )}
            {data?.truncated && <p className={styles.muted}>The list holds the most severe containers only.</p>}
          </div>
        )}
        {data && all.length > 0 && rows.length === 0 && <p className={styles.muted}>No container matches.</p>}
      </div>
    </PluginPage>
  );
}

export default Security;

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
  headerRight: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(1.5)};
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
  summary: css`
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    gap: ${theme.spacing(3)};
    padding: ${theme.spacing(2)};
    background: ${theme.colors.background.secondary};
    border-radius: ${theme.shape.radius.default};
  `,
  clusterCol: css`
    width: 12%;
  `,
  numCol: css`
    width: 8%;
  `,
  runtimeCol: css`
    width: 14%;
  `,
  nameCellPlain: css`
    min-width: 0;
  `,
  link: css`
    color: ${theme.colors.text.link};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  ns: css`
    color: ${theme.colors.text.secondary};
    font-weight: normal;
  `,
  num: css`
    text-align: right;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  alert: css`
    color: ${theme.colors.error.text};
  `,
  sub: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  `,
  muted: css`
    margin: 0;
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  dimmed: css`
    opacity: 0.6;
  `,
  linkButton: css`
    background: none;
    border: none;
    padding: 0;
    color: ${theme.colors.text.link};
    cursor: pointer;
    font: inherit;
  `,
});
