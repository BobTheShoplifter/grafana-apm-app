import React, { useState } from 'react';
import { css, cx } from '@emotion/css';
import { scrollWideTables } from '../../../components/ScrollWideTables';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { Alert, Badge, Drawer, LoadingPlaceholder, RadioButtonGroup, useStyles2 } from '@grafana/ui';
import { useSearchParams } from 'react-router-dom';
import { EndpointKind } from '../../../api/client';
import { DeploymentComparison, EndpointChange, ErrorTypeChange, getDeploymentComparison } from '../../../api/changes';
import { formatRate } from '../../../utils/format';
import { useFetch } from '../../../utils/useFetch';
import { useUrlParams } from '../../../utils/useUrlState';
import { formatMs, timeAgo } from '../../endpoint/format';
import { DEPLOY_COMPARE_PARAM, shortDeployVersion } from './changeLinks';
import { CodeChanges } from './CodeChanges';

interface Props {
  service: string;
  namespace: string;
  environment?: string;
  tracesUid: string;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
}

const WINDOWS = [
  { label: '15m', value: 900 },
  { label: '1h', value: 3600 },
  { label: '6h', value: 21600 },
  { label: '24h', value: 86400 },
];

/**
 * A deploy, before against after, like an APM tool's deployment tracking: opened by the
 * `deploy` URL param (a version), so Back closes it and a copied link opens it again.
 */
export function DeploymentCompareDrawer(props: Props) {
  const [searchParams] = useSearchParams();
  const version = (searchParams.get(DEPLOY_COMPARE_PARAM) ?? '').trim();
  if (!version || version.length > 256) {
    return null;
  }
  // Keyed on the version: another version starts again at the default window.
  return <DeploymentCompareContent key={version} {...props} version={version} />;
}

function DeploymentCompareContent({
  service,
  namespace,
  environment,
  tracesUid,
  onOpenEndpoint,
  version,
}: Props & { version: string }) {
  const styles = useStyles2(getStyles);
  const updateParams = useUrlParams();
  const [windowSec, setWindowSec] = useState(3600);
  const cmp = useFetch<DeploymentComparison>(
    () => getDeploymentComparison(namespace, service, version, windowSec, tracesUid, environment || undefined),
    [namespace, service, version, windowSec, tracesUid, environment]
  );
  const close = () => updateParams({ [DEPLOY_COMPARE_PARAM]: null });
  const d = cmp.data;

  return (
    <Drawer
      title={`Deployment ${shortDeployVersion(version)}`}
      subtitle={d?.deployedAt ? deploySubtitle(d) : 'Before and after the deploy'}
      onClose={close}
      closeOnMaskClick={true}
      size="lg"
    >
      <div className={cx(styles.body, scrollWideTables)}>
        <div className={styles.controls}>
          <span className={styles.muted}>Compare each side over</span>
          <RadioButtonGroup size="sm" value={windowSec} onChange={(v) => setWindowSec(v)} options={WINDOWS} />
        </div>
        {cmp.loading && !d && <LoadingPlaceholder text="Comparing before and after the deploy…" />}
        {cmp.error && (
          <Alert severity="error" title="Could not compare the deploy">
            {cmp.error}
          </Alert>
        )}
        {/* Opening an endpoint leaves the page; Back returns here with the drawer open. */}
        {d && <DeploymentComparisonView data={d} onOpenEndpoint={onOpenEndpoint} />}
        {d?.mode === 'ok' && (
          <CodeChanges namespace={namespace} service={service} environment={environment} comparison={d} />
        )}
      </div>
    </Drawer>
  );
}

function deploySubtitle(d: DeploymentComparison): string {
  const when = `Deployed ${dateTimeFormat(d.deployedAt!, { format: 'MMM D, HH:mm' })} (${timeAgo(d.deployedAt!)})`;
  return d.previous ? `${when}, replacing ${shortDeployVersion(d.previous)}` : when;
}

/** "1h", "15m", "1h 30m". */
export function windowLabel(sec: number): string {
  const h = Math.floor(sec / 3600);
  const m = Math.round((sec % 3600) / 60);
  return [h && `${h}h`, m && `${m}m`].filter(Boolean).join(' ') || '0m';
}

