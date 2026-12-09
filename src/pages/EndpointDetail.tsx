import React, { useMemo, useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { css } from '@emotion/css';
import { GrafanaTheme2, PageLayoutType, dateTimeFormat } from '@grafana/data';
import { PluginPage } from '@grafana/runtime';
import { Alert, Badge, LoadingPlaceholder, RadioButtonGroup, Stack, useStyles2 } from '@grafana/ui';
import {
  EndpointDetailResponse,
  EndpointKind,
  EndpointTracesResponse,
  getEndpointDetail,
  getEndpointTraces,
} from '../api/client';
import { BackButton } from '../components/BackButton';
import { HeaderTimeControls } from '../components/HeaderTimeControls';
import { TraceDrawer } from '../components/TraceDrawer/TraceDrawer';
import { useCapabilities, datasourceStatus } from '../utils/capabilities';
import { usePluginDatasources, usePluginLabelOverrides } from '../utils/datasources';
import { formatErrorRate, formatRate } from '../utils/format';
import { sanitizeParam, tableViewParams, useAppNavigate } from '../utils/navigation';
import { useFetch } from '../utils/useFetch';
import { useTimeRange } from '../utils/timeRange';
import { DependencyMap } from './endpoint/DependencyMap';
import { LoadWarnings, PageNote, Section, SectionLoading } from './endpoint/Section';
import { DownstreamTable, ErrorGroups, SpanSummary, StatusErrors, VersionsTable } from './endpoint/EndpointTables';
import { RecentTraces, TraceScatter, TraceViewToggle, useTraceListState } from './endpoint/TraceViews';
import { traceListCaption } from './endpoint/traceSort';
import { buildSummaryScene, buildVersionScene, endpointSelectors } from './endpoint/endpointScene';
import { formatLatency } from './endpoint/format';
import { isLongRange, readsSpanMetrics, spanMetricsNote } from './endpoint/longRange';
import { buildLongSummaryScene, buildLongVersionScene } from './endpoint/longRangeScene';
import { withExplain } from '../components/Explain/ExplainChartAction';
import { CodeHotspots } from '../components/Profiles/CodeHotspots';
import { TrafficShapeSections, WeekChange, useTrafficShape } from './endpoint/TrafficShape';
import { useWeekComparison } from './endpoint/weekComparison';

function Stat({ label, value, error }: { label: string; value: string; error?: boolean }) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.stat}>
      <span className={styles.statLabel}>{label}</span>
      <span className={error ? styles.statValueError : styles.statValue}>{value}</span>
    </div>
  );
}

/** "GET /v1/users/:id" → ["GET", "/v1/users/:id"]. */
function splitMethod(name: string): [string, string] {
  const m = name.match(/^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+(.+)$/);
  return m ? [m[1], m[2]] : ['', name];
}

/**
 * One endpoint of a service in detail: what an APM tool's resource page shows. Charts and
 * tables come from TraceQL metrics over every span in the window, or over a long window from
 * span metrics (longRange.ts); the scatter and the newest-requests list are samples, as
 * everywhere else.
 */
