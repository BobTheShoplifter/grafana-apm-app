import React, { useMemo, useSyncExternalStore } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Button, useStyles2 } from '@grafana/ui';
import { ChangeRef, loadedChanges, openChangesAt, subscribeChangeLoads } from '../../pages/endpoint/changeMarkers';
import { ChangeLegend } from './ChangeLegend';
import { countByKind } from './changeRows';

interface Props extends ChangeRef {
  fromMs: number;
  toMs: number;
}

/**
 * Above a page's charts: a toggle per kind of change the charts mark (with how many), and a
 * button that opens the "What changed" list. The counts come from the charts' own load of the
 * changes, once it is in; the bar asks for nothing itself.
 */
export function ChangesBar({ namespace, service, environment, fromMs, toMs }: Props) {
  const styles = useStyles2(getStyles);
  const ref = useMemo(() => ({ namespace, service, environment }), [namespace, service, environment]);
  const resp = useSyncExternalStore(subscribeChangeLoads, () => loadedChanges(ref, fromMs, toMs));
  // What the charts mark: the service's own changes and its nodes', deploys included.
  const kinds = useMemo(() => countByKind((resp?.changes ?? []).filter((c) => c.scope !== 'namespace')), [resp]);
  return (
    <div className={styles.bar}>
      <span className={styles.label}>Changes</span>
      {resp && kinds.length > 0 && <ChangeLegend kinds={kinds} />}
      {resp && kinds.length === 0 && <span className={styles.muted}>None marked in this window</span>}
      <Button
        size="sm"
        variant="secondary"
        fill="text"
        icon="history-alt"
        tooltip="Everything that changed around a moment, nearest first. Or click a point on a chart."
        onClick={() => openChangesAt(Math.min(toMs, Date.now()))}
      >
        What changed
      </Button>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  bar: css`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(1)};
  `,
  label: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
});
