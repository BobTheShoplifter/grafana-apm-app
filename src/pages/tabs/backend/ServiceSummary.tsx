import React, { useMemo, useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Alert, RadioButtonGroup, Stack, useStyles2 } from '@grafana/ui';
import {
  EndpointDetailResponse,
  EndpointKind,
  EndpointTracesResponse,
  getServiceOverview,
  getServiceOverviewTraces,
} from '../../../api/client';
import { usePluginDatasources } from '../../../utils/datasources';
import { formatErrorRate, formatRate } from '../../../utils/format';
import { useAppNavigate } from '../../../utils/navigation';
import { useFetch } from '../../../utils/useFetch';
import { useTimeRange } from '../../../utils/timeRange';
import { DependencyMap } from '../../endpoint/DependencyMap';
import { DownstreamTable, StatusErrors, VersionsTable } from '../../endpoint/EndpointTables';
import { LoadWarnings, PageNote, Section, SectionLoading } from '../../endpoint/Section';
import { RecentTraces, TraceScatter, TraceViewToggle, useTraceListState } from '../../endpoint/TraceViews';
import { traceListCaption } from '../../endpoint/traceSort';
import {
  buildSummaryScene,
  buildTopEndpointsScene,
  buildVersionScene,
  serviceSelectors,
} from '../../endpoint/endpointScene';
import { formatLatency } from '../../endpoint/format';
import { isLongRange, readsSpanMetrics, spanMetricsNote } from '../../endpoint/longRange';
import { useCapabilities } from '../../../utils/capabilities';
import {
  buildLongSummaryScene,
  buildLongTopEndpointsScene,
  buildLongVersionScene,
} from '../../endpoint/longRangeScene';
import { TrafficShapeSections, WeekChange, useTrafficShape } from '../../endpoint/TrafficShape';
import { useWeekComparison } from '../../endpoint/weekComparison';
import { useDeployMarkers } from '../../endpoint/deployMarkers';
import { ServiceEndpointsTable } from './ServiceEndpointsTable';
import { withExplain } from '../../../components/Explain/ExplainChartAction';
import { CodeHotspots } from '../../../components/Profiles/CodeHotspots';
import { useUrlParams } from '../../../utils/useUrlState';
import { ChangeFlags } from './ChangeFlags';
import { DeploymentCompareDrawer } from './DeploymentCompare';
import { DEPLOY_COMPARE_PARAM, backendSectionId } from './changeLinks';
import { AllQueriesLink, SlowQueries } from './SlowQueries';
import { ErrorTracking } from './ErrorTracking';
import { LoadWhenVisible } from '../../../components/LoadWhenVisible';
import { useInView } from '../../../utils/useInView';

interface Props {
  service: string;
  namespace: string;
  environment?: string;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind) => void;
}

/**
 * The service as one page, like an APM tool's service page: summary charts, every endpoint
 * (sortable), deployments, dependencies, traces and errors. Everything but the trace scatter
 * and the request list counts every span in the window (TraceQL metrics), or over a long
 * window every request in span metrics (longRange.ts).
 */
