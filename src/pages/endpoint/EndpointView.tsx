import React, { useMemo, useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Alert, LoadingPlaceholder, RadioButtonGroup, Stack, useStyles2 } from '@grafana/ui';
import {
  EndpointDetailResponse,
  EndpointKind,
  EndpointTracesResponse,
  LastWeekTimeline,
  getEndpointDetail,
  getEndpointTraces,
  getLastWeek,
} from '../../api/client';
import { useCapabilities } from '../../utils/capabilities';
import { usePluginDatasources } from '../../utils/datasources';
import { formatErrorRate, formatRate } from '../../utils/format';
import { useAppNavigate } from '../../utils/navigation';
import { useFetch } from '../../utils/useFetch';
import { useTimeRange } from '../../utils/timeRange';
import { useSceneTimeSync } from '../../utils/useSceneTimeSync';
import { DependencyMap } from './DependencyMap';
import { Dimmed, LoadWarnings, PageNote, Section, SectionLoading, useFetchStatus } from './Section';
import { DownstreamTable, ErrorGroups, SpanSummary, StatusErrors, VersionsTable } from './EndpointTables';
import { RecentTraces, TraceScatter, TraceViewToggle, useTraceListState } from './TraceViews';
import { traceListCaption } from './traceSort';
import { buildSummaryScene, buildVersionScene, endpointSelectors } from './endpointScene';
import { formatLatency } from './format';
import { readsSpanMetrics, spanMetricsNote, timelineEnd } from './longRange';
import {
  LongRangeSceneInput,
  buildLongSummaryScene,
  buildLongVersionScene,
  updateLongSummaryScene,
  updateLongVersionScene,
} from './longRangeScene';
import { useStableScene } from './useStableScene';
import { LoadWhenVisible } from '../../components/LoadWhenVisible';
import { useInView } from '../../utils/useInView';
import { useDelayedFlag, useSettled } from '../../utils/useSettled';
import { withExplain } from '../../components/Explain/ExplainChartAction';
import { CodeHotspots } from '../../components/Profiles/CodeHotspots';
import { TrafficShapeSections, WeekChange, useTrafficShape } from './TrafficShape';
import { useWeekComparison } from './weekComparison';
import { useDeployMarkers } from './deployMarkers';
import { ChangesBar } from '../../components/WhatChanged/ChangesBar';

