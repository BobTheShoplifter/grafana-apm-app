import React, { useEffect, useMemo, useState } from 'react';
import { useStyles2, Alert, LinkButton, Icon, LoadingPlaceholder } from '@grafana/ui';
import { GrafanaTheme2 } from '@grafana/data';
import { css } from '@emotion/css';
import {
  SceneFlexLayout,
  SceneFlexItem,
  SceneTimeRange,
  SceneVariableSet,
  CustomVariable,
  VariableValueSelectors,
  EmbeddedScene,
  SceneReactObject,
  behaviors,
} from '@grafana/scenes';
import { DashboardCursorSync } from '@grafana/schema';
import { getFrontendMetrics } from '../../api/client';
import { usePluginDatasources, usePluginLabelOverrides } from '../../utils/datasources';
import { useTimeRange } from '../../utils/timeRange';
import { useFetch } from '../../utils/useFetch';
import { useSceneTimeSync } from '../../utils/useSceneTimeSync';
import { sanitizeLabelValue } from '../../utils/sanitize';
import { apmDocs, APM_SDK_REPO_URL } from '../../utils/docsLinks';
import { otel } from '../../otelconfig';
import { buildDeployAnnotationsLayer } from '../buildServiceScene';
import { ExceptionDrawer } from './frontend/components/ExceptionDrawer';
import { ReplaySessions } from './frontend/replay/ReplaySessions';
import { useExceptionDrawerState } from './frontend/useExceptionDrawer';
import { getWindowVitals } from './frontend/windowVitals';

import {
  WebVitalsBullets,
  histogramFilter,
  buildInsightsSection,
  buildTrendsSection,
  buildPerPageSection,
  buildErrorsSection,
  buildBrowserBreakdownSection,
  buildTrafficSection,
  type FrontendSceneContext,
} from './frontend';
import { buildAttributionSection } from './frontend/attribution';

interface FrontendTabProps {
  service: string;
  namespace: string;
  environment?: string;
  /**
   * Whether this is the tab on screen. Visited tabs stay mounted (hidden), and the Issues and
   * Frontend tabs both open the drawer from `issueId`: only the active one renders it, so one
   * drawer opens, and none over another tab.
   */
  active?: boolean;
}

export function FrontendTab({ service, namespace, environment, active = true }: FrontendTabProps) {
  const styles = useStyles2(getStyles);
  const [available, setAvailable] = useState<boolean | null>(null);
  const [hasLoki, setHasLoki] = useState<boolean>(false);
  const ds = usePluginDatasources(environment || undefined);
  const { from, to, fromMs, toMs } = useTimeRange();
  // Shared with the Issues tab (#69 P1/P10) — an issueId deep link opens the
  // drawer identically on both tabs.
  const {
    drawerHashes,
    drawerLoading,
    source: drawerSource,
    selectedGroupTitle,
    selectedIssueType,
    selectedIssueId,
    selectedHash,
    selectedSessionId,
    setSelectedSessionId,
    closeDrawer,
  } = useExceptionDrawerState(namespace, service, environment);

  useEffect(() => {
    let cancelled = false;

    getFrontendMetrics(namespace, service, environment || undefined)
      .then((r) => {
        if (cancelled) {
          return;
        }
        setAvailable(r.available);
        setHasLoki(r.hasLoki ?? false);
      })
      .catch(() => {
        if (!cancelled) {
          setAvailable(false);
          setHasLoki(false);
        }
      });

    return () => {
      cancelled = true;
      setAvailable(null);
      setHasLoki(false);
    };
  }, [service, namespace, environment]);

  // The bullets and the "no measurements" note follow the time picker; the probe above only
  // says whether the app is instrumented (over its own 6h).
  const vitalsFilter = histogramFilter(
    sanitizeLabelValue(service),
    environment ? sanitizeLabelValue(environment) : undefined
  );
  const windowVitals = useFetch<Record<string, number>>(
    () => getWindowVitals(ds.metricsUid, vitalsFilter, fromMs, toMs),
    [ds.metricsUid, vitalsFilter, fromMs, toMs],
    { skip: !available }
  );

  if (available === null) {
    return <LoadingPlaceholder text="Checking for browser telemetry..." />;
  }

  if (!available) {
    return <SetupPlaceholder namespace={namespace} service={service} />;
  }

  const vitals = windowVitals.data && Object.keys(windowVitals.data).length > 0 ? windowVitals.data : undefined;
  const noRecentData = !windowVitals.loading && !windowVitals.error && !vitals;

  return (
    <div className={styles.container}>
      {noRecentData && (
        <Alert severity="info" title="No recent measurements">
          This service is instrumented but has no browser telemetry in the current time range. Try widening the time
          range or wait for new traffic.
        </Alert>
      )}
      {vitals && <WebVitalsBullets vitals={vitals} />}
      <FrontendPanels
        service={service}
        namespace={namespace}
        environment={environment}
        hasLoki={hasLoki}
        from={from}
        to={to}
      />
      {active && (drawerLoading || (drawerHashes && drawerHashes.length > 0) || drawerSource === 'server') && (
        <ExceptionDrawer
          key={selectedIssueId || selectedHash}
          hashes={drawerHashes ?? []}
          source={drawerSource}
          resolving={drawerLoading}
          title={selectedGroupTitle}
          issueType={selectedIssueType}
          service={service}
          namespace={namespace}
          environment={environment}
          logsUid={ds.logsUid}
          selectedSessionId={selectedSessionId}
          onSessionChange={setSelectedSessionId}
          onClose={closeDrawer}
        />
      )}
    </div>
  );
}

