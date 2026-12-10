import React, { useMemo, useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Button, Combobox, LoadingPlaceholder, RadioButtonGroup, useStyles2 } from '@grafana/ui';
import {
  EmbeddedScene,
  PanelBuilders,
  SceneFlexItem,
  SceneFlexLayout,
  SceneQueryRunner,
  SceneTimeRange,
} from '@grafana/scenes';
import { ProfileFunction, ProfileHotspotsResponse, getProfileHotspots } from '../../api/profiles';
import { Section } from '../../pages/endpoint/Section';
import { usePluginDatasources } from '../../utils/datasources';
import { useAppNavigate } from '../../utils/navigation';
import { CodeVersion, anySourcePath, frameUrl, onlyCompiledPaths, profileFrameLocation } from '../../utils/sourceLinks';
import { useCodeVersions } from '../../utils/useCodeVersions';
import { useFetch } from '../../utils/useFetch';
import { CodeLocation } from '../CodeLink';
import { PYROSCOPE_DS_TYPE, nativeWorkHint, profileTypeLabel, usePyroscopeUid } from './profileTypes';

const ROWS = 15;

/** A profile value in its sample unit: CPU or wall time, bytes or a count. Pure, for tests. */
export function formatProfileValue(v: number, unit?: string): string {
  if (unit === 'nanoseconds') {
    if (v >= 1e9) {
      return `${(v / 1e9).toFixed(v >= 1e11 ? 0 : 1)} s`;
    }
    if (v >= 1e6) {
      return `${(v / 1e6).toFixed(0)} ms`;
    }
    return `${(v / 1e3).toFixed(0)} µs`;
  }
  if (unit === 'bytes') {
    if (v >= 2 ** 30) {
      return `${(v / 2 ** 30).toFixed(1)} GiB`;
    }
    if (v >= 2 ** 20) {
      return `${(v / 2 ** 20).toFixed(1)} MiB`;
    }
    return `${(v / 2 ** 10).toFixed(0)} KiB`;
  }
  return Math.round(v).toLocaleString('en-US');
}

/** Share of the total as a percentage string. */
export function profileShare(v: number, total: number): string {
  if (total <= 0) {
    return '0%';
  }
  const pct = (v / total) * 100;
  return `${pct < 0.1 && pct > 0 ? '<0.1' : pct.toFixed(pct < 10 ? 1 : 0)}%`;
}

interface Props {
  namespace: string;
  service: string;
  fromMs: number;
  toMs: number;
  environment?: string;
  /** "endpoint" adds that the numbers are the whole service's. */
  scope?: 'service' | 'endpoint';
}

/**
 * "Where the time goes in code": the service's top functions by self and total time in the
 * page's window, from continuous profiles, optionally for one deployed version. Renders nothing
 * without a Pyroscope datasource, or when the service has no profiles at all.
 */
export function CodeHotspots(props: Props) {
  const uid = usePyroscopeUid();
  if (!uid) {
    return null;
  }
  return <CodeHotspotsSection {...props} pyroscopeUid={uid} />;
}

