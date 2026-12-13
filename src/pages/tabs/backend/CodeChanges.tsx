import React, { useMemo, useState } from 'react';
import { css } from '@emotion/css';
import {
  DataFrame,
  FieldType,
  GrafanaTheme2,
  LoadingState,
  createDataFrame,
  dateTime,
  makeTimeRange,
} from '@grafana/data';
import { Alert, Button, LoadingPlaceholder, useStyles2 } from '@grafana/ui';
import {
  EmbeddedScene,
  PanelBuilders,
  SceneDataNode,
  SceneFlexItem,
  SceneFlexLayout,
  SceneTimeRange,
} from '@grafana/scenes';
import { DeploymentComparison } from '../../../api/changes';
import { ProfileDiffResponse, ProfileDiffTree, ProfileFunctionChange, getProfileDiff } from '../../../api/profiles';
import {
  FunctionFile,
  formatProfileValue,
  profileFiles,
  profileShare,
} from '../../../components/Profiles/CodeHotspots';
import { usePyroscopeUid } from '../../../components/Profiles/profileTypes';
import { usePluginDatasources } from '../../../utils/datasources';
import { CodeVersion, anySourcePath, onlyCompiledPaths } from '../../../utils/sourceLinks';
import { useCodeVersions } from '../../../utils/useCodeVersions';
import { useFetch } from '../../../utils/useFetch';
import { shortDeployVersion } from './changeLinks';

interface Props {
  namespace: string;
  service: string;
  environment?: string;
  comparison: DeploymentComparison;
}

/**
 * "What changed in the code": the new version's CPU profile against the previous version's,
 * over the same windows as the rest of the comparison, like an APM tool's profile comparison.
 * Asked only when opened (a Pyroscope diff is the heaviest query of the drawer); renders
 * nothing without a Pyroscope datasource.
 */
export function CodeChanges(props: Props) {
  const uid = usePyroscopeUid();
  if (!uid || !props.comparison.deployedAt || !props.comparison.windowSec) {
    return null;
  }
  return <CodeChangesSection {...props} />;
}

function CodeChangesSection({ namespace, service, environment, comparison: c }: Props) {
  const styles = useStyles2(getStyles);
  const [open, setOpen] = useState(false);
  const res = useFetch<ProfileDiffResponse>(
    () =>
      getProfileDiff(namespace, service, {
        version: c.version,
        previous: c.previous,
        deployedAtMs: c.deployedAt!,
        windowSec: c.windowSec!,
      }),
    [namespace, service, c.version, c.previous, c.deployedAt, c.windowSec],
    { skip: !open }
  );
  const d = res.data;

  return (
    <>
      <h4 className={styles.heading}>What changed in the code</h4>
      {!open ? (
        <div className={styles.row}>
          <span className={styles.muted}>
            The CPU profile after the deploy against before it: the functions that got more or less expensive.
          </span>
          <Button size="sm" variant="secondary" icon="fire" onClick={() => setOpen(true)}>
            Compare the profiles
          </Button>
        </div>
      ) : (
        <>
          {res.loading && !d && <LoadingPlaceholder text="Comparing the profiles…" />}
          {res.error && (
            <Alert severity="error" title="Could not compare the profiles">
              {res.error}
            </Alert>
          )}
          {d && <ProfileDiffView data={d} namespace={namespace} service={service} environment={environment} />}
        </>
      )}
    </>
  );
}