// ========================================================================
// Frontend Panels — Mimir-first layout with optional Loki enrichment.
// All core metrics (vitals, ratings, traffic) come from Mimir histograms.
// Loki adds per-page breakdowns, full error messages, and session data.
// ========================================================================

function FrontendPanels({
  service,
  namespace,
  environment,
  hasLoki,
  from,
  to,
}: {
  service: string;
  namespace: string;
  environment?: string;
  from: string;
  to: string;
  hasLoki: boolean;
}) {
  const ds = usePluginDatasources(environment || undefined);
  const labelOverrides = usePluginLabelOverrides();

  const ah = otel.alloyHistogram;
  const svcFilter = histogramFilter(
    sanitizeLabelValue(service),
    environment ? sanitizeLabelValue(environment) : undefined
  );

  const scene = useMemo(() => {
    const ctx: FrontendSceneContext = {
      metricsDs: { uid: ds.metricsUid },
      logsDs: { uid: ds.logsUid },
      service,
      namespace,
      environment,
      svcFilter,
      hasLoki,
      ah,
      clusterFilter: !ds.isLogsEnvSpecific && environment ? environment : undefined,
      clusterLabel: labelOverrides.deploymentEnvLabel,
    };

    // Build sections — core metrics always render, Loki enrichment is optional
    const insightsRow = buildInsightsSection(ctx);
    const trendsRow = buildTrendsSection(ctx);
    const perPageTable = buildPerPageSection(ctx);
    const errorsRow = buildErrorsSection(ctx);
    const browserBreakdownRow = buildBrowserBreakdownSection(ctx);
    const attributionRow = buildAttributionSection(ctx);
    const trafficRow = buildTrafficSection(ctx);

    // Session replays. Rendered only when a Loki datasource is configured, because the
    // recordings live there and the list query has nowhere to go without one.
    const replayRow = ds.logsUid
      ? new SceneFlexItem({
          body: new SceneReactObject({
            reactNode: (
              <ReplaySessions
                logsUid={ds.logsUid}
                service={service}
                environment={environment || undefined}
                environmentLabel={labelOverrides?.deploymentEnvLabel}
              />
            ),
          }),
        })
      : null;

    // Browser filter variable
    const browserVar = new CustomVariable({
      name: 'browser',
      label: 'Browser',
      isMulti: false,
      includeAll: true,
      allValue: '.*',
      query: 'Chrome,Firefox,Safari,Edge,Opera,Samsung Internet',
      value: '$__all',
    });

    return new EmbeddedScene({
      // Synced to the shared URL time range (was hardcoded now-1h, which left
      // scene panels and the drawer/issues table querying different windows).
      $timeRange: new SceneTimeRange({ from, to }),
      // Deploy markers (#64): annotation layer inherited by all child panels.
      $data: buildDeployAnnotationsLayer(service, environment),
      $variables: new SceneVariableSet({ variables: [browserVar] }),
      $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
      // Global header owns time controls; the browser variable stays.
      controls: [new VariableValueSelectors({})],
      body: new SceneFlexLayout({
        direction: 'column',
        children: [
          insightsRow,
          // Vitals-first (#69 P6): the tab's primary question is "is the UX
          // healthy?" — issues stays as one compact browser-scoped row (full
          // triage moved to the Issues tab) so the trends below aren't pushed
          // down by a tall table.
          errorsRow,
          ...(replayRow ? [replayRow] : []),
          trendsRow,
          // Web-vitals attribution: which LCP element / interaction / layout
          // shift is responsible — right after the vitals trends they explain.
          ...(attributionRow ? [attributionRow] : []),
          ...(perPageTable ? [perPageTable] : []),
          ...(browserBreakdownRow ? [browserBreakdownRow] : []),
          trafficRow,
        ],
      }),
    });
  }, [ds, service, namespace, environment, svcFilter, ah, hasLoki, labelOverrides, from, to]);
  // Header refresh of a relative range re-resolves fromMs/toMs while the raw
  // strings stay put — re-query the live scene instead of rebuilding it.
  const { fromMs, toMs } = useTimeRange();
  useSceneTimeSync(scene, fromMs, toMs);

  return <scene.Component model={scene} />;
}

