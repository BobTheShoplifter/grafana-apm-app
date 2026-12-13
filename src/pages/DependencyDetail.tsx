import React, { useMemo, useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { PluginPage } from '@grafana/runtime';
import { useStyles2, Icon, Alert, LoadingPlaceholder, RadioButtonGroup } from '@grafana/ui';
import { GrafanaTheme2, PageLayoutType } from '@grafana/data';
import { css } from '@emotion/css';
import {
  SceneFlexLayout,
  SceneFlexItem,
  SceneQueryRunner,
  SceneTimeRange,
  PanelBuilders,
  EmbeddedScene,
  behaviors,
  SceneDataProvider,
} from '@grafana/scenes';
import { DashboardCursorSync } from '@grafana/schema';
import {
  getDependencyAnalysis,
  getDependencyDetail,
  getDependencyTraces,
  getServices,
  DependencyAnalysisResponse,
  DependencyTracesResponse,
  DependencySummary,
  DependencyDetailResponse,
  DependencyOperation,
  ServiceSummary,
} from '../api/client';
import { formatDuration, formatRate, formatErrorRate } from '../utils/format';
import { useTimeRange } from '../utils/timeRange';
import { useSceneTimeSync } from '../utils/useSceneTimeSync';
import { useAppNavigate, sanitizeParam } from '../utils/navigation';
import { DepTypeIcon } from '../components/DepTypeIcon';
import { BackButton } from '../components/BackButton';
import { DataState } from '../components/DataState';
import { SortHeader, ImpactBar, useTableSort, getTableStyles } from '../components/SortableTable';
import { getSectionStyles } from '../utils/styles';
import { useFetch } from '../utils/useFetch';
import { usePluginDatasources, usePluginLabelOverrides } from '../utils/datasources';
import { useCapabilities, datasourceStatus } from '../utils/capabilities';
import { escapePromQLRegex } from '../utils/debounce';
import { otel } from '../otelconfig';
import { TraceDrawer } from '../components/TraceDrawer/TraceDrawer';
import { traceDrawerData } from '../components/TraceDrawer/traceDrawerData';
import { HeaderTimeControls } from '../components/HeaderTimeControls';
import { buildDependencyOperationsScene, buildDependencySummaryScene } from './dependency/dependencyScene';
import { DependencyCalls, DependencyOperations, formatTotal } from './dependency/DependencyViews';
import { ErrorGroups } from './endpoint/EndpointTables';
import { TraceScatter } from './endpoint/TraceViews';
import { formatMs } from './endpoint/format';
import { withExplain } from '../components/Explain/ExplainChartAction';
import { DBTiesResponse, getDatabaseTies } from '../api/databases';
import { serverOfHost, serverPagePath, serverTitleOfId } from './databases/dbModel';

/** Dependency types whose server an exporter may report (the Databases page). */
const DB_DEPENDENCY_TYPES = new Set(['mysql', 'redis', 'postgresql', 'database']);

/**
 * Build a PromQL regex that matches the normalized address and its raw forms.
 * e.g., "idporten.no" → "idporten\\.no(:(443|80))?" (matches idporten.no, idporten.no:443)
 * e.g., "db:5432" → "db:5432" (non-standard port, exact match)
 */
function addressRegex(normalized: string): string {
  const idx = normalized.indexOf(':');
  if (idx >= 0) {
    return escapePromQLRegex(normalized);
  }
  return `${escapePromQLRegex(normalized)}(:(443|80))?`;
}

function DependencyDetail() {
  const { name = '' } = useParams<{ name: string }>();
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const [searchParams] = useSearchParams();
  const envFilter = sanitizeParam(searchParams.get('environment') ?? '');
  const { fromMs, toMs, from, to } = useTimeRange();
  const ds = usePluginDatasources(envFilter || undefined);
  const labelOverrides = usePluginLabelOverrides();
  const { caps } = useCapabilities();
  const { data, loading, error } = useFetch<DependencyDetailResponse>(
    () => getDependencyDetail(name, fromMs, toMs, envFilter || undefined),
    [name, fromMs, toMs, envFilter]
  );

  // Resolve namespaces for upstream services (they're internal and should link to service overview).
  // Only the name→namespace mapping is needed, so skip the expensive sparkline series.
  const { data: services } = useFetch<ServiceSummary[]>(() => getServices(fromMs, toMs, 60, false), [fromMs, toMs]);
  const serviceNsMap = useMemo(() => {
    const m = new Map<string, string>();
    for (const svc of services ?? []) {
      m.set(svc.name, svc.namespace);
    }
    return m;
  }, [services]);
  const { sortField, sortDir, toggleSort, comparator } = useTableSort<keyof DependencySummary>('impact');

  // The trace-based half (every call to the dependency, from TraceQL metrics): charts,
  // operations, error types and traces, as an APM tool's peer page shows them.
  const tracesUid = ds.tracesUid ?? '';
  const [traceStatus, setTraceStatus] = useState<'' | 'error'>('');
  const analysis = useFetch<DependencyAnalysisResponse>(
    () => getDependencyAnalysis(name, fromMs, toMs, tracesUid),
    [name, fromMs, toMs, tracesUid],
    { skip: !name || !tracesUid }
  );
  const depTraces = useFetch<DependencyTracesResponse>(
    () => getDependencyTraces(name, fromMs, toMs, tracesUid, traceStatus || undefined),
    [name, fromMs, toMs, tracesUid, traceStatus],
    { skip: !name || !tracesUid }
  );
  // "Explain this" on the charts investigates the dependency itself.
  const explain = useMemo(
    () => ({ service: name, dependency: name, environment: envFilter || undefined, page: `dependency "${name}"` }),
    [name, envFilter]
  );
  const summaryScene = useMemo(
    () => (tracesUid && name ? withExplain(buildDependencySummaryScene({ name, tracesUid, from, to }), explain) : null),
    [name, tracesUid, from, to, explain]
  );
  const operationsScene = useMemo(
    () =>
      tracesUid && name ? withExplain(buildDependencyOperationsScene({ name, tracesUid, from, to }), explain) : null,
    [name, tracesUid, from, to, explain]
  );
  const openService = (svc: string) => {
    const ns = serviceNsMap.get(svc);
    appNavigate(`services/${encodeURIComponent(ns || '_')}/${encodeURIComponent(svc)}`);
  };
  // A database host's server on the Databases page, when the host ties to one with certainty.
  const isDatabase = !!data && DB_DEPENDENCY_TYPES.has(data.dependency.type);
  const ties = useFetch<DBTiesResponse>(
    () => getDatabaseTies(fromMs, toMs, tracesUid, envFilter || undefined),
    [fromMs, toMs, tracesUid, envFilter],
    { skip: !isDatabase }
  );
  const dbServer = isDatabase ? serverOfHost(ties.data, name) : undefined;
  const a = analysis.data;
  // A partial answer (some Tempo queries failed) falls back to the span-metrics header.
  const traceBased = a?.mode === 'traceql' && !a.partial;
  // With trace data the header counts every call too, like the charts below it.
  const traceRate = a ? a.calls / Math.max(1, (toMs - fromMs) / 1000) : 0;
  const traceErrorRate = a && a.calls > 0 ? (a.errors / a.calls) * 100 : 0;
  const shownErrorRate = traceBased ? traceErrorRate : (data?.dependency.errorRate ?? 0);

  // Detect whether operations have database or messaging detail to show conditional columns
  const hasDbDetail = useMemo(() => (data?.operations ?? []).some((op) => op.dbName || op.dbOperation), [data]);
  const hasMsgDetail = useMemo(() => (data?.operations ?? []).some((op) => op.messagingDestination), [data]);

  const sorted = useMemo(() => {
    if (!data) {
      return [];
    }
    return [...data.upstreams].sort(comparator);
  }, [data, comparator]);

  // Build Scenes RED panels for the dependency.
  // Uses service graph metrics with an OR fallback to spanmetrics, since the
  // dependency may only appear in one source (e.g. external APIs often only
  // exist in spanmetrics via server_address / http_host).
  const redScene = useMemo(() => {
    const sgPrefix = caps?.serviceGraph?.prefix || 'traces_service_graph';
    const callsMetric = caps?.spanMetrics?.callsMetric || 'traces_span_metrics_calls_total';
    const durationBucket = caps?.spanMetrics?.durationMetric || 'traces_span_metrics_duration_milliseconds_bucket';
    const smDurationUnit = caps?.spanMetrics?.durationUnit || 'ms';

    if (!ds.metricsUid || !name) {
      return null;
    }

    const timeRange = new SceneTimeRange({ from, to });
    const deploymentEnvLabel = labelOverrides.deploymentEnvLabel || otel.labels.deploymentEnv;
    const addrRegex = addressRegex(name);
    const serverFilter = `${otel.labels.server}=~"${addrRegex}"`; // Spanmetrics: use regex to match both normalized and raw addresses (e.g., idporten.no and idporten.no:443)
    const envLabel = envFilter ? `, ${deploymentEnvLabel}="${envFilter}"` : '';
    const smAddrFilter = `${otel.labels.serverAddress}=~"${addrRegex}", ${otel.labels.spanKind}="${otel.spanKinds.client}"${envLabel}`;
    const smHostFilter = `${otel.labels.httpHost}=~"${addrRegex}", ${otel.labels.spanKind}="${otel.spanKinds.client}"${envLabel}`;

    const rateQuery = new SceneQueryRunner({
      datasource: { uid: ds.metricsUid, type: 'prometheus' },
      minInterval: '5m',
      queries: [
        {
          refId: 'A',
          expr: `sum(rate(${sgPrefix}_request_total{${serverFilter}}[$__rate_interval])) or sum(rate(${callsMetric}{${smAddrFilter}}[$__rate_interval])) or sum(rate(${callsMetric}{${smHostFilter}}[$__rate_interval]))`,
          legendFormat: 'Request Rate',
          exemplar: true,
        },
      ],
    });

    const errorQuery = new SceneQueryRunner({
      datasource: { uid: ds.metricsUid, type: 'prometheus' },
      minInterval: '5m',
      queries: [
        {
          refId: 'A',
          expr: [
            `sum(rate(${sgPrefix}_request_failed_total{${serverFilter}}[$__rate_interval])) / sum(rate(${sgPrefix}_request_total{${serverFilter}}[$__rate_interval])) * 100`,
            `sum(rate(${callsMetric}{${smAddrFilter}, ${otel.labels.statusCode}="${otel.statusCodes.error}"}[$__rate_interval])) / sum(rate(${callsMetric}{${smAddrFilter}}[$__rate_interval])) * 100`,
            `sum(rate(${callsMetric}{${smHostFilter}, ${otel.labels.statusCode}="${otel.statusCodes.error}"}[$__rate_interval])) / sum(rate(${callsMetric}{${smHostFilter}}[$__rate_interval])) * 100`,
          ].join(' or '),
          legendFormat: 'Error %',
          exemplar: true,
        },
      ],
    });

    // Service graph duration is always in seconds; spanmetrics may be ms or s.
    const smDurationDiv = smDurationUnit === 'ms' ? ' / 1000' : '';

    const durationQuery = new SceneQueryRunner({
      datasource: { uid: ds.metricsUid, type: 'prometheus' },
      minInterval: '5m',
      queries: [
        {
          refId: 'A',
          expr: `histogram_quantile(0.95, sum by (le) (rate(${sgPrefix}_request_server_seconds_bucket{${serverFilter}}[$__rate_interval]))) or histogram_quantile(0.95, sum by (le) (rate(${durationBucket}{${smAddrFilter}}[$__rate_interval])))${smDurationDiv} or histogram_quantile(0.95, sum by (le) (rate(${durationBucket}{${smHostFilter}}[$__rate_interval])))${smDurationDiv}`,
          legendFormat: 'P95',
        },
        {
          refId: 'B',
          expr: `histogram_quantile(0.50, sum by (le) (rate(${sgPrefix}_request_server_seconds_bucket{${serverFilter}}[$__rate_interval]))) or histogram_quantile(0.50, sum by (le) (rate(${durationBucket}{${smAddrFilter}}[$__rate_interval])))${smDurationDiv} or histogram_quantile(0.50, sum by (le) (rate(${durationBucket}{${smHostFilter}}[$__rate_interval])))${smDurationDiv}`,
          legendFormat: 'P50',
        },
      ],
    });

    // An exemplar opens its trace in the drawer, from the environment-resolved Tempo.
    const withTraceLinks = (data: SceneDataProvider) => (ds.tracesUid ? traceDrawerData(data) : data);

    const scene = new EmbeddedScene({
      $timeRange: timeRange,
      $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
      body: new SceneFlexLayout({
        direction: 'row',
        children: [
          new SceneFlexItem({
            height: 200,
            body: PanelBuilders.timeseries()
              .setTitle('Request Rate')
              .setData(withTraceLinks(rateQuery))
              .setUnit('reqps')
              .build(),
          }),
          new SceneFlexItem({
            height: 200,
            body: PanelBuilders.timeseries()
              .setTitle('Error Rate')
              .setData(withTraceLinks(errorQuery))
              .setUnit('percent')
              .build(),
          }),
          new SceneFlexItem({
            height: 200,
            body: PanelBuilders.timeseries()
              .setTitle('Duration (P95 / P50)')
              .setData(withTraceLinks(durationQuery))
              .setUnit('s')
              .build(),
          }),
        ],
      }),
    });
    return withExplain(scene, explain);
  }, [name, from, to, ds.metricsUid, ds.tracesUid, caps, envFilter, labelOverrides.deploymentEnvLabel, explain]);
  // The charts follow a refresh of a relative range, like the numbers around them.
  useSceneTimeSync(summaryScene, fromMs, toMs);
  useSceneTimeSync(redScene, fromMs, toMs);
  useSceneTimeSync(operationsScene, fromMs, toMs);

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.container}>
        <div className={styles.header}>
          <BackButton label="Dependencies" onClick={() => appNavigate('dependencies')} />
          <div className={styles.headerRight}>
            <HeaderTimeControls />
          </div>
        </div>

        <DataState loading={loading} error={error} loadingText="Loading dependency details...">
          {data && (
            <>
              {/* Summary card */}
              <div className={styles.summaryCard}>
                <div className={styles.summaryTitle}>
                  <DepTypeIcon type={data.dependency.type} size={28} />
                  <h2 className={styles.depName}>{data.dependency.displayName || name}</h2>
                  <span className={styles.typeBadge}>{data.dependency.type}</span>
                </div>
                <div className={styles.summaryStats}>
                  <div className={styles.statItem}>
                    <span className={styles.statLabel}>Throughput</span>
                    <span className={styles.statValue}>
                      {formatRate(traceBased ? traceRate : data.dependency.rate)}
                    </span>
                  </div>
                  <div className={styles.statItem}>
                    <span className={styles.statLabel}>Error Rate</span>
                    <span className={shownErrorRate > 0 ? styles.statValueError : styles.statValue}>
                      {formatErrorRate(shownErrorRate)}
                    </span>
                  </div>
                  <div className={styles.statItem}>
                    <span className={styles.statLabel}>Latency (P95)</span>
                    <span className={styles.statValue}>
                      {traceBased
                        ? formatMs(a!.p95Ms)
                        : formatDuration(data.dependency.p95Duration, data.dependency.durationUnit)}
                    </span>
                  </div>
                  {traceBased && (
                    <>
                      <div className={styles.statItem}>
                        <span className={styles.statLabel}>Latency (P50 / P99)</span>
                        <span className={styles.statValue}>
                          {formatMs(a!.p50Ms)} / {formatMs(a!.p99Ms)}
                        </span>
                      </div>
                      <div className={styles.statItem}>
                        <span className={styles.statLabel}>Requests in window</span>
                        <span className={styles.statValue}>{Math.round(a!.calls).toLocaleString()}</span>
                      </div>
                      <div className={styles.statItem}>
                        <span className={styles.statLabel}>Total time spent</span>
                        <span className={styles.statValue}>{formatTotal(a!.totalSec)}</span>
                      </div>
                    </>
                  )}
                </div>
              </div>

              {dbServer?.serverId && (
                <div className={styles.dbServerLink}>
                  <Icon name="database" />
                  <span>
                    The database server behind this host:{' '}
                    <a
                      className={styles.link}
                      title={dbServer.matchedBy}
                      onClick={() =>
                        appNavigate(
                          serverPagePath(dbServer.serverId!),
                          envFilter ? { environment: envFilter } : undefined
                        )
                      }
                    >
                      {serverTitleOfId(dbServer.serverId, dbServer.serverName)}
                    </a>{' '}
                    (its own numbers, every client&apos;s load
                    {data.dependency.type === 'mysql' ? ' and its statements' : ''})
                  </span>
                </div>
              )}

              {/* Charts: every call from TraceQL metrics when Tempo has them, else span metrics. */}
              {summaryScene && a?.mode !== 'unavailable' ? (
                <div className={styles.redPanels}>
                  <summaryScene.Component model={summaryScene} />
                </div>
              ) : (
                redScene && (
                  <div className={styles.redPanels}>
                    <redScene.Component model={redScene} />
                  </div>
                )
              )}

              {/* Upstream services */}
              <h3 className={styles.sectionTitle}>Upstream Services</h3>
              <p className={styles.sectionSubtitle}>Services that call this dependency, ranked by impact.</p>

              {sorted.length === 0 ? (
                <Alert severity="info" title="No upstream data">
                  No upstream services found for this dependency.
                </Alert>
              ) : (
                <table className={styles.table}>
                  <thead>
                    <tr>
                      <SortHeader
                        field="name"
                        label="Service"
                        sortField={sortField}
                        sortDir={sortDir}
                        onSort={toggleSort}
                      />
                      <SortHeader
                        field="rate"
                        label="Throughput"
                        sortField={sortField}
                        sortDir={sortDir}
                        onSort={toggleSort}
                      />
                      <SortHeader
                        field="errorRate"
                        label="Error %"
                        sortField={sortField}
                        sortDir={sortDir}
                        onSort={toggleSort}
                      />
                      <SortHeader
                        field="p95Duration"
                        label="Latency (P95)"
                        sortField={sortField}
                        sortDir={sortDir}
                        onSort={toggleSort}
                      />
                      <SortHeader
                        field="impact"
                        label="Impact"
                        sortField={sortField}
                        sortDir={sortDir}
                        onSort={toggleSort}
                      />
                    </tr>
                  </thead>
                  <tbody>
                    {sorted.map((upstream) => {
                      // Only a caller in the service list has a page; '' is a service without a namespace.
                      const ns = serviceNsMap.get(upstream.name);
                      const linked = ns !== undefined;
                      return (
                        <tr
                          key={upstream.name}
                          className={linked ? styles.clickableRow : undefined}
                          onClick={
                            linked
                              ? () =>
                                  appNavigate(
                                    `services/${encodeURIComponent(ns || '_')}/${encodeURIComponent(upstream.name)}`
                                  )
                              : undefined
                          }
                        >
                          <td className={linked ? styles.linkNameCell : styles.plainNameCell} title={upstream.name}>
                            <Icon name="gf-layout-simple" size="sm" />
                            <span style={{ marginLeft: 8 }}>{upstream.name}</span>
                          </td>
                          <td className={styles.numCell}>{formatRate(upstream.rate)}</td>
                          <td className={upstream.errorRate > 0 ? styles.errorCell : styles.numCell}>
                            {formatErrorRate(upstream.errorRate)}
                          </td>
                          <td className={styles.numCell}>
                            {formatDuration(upstream.p95Duration, upstream.durationUnit)}
                          </td>
                          <td className={styles.numCell}>
                            <ImpactBar impact={upstream.impact} />
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              )}

              {traceBased && (
                <>
                  <h3 className={styles.sectionTitle}>Resources</h3>
                  <p className={styles.sectionSubtitle}>
                    Operations called on this dependency, per calling service, from every call in the window.
                  </p>
                  {operationsScene && <operationsScene.Component model={operationsScene} />}
                  <DependencyOperations rows={a!.operations} onOpenService={openService} />

                  <h3 className={styles.sectionTitle}>Errors</h3>
                  <p className={styles.sectionSubtitle}>
                    Kinds of error the callers got, newest message per kind. Click one to open its newest trace.
                  </p>
                  <ErrorGroups groups={a!.errorGroups} whereLabel="Calling service" whereFallback="unknown" />
                </>
              )}

              {tracesUid && (
                <>
                  <div className={styles.sectionHeadRow}>
                    <h3 className={styles.sectionTitle}>Traces</h3>
                    <RadioButtonGroup
                      size="sm"
                      value={traceStatus}
                      onChange={(v) => setTraceStatus(v === 'error' ? 'error' : '')}
                      options={[
                        { label: 'All', value: '' },
                        { label: 'Errors', value: 'error' },
                      ]}
                    />
                  </div>
                  {depTraces.loading && !depTraces.data && <LoadingPlaceholder text="Sampling calls…" />}
                  {depTraces.data && (
                    <>
                      <TraceScatter points={depTraces.data.points} fromMs={fromMs} toMs={toMs} />
                      <DependencyCalls rows={depTraces.data.traces} />
                    </>
                  )}
                </>
              )}

              {/* Operations calling this dependency (span metrics), when Tempo has no trace data */}
              {!traceBased && data.operations && data.operations.length > 0 && (
                <>
                  <h3 className={styles.sectionTitle}>Operations</h3>
                  <p className={styles.sectionSubtitle}>
                    Client-side operations that call this dependency (from spanmetrics <code>peer.service</code>{' '}
                    dimension).
                  </p>
                  <table className={styles.table}>
                    <thead>
                      <tr>
                        <th>Operation</th>
                        <th>Calling Service</th>
                        {hasDbDetail && <th>Target</th>}
                        {hasMsgDetail && <th>Topic</th>}
                        <th>Throughput</th>
                        <th>Error %</th>
                        <th>Latency (P95)</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.operations.map((op: DependencyOperation, idx: number) => (
                        <tr key={`${op.spanName}-${op.callingService}-${idx}`}>
                          <td className={styles.nameCell} title={op.spanName}>
                            {op.spanName}
                          </td>
                          <td title={op.callingService}>{op.callingService}</td>
                          {hasDbDetail && (
                            <td title={[op.dbName, op.dbOperation].filter(Boolean).join(' ')}>
                              {[op.dbName, op.dbOperation].filter(Boolean).join(' · ') || '—'}
                            </td>
                          )}
                          {hasMsgDetail && <td title={op.messagingDestination}>{op.messagingDestination || '—'}</td>}
                          <td className={styles.numCell}>{formatRate(op.rate)}</td>
                          <td className={op.errorRate > 0 ? styles.errorCell : styles.numCell}>
                            {formatErrorRate(op.errorRate)}
                          </td>
                          <td className={styles.numCell}>{formatDuration(op.p95Duration, op.durationUnit)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </>
              )}
            </>
          )}
        </DataState>
      </div>

      {/* Mounted whenever there is a Tempo to ask, as on the service page. */}
      <TraceDrawer
        tracesUid={ds.tracesUid}
        logsUid={datasourceStatus(caps?.lokiByEnv, caps?.loki, envFilter)?.available !== false ? ds.logsUid : undefined}
        logsServiceLabel={labelOverrides.logsServiceNameLabel}
        clusterFilter={!ds.isLogsEnvSpecific ? envFilter || undefined : undefined}
        clusterLabel={labelOverrides.deploymentEnvLabel}
      />
    </PluginPage>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  ...getSectionStyles(theme),
  container: css`
    display: flex;
    flex-direction: column;
    flex: 1;
    padding: 0;
  `,
  header: css`
    margin-bottom: ${theme.spacing(2)};
    display: flex;
    align-items: center;
  `,
  headerRight: css`
    margin-left: auto;
  `,
  sectionHeadRow: css`
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: ${theme.spacing(2)};
  `,
  dbServerLink: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    color: ${theme.colors.text.secondary};
    margin-bottom: ${theme.spacing(2)};
  `,
  link: css`
    color: ${theme.colors.text.link};
    cursor: pointer;
  `,
  summaryCard: css`
    background: ${theme.colors.background.secondary};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    padding: ${theme.spacing(2)} ${theme.spacing(3)};
    margin-bottom: ${theme.spacing(3)};
  `,
  redPanels: css`
    margin-bottom: ${theme.spacing(3)};
  `,
  summaryTitle: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    margin-bottom: ${theme.spacing(2)};
  `,
  depIcon: css`
    font-size: 24px;
  `,
  depName: css`
    margin: 0;
    font-size: ${theme.typography.h2.fontSize};
  `,
  typeBadge: css`
    display: inline-flex;
    align-items: center;
    padding: 2px 10px;
    border-radius: 12px;
    font-size: 12px;
    font-weight: ${theme.typography.fontWeightMedium};
    color: ${theme.colors.text.secondary};
    background: ${theme.colors.background.canvas};
    border: 1px solid ${theme.colors.border.medium};
  `,
  summaryStats: css`
    display: flex;
    gap: ${theme.spacing(4)};
  `,
  statItem: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.5)};
  `,
  statLabel: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  statValue: css`
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
  `,
  statValueError: css`
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.error.text};
  `,
  linkNameCell: css`
    font-weight: ${theme.typography.fontWeightMedium};
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    color: ${theme.colors.text.link};
  `,
  plainNameCell: css`
    font-weight: ${theme.typography.fontWeightMedium};
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  `,
});

export default DependencyDetail;