export function ServiceSummary({ service, namespace, environment, onOpenEndpoint }: Props) {
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const { from, to, fromMs, toMs } = useTimeRange();
  const ds = usePluginDatasources(environment || undefined);
  const tracesUid = ds.tracesUid ?? '';
  const [traceStatus, setTraceStatus] = useState<'' | 'error'>('');
  // The trace list sits low on the page: sample traces only once someone scrolls to it.
  const [tracesRef, tracesVisible] = useInView();
  const updateParams = useUrlParams();
  const openCompare = (version: string) => updateParams({ [DEPLOY_COMPARE_PARAM]: version });

  const overview = useFetch<EndpointDetailResponse>(
    () => getServiceOverview(namespace, service, fromMs, toMs, tracesUid, environment),
    [namespace, service, fromMs, toMs, tracesUid, environment],
    { skip: !tracesUid }
  );
  const [traceList, setTraceList] = useTraceListState('tr');
  const slowest = traceList.view === 'slowest';
  // The slowest search starts at the window's p99 when the overview has it (every request's, so
  // not for errors only); it waits for the overview rather than search twice.
  const p99 = slowest && !traceStatus ? overview.data?.summary?.p99Ms : undefined;
  const traces = useFetch<EndpointTracesResponse>(
    () =>
      getServiceOverviewTraces(
        namespace,
        service,
        fromMs,
        toMs,
        tracesUid,
        traceStatus || undefined,
        slowest ? { order: 'slowest', minMs: p99 } : undefined
      ),
    [namespace, service, fromMs, toMs, tracesUid, traceStatus, slowest, p99],
    { skip: !tracesUid || !tracesVisible || (slowest && (overview.loading || overview.stale)) }
  );
  const shape = useTrafficShape({ namespace, service, fromMs, toMs, tracesUid, environment });
  const week = useWeekComparison({ namespace, service, environment });

  const sel = useMemo(() => serviceSelectors(namespace, service), [namespace, service]);
  const windowMs = Math.round((toMs - fromMs) / 60_000) * 60_000;
  const input = useMemo(
    () => ({ sel, tracesUid, service, from, to, subject: 'the service', windowMs }),
    [sel, tracesUid, service, from, to, windowMs]
  );
  // When the overview comes from span metrics (readsSpanMetrics: long windows, and any window
  // when the metrics store counts exactly per step) the charts are drawn from its timeline,
  // with no queries of their own; until it answers there are none. When it answers from
  // TraceQL after all, they run their own TraceQL queries. Pods and the latency distribution
  // follow long windows only (the traffic shape narrows those to the traces' last day).
  const { caps, loading: capsLoading } = useCapabilities();
  const long = isLongRange(fromMs, toMs);
  const fromSpanMetrics = readsSpanMetrics(fromMs, toMs, caps, capsLoading);
  const od = overview.data;
  const timeline = fromSpanMetrics && od?.source === 'spanmetrics' ? od.timeline : undefined;
  const longInput = useMemo(
    () =>
      timeline
        ? {
            timeline,
            service,
            from,
            to,
            subject: 'the service',
            statusCodesFrom: od?.statusCodesFrom,
            versionsFrom: od?.versionsFrom,
          }
        : undefined,
    [timeline, service, from, to, od?.statusCodesFrom, od?.versionsFrom]
  );
  const waitForOverview = fromSpanMetrics === undefined || (fromSpanMetrics && !od);
  const explain = useMemo(
    () => ({ namespace, service, environment, page: `service "${service}"` }),
    [namespace, service, environment]
  );
  const mark = useDeployMarkers(namespace, service); // deploy markers on every chart
  const summaryScene = useMemo(() => {
    if (!tracesUid || waitForOverview) {
      return null;
    }
    if (longInput) {
      return withExplain(mark(buildLongSummaryScene(longInput)), explain);
    }
    return week.ready ? withExplain(mark(buildSummaryScene({ ...input, comparison: week.comparison })), explain) : null;
  }, [input, longInput, waitForOverview, tracesUid, week, explain, mark]);
  const topScene = useMemo(() => {
    if (!tracesUid || waitForOverview) {
      return null;
    }
    return withExplain(
      mark(longInput ? buildLongTopEndpointsScene(longInput) : buildTopEndpointsScene(input)),
      explain
    );
  }, [input, longInput, waitForOverview, tracesUid, explain, mark]);
  const versionScene = useMemo(() => {
    if (!tracesUid || waitForOverview) {
      return null;
    }
    return withExplain(mark(longInput ? buildLongVersionScene(longInput) : buildVersionScene(input)), explain);
  }, [input, longInput, waitForOverview, tracesUid, explain, mark]);

  const openService = (svc: string) => appNavigate(`services/_/${encodeURIComponent(svc)}`);
  const openDependency = (address: string) =>
    appNavigate(`dependencies/${encodeURIComponent(address)}`, environment ? { environment } : undefined);

  if (!tracesUid) {
    return (
      <Alert severity="info" title="No traces datasource">
        The service summary reads Tempo. Configure a traces datasource in the app settings.
      </Alert>
    );
  }

  const d = overview.data;
  const loading = <SectionLoading loading={overview.loading} />;

  return (
    <div className={styles.page}>
      <ChangeFlags
        service={service}
        namespace={namespace}
        environment={environment}
        fromMs={fromMs}
        toMs={toMs}
        tracesUid={tracesUid}
        onOpenEndpoint={onOpenEndpoint}
        onCompare={openCompare}
      />
      <DeploymentCompareDrawer
        service={service}
        namespace={namespace}
        environment={environment}
        tracesUid={tracesUid}
        onOpenEndpoint={onOpenEndpoint}
      />
      {d?.mode === 'unavailable' && (
        <Alert severity="warning" title="Tempo did not answer">
          {d.note || 'TraceQL metrics are unavailable.'}
        </Alert>
      )}
      <LoadWarnings error={overview.error} hasData={!!d} incomplete={d?.incomplete} source={d?.source} />
      <PageNote text={spanMetricsNote(d, fromMs)} />

      <Section title="Service summary" icon="chart-line" id={backendSectionId.summary}>
        {d && d.mode === 'traceql' && (
          <div className={styles.stats}>
            <Stat label="Requests" value={formatRate(d.summary.rate)} />
            <Stat label="Errors" value={formatErrorRate(d.summary.errorRate)} error={d.summary.errorRate > 0} />
            <Stat label="p50" value={formatLatency(d.summary.p50Ms, d.latencyCapMs)} />
            <Stat label="p95" value={formatLatency(d.summary.p95Ms, d.latencyCapMs)} />
            <Stat label="p99" value={formatLatency(d.summary.p99Ms, d.latencyCapMs)} />
            <Stat label="Total in window" value={Math.round(d.summary.requests).toLocaleString()} />
          </div>
        )}
        <WeekChange shape={shape.data} />
        {summaryScene && <summaryScene.Component model={summaryScene} />}
      </Section>

      <TrafficShapeSections
        shape={shape}
        latency={long ? od?.latency : undefined}
        latencyLoading={long && !od && overview.loading}
      />

      <Section title="Endpoints" icon="list-ul" id={backendSectionId.endpoints}>
        {topScene && <topScene.Component model={topScene} />}
        {d ? <ServiceEndpointsTable rows={d.endpoints ?? []} onOpen={onOpenEndpoint} /> : loading}
      </Section>

      <Section title="Deployments" icon="code-branch" id={backendSectionId.deployments}>
        {versionScene && <versionScene.Component model={versionScene} />}
        {d?.versionsFrom ? (
          <p className={styles.empty}>
            Versions since {dateTimeFormat(d.versionsFrom)}: span metrics carry the version from then on.
          </p>
        ) : null}
        {d ? (
          <VersionsTable
            versions={d.versions}
            onCompare={openCompare}
            emptyText={d.source === 'spanmetrics' ? 'No versions in the span metrics of this window.' : undefined}
          />
        ) : (
          loading
        )}
      </Section>

      <Section title="Dependencies" icon="sitemap">
        {d ? (
          <>
            <DependencyMap
              endpoint={service}
              service="all endpoints"
              rate={d.summary.rate}
              errorRate={d.summary.errorRate}
              upstreams={d.upstreams}
              untracedRate={d.summary.untracedRate}
              downstreams={d.downstreams}
              callShares={d.callShares}
              onOpenService={openService}
              onOpenDependency={openDependency}
            />
            <DownstreamTable peers={d.downstreams} onOpenDependency={openDependency} callShares={d.callShares} />
          </>
        ) : (
          loading
        )}
      </Section>

      {/* Sections below load when scrolled to, so their queries do not compete with the ones above. */}
      <LoadWhenVisible>
        <CodeHotspots namespace={namespace} service={service} fromMs={fromMs} toMs={toMs} environment={environment} />
      </LoadWhenVisible>
      <Section title="Slowest database queries" icon="database" right={<AllQueriesLink />}>
        <LoadWhenVisible>
          <SlowQueries namespace={namespace} service={service} tracesUid={tracesUid} fromMs={fromMs} toMs={toMs} />
        </LoadWhenVisible>
      </Section>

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
        <div ref={tracesRef} />
        <SectionLoading
          loading={(traces.loading && !traces.data) || traces.stale}
          text={slowest ? 'Finding the slowest requests…' : 'Sampling traces…'}
        />
        {traces.error && <p className={styles.empty}>Could not load traces: {traces.error}</p>}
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
                showName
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

      <Section title="Errors" icon="bug" id={backendSectionId.errors}>
        <StatusErrors rows={d?.errorsByStatus ?? []} since={d?.statusCodesFrom} />
        <LoadWhenVisible>
          <ErrorTracking namespace={namespace} service={service} tracesUid={tracesUid} fromMs={fromMs} toMs={toMs} />
        </LoadWhenVisible>
      </Section>
    </div>
  );
}

function Stat({ label, value, error }: { label: string; value: string; error?: boolean }) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.stat}>
      <span className={styles.statLabel}>{label}</span>
      <span className={error ? styles.statValueError : styles.statValue}>{value}</span>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  page: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(2)};
  `,
  stats: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(4)};
    padding: ${theme.spacing(0.5, 0.5, 1.5)};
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
