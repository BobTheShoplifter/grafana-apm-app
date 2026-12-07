import React, { useMemo } from 'react';
import { css } from '@emotion/css';
import { DataFrame, GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Combobox, LoadingPlaceholder, useStyles2 } from '@grafana/ui';
import {
  EmbeddedScene,
  PanelBuilders,
  SceneFlexItem,
  SceneFlexLayout,
  SceneQueryRunner,
  SceneTimeRange,
} from '@grafana/scenes';
import { PYROSCOPE_DS_TYPE, pyroscopeSelector, useProfileTypes } from './profileTypes';
import { RequestProfileTarget, profileTargetFromTrace, profileWindow } from './requestProfileTarget';

/**
 * The trace drawer's Profile tab: the flame graph of the process that served the request,
 * over the request's time, padded so the profiles it ran in are included.
 */
export function TraceProfileTab({
  pyroscopeUid,
  frame,
  spanId,
  loading,
}: {
  pyroscopeUid: string;
  /** The loaded trace (Tempo's trace frame), undefined while it loads. */
  frame?: DataFrame;
  spanId?: string;
  loading: boolean;
}) {
  const styles = useStyles2(getStyles);
  const target = useMemo(() => profileTargetFromTrace(frame, spanId), [frame, spanId]);
  if (target) {
    return <RequestProfile pyroscopeUid={pyroscopeUid} target={target} />;
  }
  if (loading) {
    return <LoadingPlaceholder text="Loading the trace…" />;
  }
  return (
    <p className={styles.note}>
      The profile is found by the request&apos;s service, pod and time, so it needs the trace to load.
    </p>
  );
}

export function RequestProfile({ pyroscopeUid, target }: { pyroscopeUid: string; target: RequestProfileTarget }) {
  const styles = useStyles2(getStyles);
  const { fromMs, toMs } = profileWindow(target.startMs, target.durationMs);
  // The pod pins the process. Without one (no k8s.pod.name on the span), the namespace keeps
  // other environments' pods of the same service out.
  const selector = pyroscopeSelector({
    service: target.service,
    pod: target.pod,
    namespace: target.pod ? undefined : target.namespace,
  });
  const types = useProfileTypes(pyroscopeUid, selector, fromMs, toMs);
  const profileType = types.value;

  const scene = useMemo(
    () =>
      new EmbeddedScene({
        $timeRange: new SceneTimeRange({ from: new Date(fromMs).toISOString(), to: new Date(toMs).toISOString() }),
        body: new SceneFlexLayout({
          direction: 'column',
          children: [
            new SceneFlexItem({
              minHeight: 480,
              body: PanelBuilders.flamegraph()
                .setTitle('')
                .setDisplayMode('transparent')
                .setData(
                  new SceneQueryRunner({
                    datasource: { uid: pyroscopeUid, type: PYROSCOPE_DS_TYPE },
                    queries: [
                      {
                        refId: 'A',
                        queryType: 'profile',
                        profileTypeId: profileType,
                        labelSelector: selector,
                        groupBy: [],
                        maxNodes: 16384,
                      },
                    ],
                  })
                )
                .build(),
            }),
          ],
        }),
      }),
    [pyroscopeUid, selector, profileType, fromMs, toMs]
  );

  const fmt = (ms: number) => dateTimeFormat(ms, { format: 'HH:mm:ss' });
  return (
    <div className={styles.wrap}>
      <div className={styles.head}>
        <p className={styles.note} data-testid="request-profile-note">
          Everything <strong>{target.service}</strong>
          {target.pod ? (
            <>
              {' '}
              did on pod <code>{target.pod}</code>
            </>
          ) : (
            ' did on all its pods'
          )}{' '}
          from {fmt(fromMs)} to {fmt(toMs)}, not only this request. Spans carry no profile id, so the profile cannot be
          narrowed to one request. Profiles arrive about once a minute, so the window reaches a minute either side of
          the request ({fmt(target.startMs)}, {formatDuration(target.durationMs)}).
        </p>
        <Combobox
          aria-label="Profile type"
          options={types.options}
          value={profileType}
          onChange={(v) => v && types.setValue(v.value)}
          width={28}
        />
      </div>
      <div className={styles.scene}>
        <scene.Component model={scene} />
      </div>
    </div>
  );
}

function formatDuration(ms: number): string {
  if (ms >= 1000) {
    return `${(ms / 1000).toFixed(2)} s`;
  }
  return `${ms.toFixed(ms < 10 ? 1 : 0)} ms`;
}

const getStyles = (theme: GrafanaTheme2) => ({
  wrap: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
    flex: 1;
    min-height: 0;
  `,
  head: css`
    display: flex;
    align-items: flex-start;
    gap: ${theme.spacing(2)};
    justify-content: space-between;
  `,
  note: css`
    margin: 0;
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    max-width: 80ch;
  `,
  scene: css`
    flex: 1;
    min-height: 480px;
  `,
});
