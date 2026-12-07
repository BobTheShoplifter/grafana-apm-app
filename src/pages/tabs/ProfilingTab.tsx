import React, { useMemo } from 'react';
import { Button, Combobox, useStyles2 } from '@grafana/ui';
import { GrafanaTheme2 } from '@grafana/data';
import { css } from '@emotion/css';
import {
  SceneTimeRange,
  SceneQueryRunner,
  EmbeddedScene,
  SceneFlexLayout,
  SceneFlexItem,
  PanelBuilders,
} from '@grafana/scenes';
import { sanitizeLabelValue } from '../../utils/sanitize';
import { useTimeRange } from '../../utils/timeRange';
import { useSceneTimeSync } from '../../utils/useSceneTimeSync';
import {
  FALLBACK_PROFILE_TYPES,
  PYROSCOPE_DS_TYPE,
  nativeWorkHint,
  useProfileTypes,
} from '../../components/Profiles/profileTypes';

interface ProfilingTabProps {
  service: string;
  namespace: string;
  /** UID of the detected Pyroscope datasource (caps.pyroscope.uid). The tab is
   * only mounted when this is set, so it is always a real UID here. */
  pyroscopeUid: string;
  /** Pyroscope conventionally labels services under `service_name`; overridable
   * for parity with the app's label config. */
  serviceNameLabel?: string;
}

// The profile type list, its labels and the preferred pick live in components/Profiles/
// profileTypes.ts, shared with the request profile and the code hotspots views.

/**
 * ProfilingTab renders continuous-profiling views for a service from a
 * Pyroscope datasource: a samples-over-time series and a flame graph for the
 * selected profile type (CPU or memory). It is only reachable when the backend
 * /capabilities probe reports `pyroscope.available` — production has no
 * Pyroscope today, so in practice the tab is hidden entirely.
 *
 * Follow-up (both Tempo + Pyroscope present): span→profile links — Tempo trace
 * spans carry a pyroscope profile id that deep-links into a span-scoped flame
 * graph (the datasource's `spanSelector` query field). Not built here because
 * production runs neither datasource in tandem yet.
 */
export function ProfilingTab({ service, pyroscopeUid, serviceNameLabel = 'service_name' }: ProfilingTabProps) {
  const styles = useStyles2(getStyles);
  // Resolved timestamps drive the scene window AND bust the memo on a global
  // time-picker refresh (from/to strings stay relative but fromMs/toMs
  // re-resolve), so the scene rebuilds and re-queries the fresh window.
  const { fromMs, toMs } = useTimeRange();

  // Ask the datasource which profile types THIS service has, rather than assuming.
  const {
    options: profileTypes,
    value: profileType,
    setValue: setProfileType,
  } = useProfileTypes(pyroscopeUid, `{${serviceNameLabel}="${sanitizeLabelValue(service)}"}`, fromMs, toMs);

  const processCpu = profileType.startsWith('wall:')
    ? nativeWorkHint(
        profileTypes.map((o) => o.value),
        profileType
      )
    : null;

  const scene = useMemo(() => {
    const timeRange = new SceneTimeRange({
      from: new Date(fromMs).toISOString(),
      to: new Date(toMs).toISOString(),
    });

    const labelSelector = `{${serviceNameLabel}="${sanitizeLabelValue(service)}"}`;
    const datasource = { uid: pyroscopeUid, type: PYROSCOPE_DS_TYPE };

    // Two query runners against the same datasource: `metrics` yields the
    // time-series of samples, `profile` yields the flame graph. profileTypeId +
    // labelSelector are the datasource's required query fields.
    const metricsQuery = new SceneQueryRunner({
      datasource,
      queries: [
        {
          refId: 'A',
          queryType: 'metrics',
          profileTypeId: profileType,
          labelSelector,
          groupBy: [],
        },
      ],
    });

    const profileQuery = new SceneQueryRunner({
      datasource,
      queries: [
        {
          refId: 'A',
          queryType: 'profile',
          profileTypeId: profileType,
          labelSelector,
          groupBy: [],
          maxNodes: 16384,
        },
      ],
    });

    return new EmbeddedScene({
      $timeRange: timeRange,
      controls: [],
      body: new SceneFlexLayout({
        direction: 'column',
        children: [
          new SceneFlexItem({
            minHeight: 160,
            maxHeight: 220,
            body: PanelBuilders.timeseries().setTitle('Profile samples over time').setData(metricsQuery).build(),
          }),
          new SceneFlexItem({
            minHeight: 500,
            body: PanelBuilders.flamegraph().setTitle(`Flame graph — ${service}`).setData(profileQuery).build(),
          }),
        ],
      }),
    });
  }, [service, pyroscopeUid, serviceNameLabel, profileType, fromMs, toMs]);

  // Follow the global header time range: rebuilds on from/to string changes,
  // this re-resolves relative ranges in place on a refresh tick.
  useSceneTimeSync(scene, fromMs, toMs);

  return (
    <div className={styles.wrapper}>
      <div className={styles.controls}>
        <label className={styles.label}>Profile type:</label>
        <Combobox
          options={profileTypes}
          value={profileType}
          onChange={(v) => setProfileType(v?.value ?? FALLBACK_PROFILE_TYPES[0].value)}
          width={32}
        />
        {processCpu && (
          <span className={styles.label}>
            A wall profile shows native work as one frame (&quot;:Non JS threads activity&quot;);{' '}
            <Button size="sm" variant="secondary" fill="text" onClick={() => setProfileType(processCpu)}>
              process_cpu
            </Button>{' '}
            breaks it down.
          </span>
        )}
      </div>
      <div className={styles.sceneWrapper}>
        <scene.Component model={scene} />
      </div>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  wrapper: css`
    display: flex;
    flex-direction: column;
    flex: 1;
    min-height: 0;
  `,
  controls: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1.5)};
    margin-bottom: ${theme.spacing(2)};
    flex-wrap: wrap;
  `,
  label: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  sceneWrapper: css`
    flex: 1;
    min-height: 0;
    overflow: auto;
  `,
});