/** The comparison itself, without the drawer. */
export function DeploymentComparisonView({
  data,
  onOpenEndpoint,
}: {
  data: DeploymentComparison;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
}) {
  const styles = useStyles2(getStyles);
  if (data.mode !== 'ok') {
    return (
      <Alert severity="info" title="Nothing to compare">
        {data.note || 'This deploy cannot be compared.'}
      </Alert>
    );
  }
  const w = windowLabel(data.windowSec ?? 0);
  const b = data.before;
  const a = data.after;
  const share = Math.round(data.versionShare * 100);
  return (
    <>
      {data.incomplete && data.incomplete.length > 0 && (
        <Alert severity="warning" title="Some numbers are missing">
          No answer for: {data.incomplete.join(', ')}. Those show as 0 here. Close and open again to retry.
        </Alert>
      )}
      <p className={styles.muted}>
        Every request in the {w} before the deploy against the {w} after it.
        {share < 95 &&
          ` ${shortDeployVersion(data.version)} served ${share}% of the requests after it; the rest still went to older versions.`}
      </p>
      <table className={styles.table}>
        <thead>
          <tr>
            <th />
            <th className={styles.num}>{w} before</th>
            <th className={styles.num}>{w} after</th>
            <th className={styles.num}>Change</th>
          </tr>
        </thead>
        <tbody>
          <StatRow
            label="Requests"
            before={formatRate(b.rate)}
            after={formatRate(a.rate)}
            change={relativeChange(b.rate, a.rate)}
          />
          <StatRow
            label="Error rate"
            before={pct(b.errorRate)}
            after={pct(a.errorRate)}
            change={pointsChange(b.errorRate, a.errorRate)}
            tone={tone(a.errorRate - b.errorRate, 1)}
          />
          {(['p50Ms', 'p95Ms', 'p99Ms'] as const).map((k) => (
            <StatRow
              key={k}
              label={k.slice(0, 3)}
              before={formatMs(b[k])}
              after={formatMs(a[k])}
              change={relativeChange(b[k], a[k])}
              tone={latencyTone(b[k], a[k])}
            />
          ))}
        </tbody>
      </table>

      <h4 className={styles.heading}>Endpoints that got worse</h4>
      <EndpointChanges
        rows={data.regressions}
        empty="No endpoint got clearly slower or more error-prone."
        onOpen={onOpenEndpoint}
      />
      <h4 className={styles.heading}>Endpoints that got better</h4>
      <EndpointChanges
        rows={data.improvements}
        empty="No endpoint got clearly faster or less error-prone."
        onOpen={onOpenEndpoint}
      />

      <h4 className={styles.heading}>Error types after the deploy</h4>
      {!data.errorTypesChecked ? (
        <p className={styles.muted}>The traces do not reach back before the deploy, so error types are not compared.</p>
      ) : (
        <ErrorTypes rows={data.errorTypes} />
      )}
    </>
  );
}

type Tone = 'worse' | 'better' | undefined;

function StatRow({
  label,
  before,
  after,
  change,
  tone,
}: {
  label: string;
  before: string;
  after: string;
  change: string;
  tone?: Tone;
}) {
  const styles = useStyles2(getStyles);
  return (
    <tr>
      <td>{label}</td>
      <td className={styles.num}>{before}</td>
      <td className={styles.num}>{after}</td>
      <td className={cx(styles.num, tone === 'worse' && styles.worse, tone === 'better' && styles.better)}>{change}</td>
    </tr>
  );
}

function pct(v: number): string {
  return `${v.toFixed(2)}%`;
}

/** "+42%", "-12%", "3.1×", "no change". */
export function relativeChange(before: number, after: number): string {
  if (before <= 0) {
    return after > 0 ? 'new' : 'no change';
  }
  const ratio = after / before;
  if (ratio >= 2) {
    return `${ratio.toFixed(1)}×`;
  }
  const p = Math.round((ratio - 1) * 100);
  return p === 0 ? 'no change' : `${p > 0 ? '+' : ''}${p}%`;
}

