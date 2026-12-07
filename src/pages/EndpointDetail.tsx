import React, { useMemo, useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { css } from '@emotion/css';
import { GrafanaTheme2, PageLayoutType } from '@grafana/data';
import { PluginPage } from '@grafana/runtime';
import { Alert, Badge, Icon, IconButton, LoadingPlaceholder, RadioButtonGroup, useStyles2 } from '@grafana/ui';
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
import { sanitizeParam, useAppNavigate } from '../utils/navigation';
import { useFetch } from '../utils/useFetch';
import { useTimeRange } from '../utils/timeRange';
import { DependencyMap } from './endpoint/DependencyMap';
import { DownstreamTable, ErrorGroups, SpanSummary, VersionsTable } from './endpoint/EndpointTables';
import { RecentTraces, TraceScatter } from './endpoint/TraceViews';
import { buildSummaryScene, buildVersionScene, endpointSelectors } from './endpoint/endpointScene';
import { formatMs } from './endpoint/format';

function Section({
  title,
  icon,
  right,
  children,
}: {
  title: string;
  icon: React.ComponentProps<typeof Icon>['name'];
  right?: React.ReactNode;
  children: React.ReactNode;
}) {
  const styles = useStyles2(getStyles);
  const [open, setOpen] = useState(true);
  return (
    <section className={styles.section}>
      <div className={styles.sectionHead}>
        <IconButton
          name={open ? 'angle-down' : 'angle-right'}
          onClick={() => setOpen(!open)}
          tooltip={open ? 'Collapse' : 'Expand'}
        />
        <Icon name={icon} className={styles.sectionIcon} />
        <h3 className={styles.sectionTitle}>{title}</h3>
        <div className={styles.sectionRight}>{right}</div>
      </div>
      {open && <div className={styles.sectionBody}>{children}</div>}
    </section>
  );
}

/** Shown in a section while the endpoint's tables are computed (every span, so it can take a while). */
function SectionLoading({ loading }: { loading: boolean }) {
  return loading ? <LoadingPlaceholder text="Counting every request in the window…" /> : null;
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

/** "GET /v1/users/:id" → ["GET", "/v1/users/:id"]. */
function splitMethod(name: string): [string, string] {
  const m = name.match(/^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+(.+)$/);
  return m ? [m[1], m[2]] : ['', name];
}

/**
 * One endpoint of a service in detail: what an APM tool's resource page shows. Charts and
 * tables come from TraceQL metrics over every span in the window; the scatter and the
 * newest-requests list are samples, as everywhere else.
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
  const { caps } = useCapabilities();
  const tracesUid = ds.tracesUid ?? '';
  const [traceStatus, setTraceStatus] = useState<'' | 'error'>('');

  const detail = useFetch<EndpointDetailResponse>(
    () => getEndpointDetail(namespace, service, name, kind, fromMs, toMs, tracesUid),
    [namespace, service, name, kind, fromMs, toMs, tracesUid],
    { skip: !name || !tracesUid }
  );
  const traces = useFetch<EndpointTracesResponse>(
    () => getEndpointTraces(namespace, service, name, kind, fromMs, toMs, tracesUid, traceStatus || undefined),
    [namespace, service, name, kind, fromMs, toMs, tracesUid, traceStatus],
    { skip: !name || !tracesUid }
  );

  const sel = useMemo(() => endpointSelectors(namespace, service, name, kind), [namespace, service, name, kind]);
  const summaryScene = useMemo(
    () => (tracesUid && name ? buildSummaryScene({ sel, tracesUid, service, from, to }) : null),
    [sel, tracesUid, service, name, from, to]
  );
  const versionScene = useMemo(
    () => (tracesUid && name ? buildVersionScene({ sel, tracesUid, service, from, to }) : null),
    [sel, tracesUid, service, name, from, to]
  );

  const serviceHref = `services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}`;
  const goService = () => appNavigate(serviceHref, envFilter ? { environment: envFilter } : undefined);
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

        <div className={styles.stats}>
          {detail.loading && !d ? (
            <LoadingPlaceholder text="Loading endpoint…" />
          ) : d ? (
            <>
              <Stat label="Requests" value={formatRate(d.summary.rate)} />
              <Stat label="Errors" value={formatErrorRate(d.summary.errorRate)} error={d.summary.errorRate > 0} />
              <Stat label="p50" value={formatMs(d.summary.p50Ms)} />
              <Stat label="p95" value={formatMs(d.summary.p95Ms)} />
              <Stat label="p99" value={formatMs(d.summary.p99Ms)} />
              <Stat label="Total in window" value={Math.round(d.summary.requests).toLocaleString()} />
            </>
          ) : null}
        </div>

        <Section title="Endpoint summary" icon="chart-line">
          {summaryScene && <summaryScene.Component model={summaryScene} />}
        </Section>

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

        <Section
          title="Traces"
          icon="gf-traces"
          right={
            <RadioButtonGroup<'' | 'error'>
              size="sm"
              value={traceStatus}
              onChange={(v) => setTraceStatus(v === 'error' ? 'error' : '')}
              options={[
                { label: 'All', value: '' },
                { label: 'Errors', value: 'error' },
              ]}
            />
          }
        >
          {traces.loading && !traces.data && <LoadingPlaceholder text="Sampling traces…" />}
          {traces.data && (
            <>
              <TraceScatter points={traces.data.points} fromMs={fromMs} toMs={toMs} />
              {traces.data.traces.length > 0 ? (
                <RecentTraces rows={traces.data.traces} />
              ) : (
                <p className={styles.empty}>No requests in the window.</p>
              )}
            </>
          )}
        </Section>

        <Section title="Errors" icon="bug">
          {d ? <ErrorGroups groups={d.errors} /> : <SectionLoading loading={detail.loading} />}
        </Section>

        <Section title="Deployments" icon="code-branch">
          {versionScene && <versionScene.Component model={versionScene} />}
          {d ? <VersionsTable versions={d.versions} /> : <SectionLoading loading={detail.loading} />}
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
  section: css`
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.primary};
  `,
  sectionHead: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    padding: ${theme.spacing(1, 1.5)};
    border-bottom: 1px solid ${theme.colors.border.weak};
  `,
  sectionIcon: css`
    color: ${theme.colors.text.secondary};
  `,
  sectionTitle: css`
    margin: 0;
    font-size: ${theme.typography.h5.fontSize};
  `,
  sectionRight: css`
    margin-left: auto;
  `,
  sectionBody: css`
    padding: ${theme.spacing(1.5)};
  `,
  empty: css`
    color: ${theme.colors.text.secondary};
  `,
});

export default EndpointDetail;