/** "GET /v1/users/:id" → ["GET", "/v1/users/:id"]. */
export function splitMethod(name: string): [string, string] {
  const m = name.match(/^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+(.+)$/);
  return m ? [m[1], m[2]] : ['', name];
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

export interface EndpointViewProps {
  namespace: string;
  service: string;
  name: string;
  kind: EndpointKind;
  /** The environment filter ('' for all). */
  envFilter: string;
}

/**
 * One endpoint of a service in detail: what an APM tool's resource page shows, as the endpoint
 * page and the endpoint panel over the service page both show it. Charts and tables come from
 * TraceQL metrics over every span in the window, or over a long window from span metrics
 * (longRange.ts); the scatter and the newest-requests list are samples, as everywhere else. A
 * trace or a change opens in the page's drawers (TraceDrawer, WhatChangedDrawer), which the page
 * mounts.
 */
export function EndpointView({ namespace, service, name, kind, envFilter }: EndpointViewProps) {
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const { from, to, fromMs, toMs } = useTimeRange();
  const ds = usePluginDatasources(envFilter || undefined);
  const { caps, loading: capsLoading } = useCapabilities();
  const tracesUid = ds.tracesUid ?? '';
  const [traceStatus, setTraceStatus] = useState<'' | 'error'>('');

  const detail = useFetch<EndpointDetailResponse>(
    () => getEndpointDetail(namespace, service, name, kind, fromMs, toMs, tracesUid, envFilter || undefined),
    [namespace, service, name, kind, fromMs, toMs, tracesUid, envFilter],
    { skip: !name || !tracesUid }
  );
  // Code hotspots and the trace list wait until the endpoint's numbers have answered (10s at
  // most) and are scrolled to: their Tempo and profile queries would compete with the top's.
  const topSettled = useSettled(!!detail.data || !!detail.error || !name || !tracesUid);
  const [tracesRef, tracesVisible] = useInView('400px', topSettled);
  const detailStatus = useFetchStatus(detail);
  const detailUpdating = useDelayedFlag(detail.stale);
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
    { skip: !name || !tracesUid || !tracesVisible || (slowest && (detail.loading || detail.stale)) }
  );
  const shape = useTrafficShape(
    { namespace, service, name, kind, fromMs, toMs, tracesUid, environment: envFilter },
    !name
  );
  const week = useWeekComparison({ namespace, service, environment: envFilter, name, kind });

  const sel = useMemo(() => endpointSelectors(namespace, service, name, kind), [namespace, service, name, kind]);
  // When the endpoint's numbers come from span metrics (readsSpanMetrics) the charts are drawn
  // from its timeline, with no queries of their own; until it answers there are none. When it
  // answers from TraceQL after all, they run their own TraceQL queries. The latency
  // distribution then comes from the same answer.
  const fromSpanMetrics = readsSpanMetrics(fromMs, toMs, caps, capsLoading);
  const dd = detail.data;
  const timeline = fromSpanMetrics && dd?.source === 'spanmetrics' ? dd.timeline : undefined;
  // Last week's lines, once the numbers have answered, over their window and step.
  const stepMs = timeline ? dd?.metricsStepMs : undefined;
  const windowEnd = timeline ? timelineEnd(timeline) : 0;
  const lastWeek = useFetch<LastWeekTimeline>(
    () => getLastWeek(namespace, service, fromMs, windowEnd, stepMs ?? 0, envFilter || undefined, { name, kind }),
    [namespace, service, name, kind, fromMs, windowEnd, stepMs, envFilter],
    { skip: !timeline || !stepMs || !name || detail.stale }
  );
  const lastWeekData = lastWeek.stale ? undefined : (lastWeek.data ?? undefined);
  const longInput = useMemo<LongRangeSceneInput | undefined>(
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
            lastWeek: lastWeekData,
            loading: detailUpdating,
          }
        : undefined,
    [
      timeline,
      service,
      from,
      to,
      dd?.statusCodesFrom,
      dd?.versionsFrom,
      dd?.downstreams,
      dd?.traceFrom,
      dd?.traceTo,
      lastWeekData,
      detailUpdating,
    ]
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
  // The service's deploys and other changes, marked on every chart.
  const mark = useDeployMarkers(namespace, service, envFilter || undefined);
  // Span-metric scenes: built once per endpoint, every new answer put into them in place.
  const longId = tracesUid && name ? `long|${namespace}|${service}|${kind}|${name}|${envFilter}` : null;
  const longSummary = useStableScene(
    longId,
    longInput,
    (i) => withExplain(mark(buildLongSummaryScene(i)), explain),
    updateLongSummaryScene
  );
  const longVersions = useStableScene(
    longId,
    longInput,
    (i) => withExplain(mark(buildLongVersionScene(i)), explain),
    updateLongVersionScene
  );
  // TraceQL scenes (no span metrics): their own queries, so Grafana shows their loading.
  const traceql = Boolean(tracesUid) && Boolean(name) && !waitForDetail && !longInput;
  const shortSummary = useMemo(
    () =>
      traceql && week.ready
        ? withExplain(
            mark(buildSummaryScene({ sel, tracesUid, service, from, to, comparison: week.comparison, windowMs })),
            explain
          )
        : null,
    [sel, tracesUid, service, from, to, week, traceql, windowMs, explain, mark]
  );
  const shortVersions = useMemo(
    () => (traceql ? withExplain(mark(buildVersionScene({ sel, tracesUid, service, from, to })), explain) : null),
    [sel, tracesUid, service, from, to, traceql, explain, mark]
  );
  // The TraceQL charts run their own queries: they follow a refresh of a relative range. The
  // span-metric ones take the new window with the detail's new answer.
  useSceneTimeSync(shortSummary, fromMs, toMs);
  useSceneTimeSync(shortVersions, fromMs, toMs);
  const summaryScene = longInput ? longSummary : shortSummary;
  const versionScene = longInput ? longVersions : shortVersions;
  const shapeStatus = useFetchStatus(shape);

  const openService = (svc: string) => appNavigate(`services/_/${encodeURIComponent(svc)}`);
  const openDependency = (address: string) =>
    appNavigate(`dependencies/${encodeURIComponent(address)}`, envFilter ? { environment: envFilter } : undefined);

  const d = detail.data;

  return (
    <div className={styles.page}>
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
      <Dimmed when={detailStatus}>
        <PageNote text={spanMetricsNote(d, fromMs)} />
      </Dimmed>

      <Dimmed when={detailStatus}>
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
      </Dimmed>
      <WeekChange shape={shape.data} status={shapeStatus} />

      <Section title="Endpoint summary" icon="chart-line" status={detailStatus}>
        <ChangesBar
          namespace={namespace}
          service={service}
          environment={envFilter || undefined}
          fromMs={fromMs}
          toMs={toMs}
        />
        {summaryScene && <summaryScene.Component model={summaryScene} />}
      </Section>

      <TrafficShapeSections
        shape={shape}
        latency={timeline ? dd?.latency : undefined}
        latencyLoading={fromSpanMetrics === true && !dd && detail.loading}
        latencyStatus={detailStatus}
      />

      <Section title="Dependencies" icon="sitemap" status={detailStatus}>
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

      <LoadWhenVisible ready={topSettled}>
        <CodeHotspots
          namespace={namespace}
          service={service}
          fromMs={fromMs}
          toMs={toMs}
          environment={envFilter || undefined}
          scope="endpoint"
        />
      </LoadWhenVisible>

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

      <Section title="Errors" icon="bug" status={detailStatus}>
        {d ? (
          <>
            <StatusErrors rows={d.errorsByStatus ?? []} since={d.statusCodesFrom} />
            <ErrorGroups groups={d.errors} />
          </>
        ) : (
          <SectionLoading loading={detail.loading} />
        )}
      </Section>

      <Section title="Deployments" icon="code-branch" status={detailStatus}>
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

      <Section title="Span summary" icon="list-ul" status={detailStatus}>
        {d ? (
          <SpanSummary downstream={d.spansDownstream} upstream={d.spansUpstream} />
        ) : (
          <SectionLoading loading={detail.loading} />
        )}
      </Section>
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
