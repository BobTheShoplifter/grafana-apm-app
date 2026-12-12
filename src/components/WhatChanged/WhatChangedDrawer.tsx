import React, { useMemo, useState } from 'react';
import { css, cx } from '@emotion/css';
import { scrollWideTables } from '../ScrollWideTables';
import { GrafanaTheme2, dateTimeFormat, dateTimeParse } from '@grafana/data';
import { Alert, Drawer, InlineSwitch, Input, LoadingPlaceholder, RadioButtonGroup, useStyles2 } from '@grafana/ui';
import { useSearchParams } from 'react-router-dom';
import { TrackedChangesResponse, getNamespaceChanges, getServiceChanges } from '../../api/whatChanged';
import { CHANGES_AT_PARAM, useHiddenChangeKinds } from '../../pages/endpoint/changeMarkers';
import { useFetch } from '../../utils/useFetch';
import { useUrlParams } from '../../utils/useUrlState';
import { ChangeLegend } from './ChangeLegend';
import { ChangeList, ChangeSourcesNote } from './ChangeList';
import { changeTimeLabel, countByKind, filterChanges } from './changeRows';

interface Props {
  namespace: string;
  /** The service; without one, the whole namespace. */
  service?: string;
  environment?: string;
}

/** How far around the picked moment to look, each side. */
const WINDOWS = [
  { label: '±15m', value: 15 * 60 },
  { label: '±30m', value: 30 * 60 },
  { label: '±1h', value: 3600 },
  { label: '±6h', value: 6 * 3600 },
];

const INPUT_FORMAT = 'YYYY-MM-DDTHH:mm';

/** The picked moment from the URL (unix ms), or undefined. */
export function parseChangesAt(raw: string | null): number | undefined {
  if (!raw || !/^\d{10,14}$/.test(raw)) {
    return undefined;
  }
  const ms = Number(raw);
  return ms > 0 ? ms : undefined;
}

/**
 * "What changed" around a moment: opened by the `changesAt` URL param (a click on a chart's
 * point, or the "What changed" button), so Back closes it and a copied link opens it again.
 * Lists every change to the service, its namespace and its pods' nodes, nearest first.
 */
export function WhatChangedDrawer(props: Props) {
  const [searchParams] = useSearchParams();
  const atMs = parseChangesAt(searchParams.get(CHANGES_AT_PARAM));
  if (atMs === undefined) {
    return null;
  }
  return <WhatChangedContent {...props} atMs={atMs} />;
}

function WhatChangedContent({ namespace, service, environment, atMs }: Props & { atMs: number }) {
  const styles = useStyles2(getStyles);
  const updateParams = useUrlParams();
  const [windowSec, setWindowSec] = useState(30 * 60);
  const [includeNamespace, setIncludeNamespace] = useState(true);
  const hidden = useHiddenChangeKinds();
  // Nothing after the drawer opened can have changed yet.
  const [openedAt] = useState(() => Date.now());
  // The minute, so a click anywhere in it asks for the same window.
  const at = Math.floor(atMs / 60_000) * 60_000;
  const fromMs = at - windowSec * 1000;
  const toMs = Math.max(fromMs + 60_000, Math.min(at + windowSec * 1000 + 60_000, openedAt));
  const res = useFetch<TrackedChangesResponse>(
    () =>
      service
        ? getServiceChanges(namespace, service, fromMs, toMs, environment)
        : getNamespaceChanges(namespace, fromMs, toMs, environment),
    [namespace, service, environment, fromMs, toMs]
  );
  const close = () => updateParams({ [CHANGES_AT_PARAM]: null });
  const pick = (value: string) => {
    const t = dateTimeParse(value, { format: INPUT_FORMAT });
    if (t.isValid()) {
      updateParams({ [CHANGES_AT_PARAM]: String(t.valueOf()) }, { replace: true });
    }
  };

  const d = res.data;
  const inScope = useMemo(
    () => (d ? filterChanges(d.changes, new Set(), includeNamespace) : []),
    [d, includeNamespace]
  );
  const shown = useMemo(() => filterChanges(inScope, hidden), [inScope, hidden]);
  const hiddenCount = inScope.length - shown.length;
  const subject = service ?? `namespace ${namespace}`;

  return (
    <Drawer
      title="What changed"
      subtitle={`Around ${changeTimeLabel(at / 1000)}, ${subject}: deploys, rollouts, scaling, restarts, nodes, events, config`}
      onClose={close}
      closeOnMaskClick={true}
      size="md"
    >
      <div className={cx(styles.body, scrollWideTables)}>
        <div className={styles.controls}>
          <label className={styles.field}>
            <span className={styles.muted}>Around</span>
            <Input
              type="datetime-local"
              aria-label="Moment to look around"
              value={dateTimeFormat(at, { format: INPUT_FORMAT })}
              onChange={(e) => pick(e.currentTarget.value)}
              width={26}
            />
          </label>
          <RadioButtonGroup size="sm" value={windowSec} onChange={(v) => setWindowSec(v)} options={WINDOWS} />
          {service && (
            <InlineSwitch
              label="Namespace-wide"
              showLabel
              value={includeNamespace}
              onChange={(e) => setIncludeNamespace(e.currentTarget.checked)}
            />
          )}
        </div>
        {res.loading && !d && <LoadingPlaceholder text="Looking for changes…" />}
        {res.error && (
          <Alert severity="error" title="Could not load the changes">
            {res.error}
          </Alert>
        )}
        {d && (
          <>
            {inScope.length > 0 && <ChangeLegend kinds={countByKind(inScope)} />}
            <ChangeList
              changes={shown}
              atSec={at / 1000}
              emptyText={
                hiddenCount > 0
                  ? `No changes shown: ${hiddenCount} hidden by the legend.`
                  : 'Nothing changed in this window. Try a wider one.'
              }
            />
            <ChangeSourcesNote
              sources={d.sources}
              incomplete={d.incomplete}
              eventsFrom={d.eventsFrom}
              eventsTruncated={d.eventsTruncated}
            />
          </>
        )}
      </div>
    </Drawer>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  body: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1.5)};
  `,
  controls: css`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(1.5)};
  `,
  field: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    margin: 0;
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
});