function CodeHotspotsSection({
  namespace,
  service,
  fromMs,
  toMs,
  environment,
  scope = 'service',
  pyroscopeUid,
}: Props & { pyroscopeUid: string }) {
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const [version, setVersion] = useState('');
  const [profileType, setProfileType] = useState('');
  const [sortBy, setSortBy] = useState<'self' | 'total'>('self');
  const [showFlame, setShowFlame] = useState(false);

  const res = useFetch<ProfileHotspotsResponse>(
    () => getProfileHotspots(namespace, service, fromMs, toMs, { version, profileType, limit: ROWS }),
    [namespace, service, fromMs, toMs, version, profileType]
  );
  const d = res.data;
  const ds = usePluginDatasources(environment || undefined);

  // Functions open the source at the commit of the version they ran: the picked one, or the
  // only one in the window (several versions have several commits, and a line is one commit's).
  const codeVersion = version || (d?.versions.length === 1 ? d.versions[0] : '');
  const files = d ? profileFiles([...d.functions, ...d.byTotal]) : [];
  const codeByVersion = useCodeVersions(namespace, service, [codeVersion], {
    enabled: Boolean(codeVersion) && anySourcePath(files),
    fromMs,
    toMs,
    tracesUid: ds.tracesUid || undefined,
  });
  const code = codeVersion ? codeByVersion.get(codeVersion) : undefined;

  // A service that never pushed a profile gets no section, rather than an empty one on every page.
  if (d && d.available !== false && d.profileTypes.length === 0 && !version && !res.loading) {
    return null;
  }
  if (d && d.available === false) {
    return null;
  }

  const rows = d ? (sortBy === 'self' ? d.functions : d.byTotal) : [];
  const processCpu = d ? nativeWorkHint(d.profileTypes, d.profileType ?? '', [...d.functions, ...d.byTotal]) : null;
  const typeOptions = (d?.profileTypes ?? []).map((id) => ({ label: profileTypeLabel(id), value: id }));
  const versionOptions = [
    { label: 'All versions', value: '' },
    ...(d?.versions ?? []).map((v) => ({ label: v, value: v })),
  ];
  const openProfiling = () =>
    appNavigate(`services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}`, {
      tab: 'profiling',
      ...(environment ? { environment } : {}),
    });

  return (
    <Section
      title="Where the time goes in code"
      icon="fire"
      right={
        <div className={styles.controls}>
          {typeOptions.length > 0 && (
            <Combobox
              aria-label="Profile type"
              options={typeOptions}
              value={d?.profileType ?? ''}
              onChange={(v) => v && setProfileType(v.value)}
              width={22}
            />
          )}
          {(d?.versions.length ?? 0) > 0 && (
            <Combobox
              aria-label="Version"
              options={versionOptions}
              value={version}
              onChange={(v) => setVersion(v?.value ?? '')}
              width={22}
            />
          )}
          <RadioButtonGroup<'self' | 'total'>
            size="sm"
            value={sortBy}
            onChange={(v) => setSortBy(v === 'total' ? 'total' : 'self')}
            options={[
              { label: 'Self', value: 'self', description: "Time in the function's own code" },
              { label: 'Total', value: 'total', description: 'Including the functions it calls' },
            ]}
          />
        </div>
      }
    >
      <p className={styles.note}>
        {scope === 'endpoint'
          ? `The whole of ${service}, not only this endpoint: profiles are not tied to requests.`
          : `Every process of ${service} ${d?.from ? 'in the last 24 h of the window' : 'in the window'}.`}{' '}
        {scope === 'endpoint' && d?.from && <>Last 24 h of the window. </>}
        {d && d.total > 0 && d.idle > 0 && <>Idle: {profileShare(d.idle, d.total)}, left out. </>}
        {d && d.total > 0 && <>Percentages are of the total ({formatProfileValue(d.total, d.unit)}).</>}
      </p>
      {res.loading && !d && <LoadingPlaceholder text="Reading profiles…" />}
      {res.error && <p className={styles.note}>Could not read the profiles: {res.error}</p>}
      {d && d.total === 0 && <p className={styles.note}>{d.note || 'No samples in the window.'}</p>}
      {d && d.total > 0 && rows.length > 0 && (
        <HotspotsTable rows={rows} total={d.total} unit={d.unit} sortBy={sortBy} code={code} />
      )}
      {d && d.total > 0 && !codeVersion && (d.versions.length ?? 0) > 1 && anySourcePath(files) && (
        <p className={styles.note}>Pick a version to open the functions in the source at the commit it ran.</p>
      )}
      {d && d.total > 0 && onlyCompiledPaths(files) && (
        <p className={styles.note}>
          The functions point at compiled JavaScript (dist/), so they cannot open the source: give the Pyroscope Node
          SDK a source mapper (SourceMapper.create) and ship the source maps in the image.
        </p>
      )}
      {d && processCpu && (
        <p className={styles.note}>
          Native work shows as one frame here;{' '}
          <Button size="sm" variant="secondary" fill="text" onClick={() => setProfileType(processCpu)}>
            process_cpu
          </Button>{' '}
          breaks it down (GC, thread-pool work such as bcrypt or zlib, kernel).
        </p>
      )}
      <div className={styles.footer}>
        {d?.selector && d.profileType && (
          <Button
            size="sm"
            variant="secondary"
            icon={showFlame ? 'angle-up' : 'angle-down'}
            onClick={() => setShowFlame(!showFlame)}
          >
            {showFlame ? 'Hide flame graph' : 'Flame graph'}
          </Button>
        )}
        <Button size="sm" variant="secondary" fill="text" icon="arrow-right" onClick={openProfiling}>
          Profiling tab
        </Button>
      </div>
      {showFlame && d?.selector && d.profileType && (
        <InlineFlameGraph
          pyroscopeUid={pyroscopeUid}
          selector={d.selector}
          profileType={d.profileType}
          fromMs={d.from ?? fromMs}
          toMs={d.to ?? toMs}
        />
      )}
    </Section>
  );
}

