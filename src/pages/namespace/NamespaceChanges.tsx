import React, { useMemo } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Alert, Button, LoadingPlaceholder, useStyles2 } from '@grafana/ui';
import { TrackedChangesResponse, getNamespaceChanges } from '../../api/whatChanged';
import { ChangeLegend } from '../../components/WhatChanged/ChangeLegend';
import { ChangeList, ChangeSourcesNote } from '../../components/WhatChanged/ChangeList';
import { WhatChangedDrawer } from '../../components/WhatChanged/WhatChangedDrawer';
import { countByKind, filterChanges } from '../../components/WhatChanged/changeRows';
import { openChangesAt, useHiddenChangeKinds } from '../endpoint/changeMarkers';
import { getSectionStyles } from '../../utils/styles';
import { useFetch } from '../../utils/useFetch';

interface Props {
  namespace: string;
  fromMs: number;
  toMs: number;
  environment?: string;
  /** Waits for this before asking, so the page's own numbers come first. */
  ready: boolean;
}

/**
 * What changed in the namespace in the window, every workload's: deploys and config-only
 * rollouts, Rollout phases, scaling, restarts, node changes, Kubernetes Warning events, ConfigMap
 * edits and Argo CD syncs, newest first. "Look around a moment" lists them nearest to a moment.
 */
export function NamespaceChanges({ namespace, fromMs, toMs, environment, ready }: Props) {
  const styles = useStyles2(getStyles);
  const hidden = useHiddenChangeKinds();
  const res = useFetch<TrackedChangesResponse>(
    () => getNamespaceChanges(namespace, fromMs, toMs, environment),
    [namespace, fromMs, toMs, environment],
    { skip: !ready }
  );
  const d = res.data;
  const kinds = useMemo(() => countByKind(d?.changes ?? []), [d]);
  const shown = useMemo(() => filterChanges(d?.changes ?? [], hidden), [d, hidden]);

  return (
    <div className={styles.section}>
      <div className={styles.header}>
        <h3 className={styles.sectionTitle}>What changed</h3>
        <Button
          size="sm"
          variant="secondary"
          fill="text"
          icon="history-alt"
          tooltip="Everything that changed around a moment, nearest first"
          onClick={() => openChangesAt(Math.min(toMs, Date.now()))}
        >
          Look around a moment
        </Button>
      </div>
      <p className={styles.sectionSubtitle}>
        Deploys, rollouts, scaling, restarts, node and config changes in the namespace, newest first.
      </p>
      {res.loading && !d && <LoadingPlaceholder text="Looking for changes…" />}
      {res.error && (
        <Alert severity="warning" title="Could not load what changed">
          {res.error}
        </Alert>
      )}
      {d && (
        <div className={styles.panel}>
          {kinds.length > 0 && <ChangeLegend kinds={kinds} />}
          <ChangeList
            changes={shown}
            limit={15}
            emptyText={
              d.changes.length > 0
                ? 'Every change is hidden by the legend.'
                : 'Nothing changed in the namespace in this window.'
            }
          />
          <ChangeSourcesNote
            sources={d.sources}
            incomplete={d.incomplete}
            eventsFrom={d.eventsFrom}
            eventsTruncated={d.eventsTruncated}
          />
        </div>
      )}
      <WhatChangedDrawer namespace={namespace} environment={environment} />
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getSectionStyles(theme),
  header: css`
    display: flex;
    align-items: baseline;
    gap: ${theme.spacing(1)};
  `,
  panel: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
    background: ${theme.colors.background.secondary};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    padding: ${theme.spacing(1.5)};
  `,
});