/** The comparison's result: what each side is, the functions that moved, the flame graph diff. */
export function ProfileDiffView({
  data: d,
  namespace,
  service,
  environment,
}: {
  data: ProfileDiffResponse;
  namespace: string;
  service: string;
  environment?: string;
}) {
  const styles = useStyles2(getStyles);
  const [showFlame, setShowFlame] = useState(false);
  const ds = usePluginDatasources(environment || undefined);
  const rows = [...(d.slower ?? []), ...(d.faster ?? [])];
  const files = profileFiles(rows);
  const versions = [d.after.version, d.before.version];
  const codeByVersion = useCodeVersions(namespace, service, versions, {
    enabled: anySourcePath(files),
    fromMs: d.before.from,
    toMs: d.after.to,
    tracesUid: ds.tracesUid || undefined,
  });
  // A function links at the commit of a side narrowed to its version: after the deploy while it
  // still runs there, else before.
  const codeFor = (f: ProfileFunctionChange): CodeVersion | undefined => {
    const v = f.totalAfter > 0 ? d.after.version : d.before.version;
    return v ? codeByVersion.get(v) : undefined;
  };

  if (!d.available || !d.profileType) {
    return <p className={styles.muted}>{d.note || 'No profiles to compare.'}</p>;
  }
  return (
    <>
      <p className={styles.muted}>
        {sideText('After', d.after)} against {sideText('before', d.before).toLowerCase()}. Shares are of the busy CPU
        time (idle left out), so more traffic or more pods does not make every function look slower.
      </p>
      {d.note && <p className={styles.muted}>{d.note}</p>}
      {d.before.busy > 0 && d.after.busy > 0 && (
        <>
          <ChangeTable
            title="Functions that got more expensive"
            rows={d.slower}
            data={d}
            codeFor={codeFor}
            empty="No function takes a clearly bigger share of the CPU than before."
          />
          {d.faster.length > 0 && (
            <ChangeTable title="Functions that got cheaper" rows={d.faster} data={d} codeFor={codeFor} empty="" />
          )}
        </>
      )}
      {onlyCompiledPaths(files) && (
        <p className={styles.muted}>
          The functions point at compiled JavaScript (dist/), so they cannot open the source: give the Pyroscope Node
          SDK a source mapper and ship the source maps in the image.
        </p>
      )}
      {d.tree && d.tree.levels.length > 0 && (
        <div>
          <Button
            size="sm"
            variant="secondary"
            icon={showFlame ? 'angle-up' : 'angle-down'}
            onClick={() => setShowFlame(!showFlame)}
          >
            {showFlame ? 'Hide the flame graph diff' : 'Flame graph diff'}
          </Button>
          {showFlame && <DiffFlameGraph tree={d.tree} unit={d.unit} from={d.after.from} to={d.after.to} />}
        </div>
      )}
    </>
  );
}

function sideText(label: string, s: ProfileDiffResponse['before']): string {
  return s.version ? `${label}: ${shortDeployVersion(s.version)}'s processes` : `${label}: every process in the window`;
}

