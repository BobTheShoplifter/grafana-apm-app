import React, { useMemo } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Alert, LoadingPlaceholder, useStyles2 } from '@grafana/ui';
import { getRuntimeTimeline, RuntimeTimelineResponse } from '../../../api/client';
import { useFetch } from '../../../utils/useFetch';
import { useTimeRange } from '../../../utils/timeRange';
import { buildTimelineScene, timelineCharts } from './runtimeTimelineScene';

interface Props {
  service: string;
  namespace: string;
  environment?: string;
}

const RUNTIME_TITLES: Record<string, string> = {
  nodejs: 'Node.js runtime',
  jvm: 'JVM runtime',
  go: 'Go runtime',
};

/**
 * The service's runtime and containers over the page's time range, so a latency spike in the
 * summary can be matched to a GC pause, a blocked event loop, throttling, a restart or a deploy.
 * Shows only what the service emits.
 */
export function RuntimeTimeline({ service, namespace, environment }: Props) {
  const styles = useStyles2(getStyles);
  const { from, to, fromMs, toMs } = useTimeRange();
  const { data, loading, error } = useFetch<RuntimeTimelineResponse>(
    () => getRuntimeTimeline(namespace, service, fromMs, toMs, environment),
    [namespace, service, fromMs, toMs, environment]
  );

  const charts = useMemo(() => (data ? timelineCharts(data) : []), [data]);
  const step = data?.step ?? 60;
  const deployRef = useMemo(() => ({ namespace, service, environment }), [namespace, service, environment]);
  const runtimeScene = useMemo(
    () => buildTimelineScene(charts, 'runtime', from, to, step, deployRef),
    [charts, from, to, step, deployRef]
  );
  const infraScene = useMemo(
    () => buildTimelineScene(charts, 'infrastructure', from, to, step, deployRef),
    [charts, from, to, step, deployRef]
  );

  if (loading && !data) {
    return <LoadingPlaceholder text="Loading runtime and infrastructure over time…" />;
  }

  return (
    <div className={styles.container}>
      {error && (
        <Alert severity="error" title="Could not load the charts over time">
          {error}
        </Alert>
      )}
      {data?.incomplete && data.incomplete.length > 0 && (
        <Alert severity="warning" title="Some charts are missing">
          The metrics store did not answer for: {data.incomplete.join(', ')}. Reload to try again, or pick a shorter
          time range.
        </Alert>
      )}
      {runtimeScene && (
        <div>
          <h4 className={styles.heading}>{RUNTIME_TITLES[data?.runtime ?? ''] ?? 'Runtime'}</h4>
          <runtimeScene.Component model={runtimeScene} />
        </div>
      )}
      {infraScene && (
        <div>
          <h4 className={styles.heading}>Containers</h4>
          <infraScene.Component model={infraScene} />
        </div>
      )}
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(2)};
    margin-bottom: ${theme.spacing(3)};
  `,
  heading: css`
    font-size: ${theme.typography.h5.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    color: ${theme.colors.text.secondary};
    margin: 0 0 ${theme.spacing(1)} 0;
  `,
});