function SetupPlaceholder({ namespace, service }: { namespace: string; service: string }) {
  const styles = useStyles2(getStyles);

  return (
    <div className={styles.container}>
      <Alert severity="info" title="Frontend Observability">
        <p>
          No browser telemetry data found for{' '}
          <strong>
            {namespace}/{service}
          </strong>
          .
        </p>
        <p>
          Instrument your web application with{' '}
          <a href="https://grafana.com/docs/faro-web-sdk/latest/" target="_blank" rel="noopener noreferrer">
            Grafana Faro Web SDK
          </a>{' '}
          or the{' '}
          <a
            href="https://opentelemetry.io/docs/languages/js/getting-started/browser/"
            target="_blank"
            rel="noopener noreferrer"
          >
            OpenTelemetry Browser SDK
          </a>{' '}
          to collect Web Vitals, JS errors, and page load data.
        </p>
      </Alert>

      <div className={styles.features}>
        <h4 className={styles.featuresTitle}>
          <Icon name="info-circle" /> What you&apos;ll see with frontend instrumentation
        </h4>
        <div className={styles.featureGrid}>
          <FeatureCard
            icon="dashboard"
            title="Core Web Vitals"
            description="LCP, FCP, CLS, INP, TTFB — real user experience metrics"
          />
          <FeatureCard
            icon="bug"
            title="JavaScript Errors"
            description="Error rates, stack traces, and error grouping"
          />
          <FeatureCard
            icon="clock-nine"
            title="Page Load Performance"
            description="Navigation timing and time-to-interactive"
          />
          <FeatureCard
            icon="gf-traces"
            title="Frontend Traces"
            description="Distributed traces from browser → backend"
          />
        </div>
      </div>

      <div className={styles.setupLinks}>
        <LinkButton href={apmDocs.trackFrontendErrors()} target="_blank" variant="primary" icon="book" size="sm">
          Track frontend errors with Nais APM
        </LinkButton>
        <LinkButton href={APM_SDK_REPO_URL} target="_blank" variant="secondary" icon="github" size="sm">
          @nais/apm SDK
        </LinkButton>
        <LinkButton
          href="https://grafana.com/docs/faro-web-sdk/latest/tutorials/quick-start-browser/"
          target="_blank"
          variant="secondary"
          icon="external-link-alt"
          size="sm"
        >
          Faro Quick Start Guide
        </LinkButton>
      </div>
    </div>
  );
}

function FeatureCard({ icon, title, description }: { icon: string; title: string; description: string }) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.card}>
      <Icon name={icon as any} size="lg" className={styles.cardIcon} />
      <div>
        <div className={styles.cardTitle}>{title}</div>
        <div className={styles.cardDescription}>{description}</div>
      </div>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(3)};
  `,
  setupLinks: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
  `,
  features: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1.5)};
    max-width: 800px;
  `,
  featuresTitle: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    font-size: ${theme.typography.h5.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    color: ${theme.colors.text.primary};
    margin: 0;
  `,
  featureGrid: css`
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: ${theme.spacing(2)};
    @media (max-width: 600px) {
      grid-template-columns: 1fr;
    }
  `,
  card: css`
    display: flex;
    gap: ${theme.spacing(1.5)};
    padding: ${theme.spacing(2)};
    background: ${theme.colors.background.secondary};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
  `,
  cardIcon: css`
    color: ${theme.colors.text.secondary};
    flex-shrink: 0;
    margin-top: 2px;
  `,
  cardTitle: css`
    font-weight: ${theme.typography.fontWeightMedium};
    margin-bottom: 4px;
  `,
  cardDescription: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
  `,
});