function ChangeTable({
  title,
  rows,
  data: d,
  codeFor,
  empty,
}: {
  title: string;
  rows: ProfileFunctionChange[];
  data: ProfileDiffResponse;
  codeFor: (f: ProfileFunctionChange) => CodeVersion | undefined;
  empty: string;
}) {
  const styles = useStyles2(getStyles);
  if (rows.length === 0) {
    return empty ? <p className={styles.muted}>{empty}</p> : null;
  }
  const v = (n: number) => (n > 0 ? formatProfileValue(n, d.unit) : '–');
  return (
    <table className={styles.table} aria-label={title}>
      <thead>
        <tr>
          <th>{title}</th>
          <th className={styles.num}>Share of CPU</th>
          <th className={styles.num}>Self</th>
          <th className={styles.num}>Total</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((f) => (
          <tr key={f.name} title={f.name}>
            <td className={styles.fn}>
              <span className={styles.mono}>{f.function}</span>
              {f.file && <FunctionFile row={f} code={codeFor(f)} className={styles.file} />}
              {f.selfBefore === 0 && f.totalBefore === 0 && <span className={styles.newTag}>new</span>}
            </td>
            <td className={styles.num}>
              {profileShare(f.selfBefore, d.before.busy)} → {profileShare(f.selfAfter, d.after.busy)}
            </td>
            <td className={styles.num}>
              {v(f.selfBefore)} → {v(f.selfAfter)}
            </td>
            <td className={styles.num}>
              {v(f.totalBefore)} → {v(f.totalAfter)}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

/** Grafana's sample unit for a profile unit. */
function fieldUnit(unit?: string): string {
  switch (unit) {
    case 'nanoseconds':
      return 'ns';
    case 'bytes':
      return 'bytes';
    default:
      return 'short';
  }
}

/**
 * The merged tree as Grafana's flame graph takes a diff: depth-first rows with level, label,
 * value and self of both sides together, and valueRight and selfRight of the comparison
 * (after). Grafana reads the baseline as value - valueRight (and the totals likewise), while
 * the backend's tree keeps the two sides apart (values and self are the side before). Pure,
 * for tests.
 */
export function diffTreeFrame(tree: ProfileDiffTree, unit?: string): DataFrame {
  const config = { unit: fieldUnit(unit) };
  const both = (before: number[], after: number[]) => before.map((v, i) => v + (after[i] ?? 0));
  return createDataFrame({
    name: 'diff',
    meta: { preferredVisualisationType: 'flamegraph' },
    fields: [
      { name: 'level', type: FieldType.number, values: tree.levels },
      { name: 'label', type: FieldType.string, values: tree.labels.map((i) => tree.names[i] ?? '') },
      { name: 'value', type: FieldType.number, values: both(tree.values, tree.valuesRight), config },
      { name: 'self', type: FieldType.number, values: both(tree.self, tree.selfRight), config },
      { name: 'valueRight', type: FieldType.number, values: tree.valuesRight, config },
      { name: 'selfRight', type: FieldType.number, values: tree.selfRight, config },
    ],
  });
}

function DiffFlameGraph({ tree, unit, from, to }: { tree: ProfileDiffTree; unit?: string; from: number; to: number }) {
  const scene = useMemo(() => {
    const range = makeTimeRange(dateTime(from), dateTime(to));
    return new EmbeddedScene({
      $timeRange: new SceneTimeRange({ from: new Date(from).toISOString(), to: new Date(to).toISOString() }),
      body: new SceneFlexLayout({
        direction: 'column',
        children: [
          new SceneFlexItem({
            minHeight: 460,
            body: PanelBuilders.flamegraph()
              .setTitle('')
              .setDisplayMode('transparent')
              .setData(
                new SceneDataNode({
                  data: { series: [diffTreeFrame(tree, unit)], state: LoadingState.Done, timeRange: range },
                })
              )
              .build(),
          }),
        ],
      }),
    });
  }, [tree, unit, from, to]);
  return <scene.Component model={scene} />;
}

const getStyles = (theme: GrafanaTheme2) => ({
  heading: css`
    margin: ${theme.spacing(1, 0, 0)};
    font-size: ${theme.typography.h5.fontSize};
  `,
  row: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    flex-wrap: wrap;
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    margin: 0;
  `,
  table: css`
    width: 100%;
    border-collapse: collapse;
    font-size: ${theme.typography.bodySmall.fontSize};
    th {
      text-align: left;
      color: ${theme.colors.text.secondary};
      font-weight: ${theme.typography.fontWeightMedium};
      padding: ${theme.spacing(0.5, 1)};
      border-bottom: 1px solid ${theme.colors.border.medium};
    }
    td {
      padding: ${theme.spacing(0.75, 1)};
      border-bottom: 1px solid ${theme.colors.border.weak};
    }
  `,
  fn: css`
    max-width: 0;
    width: 55%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
  `,
  file: css`
    margin-left: ${theme.spacing(1)};
    color: ${theme.colors.text.secondary};
    font-family: ${theme.typography.fontFamilyMonospace};
  `,
  newTag: css`
    margin-left: ${theme.spacing(1)};
    color: ${theme.colors.warning.text};
  `,
  num: css`
    text-align: right !important;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
});