function EndpointDetail() {
  const { namespace: rawNs = '_', service = '' } = useParams<{ namespace: string; service: string }>();
  const namespace = rawNs === '_' ? '' : rawNs;
  const [searchParams] = useSearchParams();
  const name = searchParams.get('name') ?? '';
  const kind: EndpointKind = searchParams.get('kind') === 'consumer' ? 'consumer' : 'server';
  const envFilter = sanitizeParam(searchParams.get('environment') ?? '');
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const { from, to, fromMs, toMs } = useTimeRange();
  const ds = usePluginDatasources(envFilter || undefined);
  const labelOverrides = usePluginLabelOverrides();
  const { caps, loading: capsLoading } = useCapabilities();
  const tracesUid = ds.tracesUid ?? '';
  const [traceStatus, setTraceStatus] = useState<'' | 'error'>('');

  const detail = useFetch<EndpointDetailResponse>(
    () => getEndpointDetail(namespace, service, name, kind, fromMs, toMs, tracesUid, envFilter || undefined),
    [namespace, service, name, kind, fromMs, toMs, tracesUid, envFilter],
    { skip: !name || !tracesUid }
  );
  const [traceList, setTraceList] = useTraceListState('et');
  const slowest = traceList.view === 'slowest';
  // The slowest search starts at the window's p99 when the summary has it (every request's, so
  // not for errors only); it waits for the summary rather than search twice.
  const p99 = slowest && !traceStatus ? detail.data?.summary?.p99Ms : undefined;
  const traces = useFetch<EndpointTracesResponse>(
    () =>
      getEndpointTraces(
        namespace,
        service,
        name,
        kind,
        fromMs,
        toMs,
        tracesUid,
        traceStatus || undefined,
        slowest ? { order: 'slowest', minMs: p99 } : undefined
      ),
    [namespace, service, name, kind, fromMs, toMs, tracesUid, traceStatus, slowest, p99],
    { skip: !name || !tracesUid || (slowest && (detail.loading || detail.stale)) }
  );
  const shape = useTrafficShape(
    { namespace, service, name, kind, fromMs, toMs, tracesUid, environment: envFilter },
    !name
  );
  const week = useWeekComparison({ namespace, service, environment: envFilter, name, kind });

  const sel = useMemo(() => endpointSelectors(namespace, service, name, kind), [namespace, service, name, kind]);
  // When the endpoint's numbers come from span metrics (readsSpanMetrics) the charts are drawn
  // from its timeline, with no queries of their own; until it answers there are none. When it
  // answers from TraceQL after all, they run their own TraceQL queries. Pods and the latency
  // distribution follow long windows only.
  const long = isLongRange(fromMs, toMs);
  const fromSpanMetrics = readsSpanMetrics(fromMs, toMs, caps, capsLoading);
  const dd = detail.data;
  const timeline = fromSpanMetrics && dd?.source === 'spanmetrics' ? dd.timeline : undefined;
  const longInput = useMemo(
    () =>
      timeline
        ? {
            timeline,
            service,
            from,
            to,
            statusCodesFrom: dd?.statusCodesFrom,
            versionsFrom: dd?.versionsFrom,
            endpointPage: true,
            calls: { peers: dd?.downstreams ?? [], from: dd?.traceFrom, to: dd?.traceTo },
          }
        : undefined,
    [timeline, service, from, to, dd?.statusCodesFrom, dd?.versionsFrom, dd?.downstreams, dd?.traceFrom, dd?.traceTo]
  );
  const waitForDetail = fromSpanMetrics === undefined || (fromSpanMetrics && !dd);
  const windowMs = Math.round((toMs - fromMs) / 60_000) * 60_000;
  const explain = useMemo(
    () => ({
      namespace,
      service,
      environment: envFilter || undefined,
      page: `${kind === 'consumer' ? 'consumer' : 'endpoint'} "${name}" of service "${service}"`,
    }),
    [namespace, service, envFilter, kind, name]
  );
  const summaryScene = useMemo(() => {
    if (!tracesUid || !name || waitForDetail) {
      return null;
    }
    if (longInput) {
      return withExplain(buildLongSummaryScene(longInput), explain);
    }
    return week.ready
      ? withExplain(
          buildSummaryScene({ sel, tracesUid, service, from, to, comparison: week.comparison, windowMs }),
          explain
        )
      : null;
  }, [sel, tracesUid, service, name, from, to, week, longInput, waitForDetail, windowMs, explain]);
  const versionScene = useMemo(() => {
    if (!tracesUid || !name || waitForDetail) {
      return null;
    }
    return withExplain(
      longInput ? buildLongVersionScene(longInput) : buildVersionScene({ sel, tracesUid, service, from, to }),
      explain
    );
  }, [sel, tracesUid, service, name, from, to, longInput, waitForDetail, explain]);

  const serviceHref = `services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}`;
  // Back to the tab the endpoint was opened from (the page passes it along as `tab`).
  const backTab = searchParams.get('tab') ?? '';
  const goService = () =>
    appNavigate(serviceHref, { environment: envFilter, tab: backTab, ...tableViewParams(searchParams) });
  const openService = (svc: string) => appNavigate(`services/_/${encodeURIComponent(svc)}`);
  const openDependency = (address: string) =>
    appNavigate(`dependencies/${encodeURIComponent(address)}`, envFilter ? { environment: envFilter } : undefined);

  const [method, path] = splitMethod(name);
  const d = detail.data;

  if (!name) {
    return (
      <PluginPage layout={PageLayoutType.Canvas}>
        <Alert severity="warning" title="No endpoint selected">
          Open an endpoint from a service&apos;s Server tab.
        </Alert>
      </PluginPage>
    );
  }

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.page}>
        <div className={styles.header}>
          <BackButton label={service} onClick={goService} />
          <div className={styles.titleBlock}>
            <div className={styles.crumb}>
              <a
                className={styles.crumbLink}
                onClick={(e) => {
                  e.preventDefault();
                  goService();
                }}
                href="#"
              >
                {service}
              </a>
              <span> › {kind === 'consumer' ? 'consumer' : 'endpoint'}</span>
            </div>
            <h2 className={styles.title}>
              {method && <Badge text={method} color="blue" className={styles.method} />}
              <span className={styles.path}>{path}</span>
            </h2>
          </div>
          <div className={styles.headerRight}>
            <HeaderTimeControls />
          </div>
        </div>

        {!tracesUid && (
          <Alert severity="info" title="No traces datasource">
            The endpoint page reads Tempo. Configure a traces datasource in the app settings.
          </Alert>
        )}
        {d?.mode === 'unavailable' && (
          <Alert severity="warning" title="Tempo did not answer">
            {d.note || 'TraceQL metrics are unavailable.'}
          </Alert>
        )}
        <LoadWarnings error={detail.error} hasData={!!d} incomplete={d?.incomplete} source={d?.source} />
        <PageNote text={spanMetricsNote(d, fromMs)} />

        <div className={styles.stats}>
          {detail.loading && !d ? (
            <LoadingPlaceholder text="Loading endpoint…" />
          ) : d ? (
            <>
              <Stat label="Requests" value={formatRate(d.summary.rate)} />
              <Stat label="Errors" value={formatErrorRate(d.summary.errorRate)} error={d.summary.errorRate > 0} />
              <Stat label="p50" value={formatLatency(d.summary.p50Ms, d.latencyCapMs)} />
              <Stat label="p95" value={formatLatency(d.summary.p95Ms, d.latencyCapMs)} />
              <Stat label="p99" value={formatLatency(d.summary.p99Ms, d.latencyCapMs)} />
              <Stat label="Total in window" value={Math.round(d.summary.requests).toLocaleString()} />
            </>
          ) : null}
        </div>
        <WeekChange shape={shape.data} />

        <Section title="Endpoint summary" icon="chart-line">
          {summaryScene && <summaryScene.Component model={summaryScene} />}
        </Section>

        <TrafficShapeSections
          shape={shape}
          latency={long ? dd?.latency : undefined}
          latencyLoading={long && !dd && detail.loading}
        />

        <Section title="Dependencies" icon="sitemap">
          {!d && <SectionLoading loading={detail.loading} />}
          {d && (
            <>
              <DependencyMap
                endpoint={name}
                service={service}
                rate={d.summary.rate}
                errorRate={d.summary.errorRate}
                upstreams={d.upstreams}
                untracedRate={d.summary.untracedRate}
                downstreams={d.downstreams}
                onOpenService={openService}
                onOpenDependency={openDependency}
              />
              <DownstreamTable peers={d.downstreams} onOpenDependency={openDependency} />
            </>
          )}
        </Section>

        <CodeHotspots
          namespace={namespace}
          service={service}
          fromMs={fromMs}
          toMs={toMs}
          environment={envFilter || undefined}
          scope="endpoint"
        />

        <Section
          title="Traces"
          icon="gf-traces"
          right={
            <Stack direction="row" gap={1}>
              <TraceViewToggle state={traceList} onChange={setTraceList} />
              <RadioButtonGroup<'' | 'error'>
                size="sm"
                value={traceStatus}
                onChange={(v) => setTraceStatus(v === 'error' ? 'error' : '')}
                options={[
                  { label: 'All', value: '' },
                  { label: 'Errors', value: 'error' },
                ]}
              />
            </Stack>
          }
        >
          {((traces.loading && !traces.data) || traces.stale) && (
            <LoadingPlaceholder text={slowest ? 'Finding the slowest requests…' : 'Sampling traces…'} />
          )}
          {traces.data && (
            <>
              <TraceScatter
                points={traces.data.points}
                fromMs={traces.data.from ?? fromMs}
                toMs={traces.data.to ?? toMs}
              />
              {traces.data.traces.length > 0 ? (
                <RecentTraces
                  rows={traces.data.traces}
                  sort={traceList.sort}
                  onSort={(sort) => setTraceList({ ...traceList, sort })}
                  caption={traceListCaption(traces.data, traceList.view, fromMs)}
                />
              ) : (
                <p className={styles.empty}>{traces.data.note ?? 'No requests in the window.'}</p>
              )}
            </>
          )}
        </Section>

        <Section title="Errors" icon="bug">
          {d ? (
            <>
              <StatusErrors rows={d.errorsByStatus ?? []} since={d.statusCodesFrom} />
              <ErrorGroups groups={d.errors} />
            </>
          ) : (
            <SectionLoading loading={detail.loading} />
          )}
        </Section>

        <Section title="Deployments" icon="code-branch">
          {versionScene && <versionScene.Component model={versionScene} />}
          {d?.versionsFrom ? (
            <p className={styles.empty}>
              Versions since {dateTimeFormat(d.versionsFrom)}: span metrics carry the version from then on.
            </p>
          ) : null}
          {d ? (
            <VersionsTable
              versions={d.versions}
              emptyText={d.source === 'spanmetrics' ? 'No versions in the span metrics of this window.' : undefined}
            />
          ) : (
            <SectionLoading loading={detail.loading} />
          )}
        </Section>

        <Section title="Span summary" icon="list-ul">
          {d ? (
            <SpanSummary downstream={d.spansDownstream} upstream={d.spansUpstream} />
          ) : (
            <SectionLoading loading={detail.loading} />
          )}
        </Section>
      </div>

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
  page: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(2)};
  `,
  header: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(2)};
  `,
  titleBlock: css`
    display: flex;
    flex-direction: column;
    min-width: 0;
    flex: 1;
  `,
  crumb: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  crumbLink: css`
    color: ${theme.colors.text.link};
  `,
  title: css`
    margin: 0;
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    font-size: ${theme.typography.h3.fontSize};
    min-width: 0;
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
  headerRight: css`
    margin-left: auto;
  `,
  stats: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(4)};
    padding: ${theme.spacing(1.5, 2)};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
    min-height: 64px;
  `,
  stat: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.25)};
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
  empty: css`
    color: ${theme.colors.text.secondary};
  `,
});

export default EndpointDetail;