/** "+3.90 pts". */
export function pointsChange(before: number, after: number): string {
  const d = after - before;
  return Math.abs(d) < 0.005 ? 'no change' : `${d > 0 ? '+' : ''}${d.toFixed(2)} pts`;
}

function tone(delta: number, threshold: number): Tone {
  if (delta >= threshold) {
    return 'worse';
  }
  return delta <= -threshold ? 'better' : undefined;
}

/** Latency moves count when they are both 25% and 20 ms. */
function latencyTone(before: number, after: number): Tone {
  if (before <= 0 || after <= 0) {
    return undefined;
  }
  if (after - before >= 20 && after / before >= 1.25) {
    return 'worse';
  }
  return before - after >= 20 && before / after >= 1.25 ? 'better' : undefined;
}

function EndpointChanges({
  rows,
  empty,
  onOpen,
}: {
  rows: EndpointChange[];
  empty: string;
  onOpen?: (spanName: string, kind: EndpointKind) => void;
}) {
  const styles = useStyles2(getStyles);
  if (rows.length === 0) {
    return <p className={styles.muted}>{empty}</p>;
  }
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Endpoint</th>
          <th className={styles.num}>Requests</th>
          <th className={styles.num}>Error rate</th>
          <th className={styles.num}>p95</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => {
          const open = onOpen ? () => onOpen(r.name, r.kind === 'consumer' ? 'consumer' : 'server') : undefined;
          return (
            <tr key={`${r.name}|${r.kind}`} className={open ? styles.clickable : undefined} onClick={open}>
              <td className={cx(styles.mono, open && styles.link)} title={r.name}>
                {r.name}
              </td>
              <td className={styles.num}>
                {Math.round(r.beforeRequests).toLocaleString()} → {Math.round(r.afterRequests).toLocaleString()}
              </td>
              <td className={cx(styles.num, toneClass(styles, tone(r.afterErrorRate - r.beforeErrorRate, 1)))}>
                {pct(r.beforeErrorRate)} → {pct(r.afterErrorRate)}
              </td>
              <td className={cx(styles.num, toneClass(styles, latencyTone(r.beforeP95Ms, r.afterP95Ms)))}>
                {formatMs(r.beforeP95Ms)} → {formatMs(r.afterP95Ms)}
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

function toneClass(styles: ReturnType<typeof getStyles>, t: Tone): string | undefined {
  if (t === 'worse') {
    return styles.worse;
  }
  return t === 'better' ? styles.better : undefined;
}

function ErrorTypes({ rows }: { rows: ErrorTypeChange[] }) {
  const styles = useStyles2(getStyles);
  if (rows.length === 0) {
    return <p className={styles.muted}>No new error types, and none that grew sharply.</p>;
  }
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Error</th>
          <th>Mostly in</th>
          <th className={styles.num}>Before</th>
          <th className={styles.num}>After</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => (
          <tr key={r.type}>
            <td>
              <span className={styles.errorType}>{r.type}</span>
              {r.new && <Badge text="New" color="red" className={styles.badge} />}
            </td>
            <td className={styles.mono} title={r.where}>
              {r.where || '-'}
            </td>
            <td className={styles.num}>{Math.round(r.before).toLocaleString()}</td>
            <td className={styles.num}>{Math.round(r.after).toLocaleString()}</td>
          </tr>
        ))}
      </tbody>
    </table>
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
    align-items: center;
    gap: ${theme.spacing(1)};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    margin: 0;
  `,
  heading: css`
    margin: ${theme.spacing(1, 0, 0)};
    font-size: ${theme.typography.h5.fontSize};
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
  num: css`
    text-align: right !important;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  `,
  worse: css`
    color: ${theme.colors.error.text};
  `,
  better: css`
    color: ${theme.colors.success.text};
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    max-width: 360px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  clickable: css`
    cursor: pointer;
    &:hover {
      background: ${theme.colors.action.hover};
    }
  `,
  link: css`
    color: ${theme.colors.text.link};
  `,
  errorType: css`
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  badge: css`
    margin-left: ${theme.spacing(1)};
  `,
});
