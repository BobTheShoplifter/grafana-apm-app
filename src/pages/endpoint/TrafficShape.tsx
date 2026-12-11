import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Alert, useStyles2 } from '@grafana/ui';
import {
  LatencyDistribution,
  TrafficShapeParams,
  TrafficShapeResponse,
  WeekOverWeek,
  getTrafficShape,
} from '../../api/trafficShape';
import { useFetch } from '../../utils/useFetch';
import { LatencyHistogram } from './LatencyHistogram';
import { PodsTable, outlierSummary } from './PodsTable';
import { Section, SectionLoading, SectionStatus, StatusLabel, useFetchStatus } from './Section';
import { formatMs } from './format';

type TrafficShapeFetch = ReturnType<typeof useFetch<TrafficShapeResponse>>;

/**
 * Loads a page's traffic shape (requests per pod, latency distribution, same time last week)
 * on its own, so the page's other numbers do not wait for it.
 */
export function useTrafficShape(p: TrafficShapeParams, skip = false): TrafficShapeFetch {
  return useFetch<TrafficShapeResponse>(
    () => getTrafficShape(p),
    [p.namespace, p.service, p.name, p.kind, p.fromMs, p.toMs, p.tracesUid, p.environment],
    { skip: skip || !p.tracesUid || !p.service }
  );
}

/** "+12%", "−4%", or "" when there is nothing to compare with. */
export function percentChange(now: number, before: number): string {
  if (!(before > 0)) {
    return '';
  }
  const pct = Math.round(((now - before) / before) * 100);
  return pct === 0 ? '±0%' : pct > 0 ? `+${pct}%` : `−${Math.abs(pct)}%`;
}

/** The week comparison in one line of parts; pure, for tests. Empty when there is nothing to say. */
export function weekChangeParts(week: WeekOverWeek | undefined): string[] {
  if (!week) {
    return [];
  }
  if (week.failed) {
    return ['the metrics store did not answer'];
  }
  const t = week.thisWeek;
  const l = week.lastWeek;
  if (week.partial) {
    const pct = Math.round(l.coverage * 100);
    return [
      pct > 0 ? `data for only ${pct}% of that window, so no comparison` : 'no data for that window, so no comparison',
    ];
  }
  if (!(l.requests > 0)) {
    return ['no requests then'];
  }
  const with_ = (change: string, text: string) => (change ? `${text} (${change})` : text);
  return [
    with_(
      percentChange(t.requests, l.requests),
      `requests ${Math.round(l.requests).toLocaleString()} → ${Math.round(t.requests).toLocaleString()}`
    ),
    `error rate ${l.errorRate.toFixed(2)}% → ${t.errorRate.toFixed(2)}%`,
    with_(percentChange(t.p95Ms, l.p95Ms), `p95 ${formatMs(l.p95Ms)} → ${formatMs(t.p95Ms)}`),
  ];
}

/** One line under a page's numbers: the window against the same window a week earlier. */
export function WeekChange({ shape, status }: { shape: TrafficShapeResponse | null; status?: SectionStatus }) {
  const styles = useStyles2(getStyles);
  const parts = weekChangeParts(shape?.week);
  if (parts.length === 0) {
    return null;
  }
  return (
    <div
      className={status ? `${styles.week} ${styles.dim}` : styles.week}
      title="Both weeks from span metrics, so the p95 here can differ a little from the exact p95 above."
      aria-busy={status === 'updating'}
    >
      <span className={styles.weekLabel}>Same time last week, from span metrics:</span> {parts.join(' · ')}
      {status && (
        <>
          {' '}
          <StatusLabel status={status} />
        </>
      )}
    </div>
  );
}

/**
 * The latency distribution and the pods, as two sections of a service or endpoint page. Over a
 * long window `latency` is the overview's distribution from span metrics (every request in the
 * window), and the pods cover the traces of its last 24 hours.
 */
export function TrafficShapeSections({
  shape,
  latency,
  latencyLoading,
  latencyStatus,
}: {
  shape: TrafficShapeFetch;
  latency?: LatencyDistribution;
  latencyLoading?: boolean;
  /** The status of `latency` when it comes from the page's overview (useFetchStatus). */
  latencyStatus?: SectionStatus;
}) {
  const styles = useStyles2(getStyles);
  const status = useFetchStatus(shape);
  const d = shape.data;
  const podsHours = d?.podsFrom && d.podsTo ? Math.round((d.podsTo - d.podsFrom) / 3600_000) : 0;
  const podsWindow = podsHours ? ` (last ${podsHours} h of traces)` : '';
  const loading = <SectionLoading loading={shape.loading} />;
  const missing = (d?.incomplete ?? []).filter((s) => s !== 'last week');
  const summary = d ? outlierSummary(d.pods) : null;

  const problems = (
    <>
      {shape.error && (
        <Alert severity="error" title="Could not load these numbers">
          {shape.error}
          {d ? ' The numbers below are from the previous load.' : ''}
        </Alert>
      )}
      {d?.mode === 'unavailable' && <p className={styles.muted}>{d.note || 'TraceQL metrics are unavailable.'}</p>}
      {missing.length > 0 && (
        <Alert severity="warning" title="Some numbers are missing">
          No answer in time for: {missing.join(', ')}. Reload to try again, or pick a shorter time range.
        </Alert>
      )}
    </>
  );

  return (
    <>
      <Section title="Latency distribution" icon="graph-bar" status={latency ? latencyStatus : status}>
        {problems}
        {latency ? (
          <LatencyHistogram distribution={latency} fromSpanMetrics />
        ) : latencyLoading ? (
          <SectionLoading loading />
        ) : d ? (
          d.mode === 'traceql' && (
            <LatencyHistogram
              distribution={d.latency}
              part={podsHours ? `the last ${podsHours} h of traces` : undefined}
            />
          )
        ) : (
          loading
        )}
      </Section>
      <Section
        title={`Pods${podsWindow}`}
        icon="cube"
        status={status}
        right={summary ? <span className={styles.flag}>{summary}</span> : undefined}
      >
        {d ? d.mode === 'traceql' && <PodsTable pods={d.pods} /> : loading}
      </Section>
    </>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  week: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    font-variant-numeric: tabular-nums;
    padding: ${theme.spacing(0, 0.5, 1)};
  `,
  dim: css`
    opacity: 0.6;
  `,
  weekLabel: css`
    color: ${theme.colors.text.primary};
  `,
  flag: css`
    color: ${theme.colors.warning.text};
    font-size: ${theme.typography.bodySmall.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
});