/** The files of the profile frames that carry a path, for deciding whether they can link. */
export function profileFiles(rows: Array<{ name: string }>): string[] {
  return rows.flatMap((r) => {
    const loc = profileFrameLocation(r.name);
    return loc ? [loc.file] : [];
  });
}

export function HotspotsTable({
  rows,
  total,
  unit,
  sortBy,
  code,
}: {
  rows: ProfileFunction[];
  total: number;
  unit?: string;
  sortBy: 'self' | 'total';
  /** The code of the version the profiles are of: functions link to their file and line in it. */
  code?: CodeVersion;
}) {
  const styles = useStyles2(getStyles);
  const max = Math.max(1, ...rows.map((r) => (sortBy === 'self' ? r.self : r.total)));
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Function</th>
          <th className={styles.num}>Self</th>
          <th className={styles.num}>Total</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => {
          const v = sortBy === 'self' ? r.self : r.total;
          return (
            <tr key={r.name} title={r.name}>
              <td className={styles.fn}>
                <div className={styles.bar} style={{ width: `${(v / max) * 100}%` }} />
                <span className={styles.fnName}>{r.function}</span>
                {r.file && <FunctionFile row={r} code={code} className={styles.file} />}
              </td>
              <td className={styles.num}>
                {profileShare(r.self, total)} <span className={styles.abs}>{formatProfileValue(r.self, unit)}</span>
              </td>
              <td className={styles.num}>
                {profileShare(r.total, total)} <span className={styles.abs}>{formatProfileValue(r.total, unit)}</span>
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

/** The function's file and line, linked to the source when the version's code is known. */
export function FunctionFile({
  row,
  code,
  className,
}: {
  row: { name: string; file?: string };
  code?: CodeVersion;
  className?: string;
}) {
  const loc = profileFrameLocation(row.name);
  if (loc && code && frameUrl(loc.file, loc.line, code)) {
    return <CodeLocation file={loc.file} line={loc.line} code={code} className={className} />;
  }
  return <span className={className}>{row.file}</span>;
}

function InlineFlameGraph({
  pyroscopeUid,
  selector,
  profileType,
  fromMs,
  toMs,
}: {
  pyroscopeUid: string;
  selector: string;
  profileType: string;
  fromMs: number;
  toMs: number;
}) {
  const scene = useMemo(
    () =>
      new EmbeddedScene({
        $timeRange: new SceneTimeRange({ from: new Date(fromMs).toISOString(), to: new Date(toMs).toISOString() }),
        body: new SceneFlexLayout({
          direction: 'column',
          children: [
            new SceneFlexItem({
              minHeight: 460,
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
  return <scene.Component model={scene} />;
}

const getStyles = (theme: GrafanaTheme2) => ({
  controls: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    flex-wrap: wrap;
  `,
  note: css`
    margin: ${theme.spacing(0, 0, 1)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  footer: css`
    display: flex;
    gap: ${theme.spacing(1)};
    margin-top: ${theme.spacing(1)};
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
      padding: ${theme.spacing(0.5, 1)};
      border-bottom: 1px solid ${theme.colors.border.weak};
    }
  `,
  fn: css`
    position: relative;
    max-width: 0;
    width: 70%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  bar: css`
    position: absolute;
    left: 0;
    top: 2px;
    bottom: 2px;
    background: ${theme.colors.warning.transparent};
    border-radius: 2px;
    pointer-events: none;
  `,
  fnName: css`
    position: relative;
    font-family: ${theme.typography.fontFamilyMonospace};
  `,
  file: css`
    position: relative;
    margin-left: ${theme.spacing(1)};
    color: ${theme.colors.text.secondary};
    font-family: ${theme.typography.fontFamilyMonospace};
  `,
  num: css`
    text-align: right !important;
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  `,
  abs: css`
    color: ${theme.colors.text.secondary};
    margin-left: ${theme.spacing(0.5)};
  `,
});
