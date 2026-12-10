import React, { useState } from 'react';
import { css, cx } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, BadgeColor, Icon, IconButton, LinkButton, TextLink, useStyles2 } from '@grafana/ui';
import type { ChangeFlag } from '../../api/changes';
import type { ReportEndpoint, ReportService, WeeklyReport } from '../../api/weeklyReport';
import { formatMs, shortVersion } from '../endpoint/format';
import {
  Delta,
  STATE_LABELS,
  endpointHref,
  errorRateDelta,
  flagChip,
  formatBudget,
  formatCount,
  formatPct,
  formatPercentile,
  latencyDelta,
  opensExpanded,
  requestsDelta,
  serviceHref,
  shortDay,
  shortDayHour,
} from './reportModel';

const STATE_COLORS: Record<ReportService['state'], BadgeColor> = {
  regressed: 'red',
  new: 'blue',
  improved: 'green',
  steady: 'darkgrey',
  quiet: 'darkgrey',
};

const STATE_ICONS = {
  regressed: 'arrow-up',
  new: 'plus-circle',
  improved: 'arrow-down',
  steady: 'minus',
  quiet: 'minus',
} as const;

interface Props {
  service: ReportService;
  report: WeeklyReport;
  /** The report is this one service's: everything open, no link to its own report. */
  single: boolean;
  /** Still reading the latency buckets: p95 and p99 are on their way. */
  latencyPending: boolean;
  /** Link to the service's own weekly report (namespace reports only). */
  serviceReportHref?: string;
}

/**
 * One service's week: a state chip and a chip per regression, then its numbers against last
 * week; a regressed service opens with what got worse (flags, endpoints, new error types),
 * its deploys and its error budget.
 */
export function ReportServiceCard({ service: s, report, single, latencyPending, serviceReportHref }: Props) {
  const styles = useStyles2(getStyles);
  // Null until the user toggles it: the report arrives in three reads and a service can turn
  // "Regressed" on a later one, so the default follows the latest state.
  const [toggled, setOpen] = useState<boolean | null>(null);
  const open = toggled ?? opensExpanded(s, single);
  const compared = report.compared && s.state !== 'new' && !s.note;
  const env = report.environment;
  const hasDetails =
    s.flags.length > 0 ||
    s.improvements.length > 0 ||
    s.endpoints.length > 0 ||
    s.improvedEndpoints.length > 0 ||
    s.newErrorTypes.length > 0 ||
    s.deploys.count > 0 ||
    s.budget.enoughData;
  return (
    <section className={cx(styles.card, styles[s.state])} aria-label={`${s.name}: ${STATE_LABELS[s.state]}`}>
      <div className={styles.head}>
        <Badge color={STATE_COLORS[s.state]} icon={STATE_ICONS[s.state]} text={STATE_LABELS[s.state]} />
        <TextLink href={serviceHref(s.namespace, s.name, env)} inline={false} className={styles.name}>
          {s.name}
        </TextLink>
        <div className={styles.chips}>
          {s.flags.map((f, i) => (
            <Badge
              key={`${f.kind}|${f.scope}|${f.endpoint ?? ''}|${f.errorType ?? ''}|${i}`}
              color={f.severity === 'critical' ? 'red' : f.severity === 'warning' ? 'orange' : 'blue'}
              icon={f.kind === 'new_error' ? 'bug' : f.kind === 'traffic' ? 'exchange-alt' : 'exclamation-triangle'}
              text={flagChip(f)}
              tooltip={`${f.title}: ${f.detail}`}
            />
          ))}
          {s.improvements.map((f) => (
            <Badge
              key={`better|${f.kind}`}
              color="green"
              icon="check"
              text={flagChip(f)}
              tooltip={`${f.title}: ${f.detail}`}
            />
          ))}
          {s.deploys.count > 0 && (
            <Badge
              color="purple"
              icon="code-branch"
              text={`${s.deploys.count} ${s.deploys.count === 1 ? 'deploy' : 'deploys'}`}
            />
          )}
          {s.budget.enoughData && s.budget.used > 1 && (
            <Badge
              color="red"
              icon="fire"
              text={`budget ${formatBudget(s.budget.used)}`}
              tooltip="Error budget used this period"
            />
          )}
        </div>
        {serviceReportHref && (
          <LinkButton
            href={serviceReportHref}
            icon="file-alt"
            size="sm"
            fill="text"
            variant="secondary"
            tooltip={`${s.name}'s own report`}
            aria-label={`${s.name}'s own report`}
          />
        )}
        {hasDetails && !single && (
          <IconButton
            name={open ? 'angle-up' : 'angle-down'}
            aria-label={open ? `Hide ${s.name} details` : `Show ${s.name} details`}
            aria-expanded={open}
            onClick={() => setOpen(!open)}
          />
        )}
      </div>

      <div className={styles.numbers}>
        <Stat
          label="Requests"
          value={formatCount(s.current.requests)}
          delta={compared ? requestsDelta(s.current, s.previous) : null}
        />
        <Stat
          label="Error rate"
          value={formatPct(s.current.errorRate)}
          delta={compared ? errorRateDelta(s.current, s.previous) : null}
          was={compared ? formatPct(s.previous.errorRate) : undefined}
        />
        {(['p95', 'p99'] as const).map((p) => {
          const cur = p === 'p95' ? s.current.p95Ms : s.current.p99Ms;
          const prev = p === 'p95' ? s.previous.p95Ms : s.previous.p99Ms;
          if (latencyPending) {
            return <Stat key={p} label={p} value="…" pending />;
          }
          if (!s.current.hasLatency) {
            return <Stat key={p} label={p} value="–" />;
          }
          const both = compared && s.previous.hasLatency;
          return (
            <Stat
              key={p}
              label={p}
              value={formatPercentile(cur, s.latencyCapMs)}
              delta={both ? latencyDelta(cur, prev) : null}
              was={both ? formatMs(prev) : undefined}
            />
          );
        })}
      </div>
      {s.note && <div className={styles.note}>{s.note}</div>}

      {open && hasDetails && (
        <div className={styles.details}>
          {(s.flags.length > 0 || s.improvements.length > 0) && (
            <ul className={styles.flagList}>
              {[...s.flags, ...s.improvements].map((f, i) => (
                <FlagLine key={`${f.kind}|${f.title}|${i}`} flag={f} />
              ))}
            </ul>
          )}
          {s.endpoints.length > 0 && (
            <EndpointList title="Endpoints that got worse" rows={s.endpoints} report={report} namespace={s.namespace} />
          )}
          {s.improvedEndpoints.length > 0 && (
            <EndpointList
              title="Endpoints that got better"
              rows={s.improvedEndpoints}
              report={report}
              namespace={s.namespace}
            />
          )}
          {s.newErrorTypes.length > 0 && (
            <div className={styles.detailRow}>
              <span className={styles.detailLabel}>New error types</span>
              <span>
                {s.newErrorTypes.map((e) => (
                  <span key={e.type} className={styles.item}>
                    <code>{e.type}</code> {formatCount(e.count)}×, first {shortDayHour(e.firstSeen)}
                  </span>
                ))}
              </span>
            </div>
          )}
          <div className={styles.detailRow}>
            <span className={styles.detailLabel}>Deploys</span>
            <span>
              {!s.deploys.known
                ? 'not known (the spans carry no version)'
                : s.deploys.count === 0
                  ? 'none'
                  : s.deploys.versions.map((v) => (
                      <span key={v.version} className={styles.item}>
                        <code>{shortVersion(v.version)}</code> {shortDay(v.firstSeen)}
                      </span>
                    ))}
              {s.deploys.count > s.deploys.versions.length &&
                ` and ${s.deploys.count - s.deploys.versions.length} more`}
            </span>
          </div>
          {s.budget.enoughData && (
            <div className={styles.detailRow}>
              <span className={styles.detailLabel}>Error budget</span>
              <span>
                <BudgetBar used={s.budget.used} />
                {formatBudget(s.budget.used)} used of a {formatTarget(s.budget.target)} target
                {compared && s.budget.previousEnoughData && ` (last week ${formatBudget(s.budget.previousUsed)})`}
              </span>
            </div>
          )}
        </div>
      )}
    </section>
  );
}

function formatTarget(t: number): string {
  return `${Math.round(t * 1e5) / 1e3}%`;
}

function Stat({
  label,
  value,
  delta,
  was,
  pending,
}: {
  label: string;
  value: string;
  delta?: Delta | null;
  was?: string;
  pending?: boolean;
}) {
  const styles = useStyles2(getStyles);
  return (
    <div
      className={styles.number}
      title={pending ? 'Reading the latency buckets…' : was ? `Last week: ${was}` : undefined}
    >
      <span className={styles.numberLabel}>{label}</span>
      <span className={cx(styles.numberValue, pending && styles.pending)}>{value}</span>
      {delta && (
        <span className={cx(styles.delta, styles[delta.trend])}>
          {delta.trend === 'worse' && <Icon name="arrow-up" size="xs" />}
          {delta.trend === 'better' && <Icon name="arrow-down" size="xs" />}
          {delta.text}
        </span>
      )}
    </div>
  );
}

function FlagLine({ flag: f }: { flag: ChangeFlag }) {
  const styles = useStyles2(getStyles);
  const icon = f.severity === 'info' ? 'check-circle' : f.kind === 'new_error' ? 'bug' : 'exclamation-triangle';
  return (
    <li className={styles.flagLine}>
      <Icon name={icon} className={styles[f.severity === 'info' ? 'better' : 'worse']} />
      <span>
        <strong>{f.title}</strong> <span className={styles.muted}>{f.detail}</span>
      </span>
    </li>
  );
}

function EndpointList({
  title,
  rows,
  report,
  namespace,
}: {
  title: string;
  rows: ReportEndpoint[];
  report: WeeklyReport;
  namespace: string;
}) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.detailRow}>
      <span className={styles.detailLabel}>{title}</span>
      <ul className={styles.endpointList}>
        {rows.map((e) => (
          <li key={`${e.kind}|${e.name}`}>
            <TextLink
              href={endpointHref(namespace, e.service, e.name, e.kind, report.from, report.to, report.environment)}
              inline={false}
            >
              {e.name}
            </TextLink>{' '}
            <EndpointChangeText e={e} />
            {e.significant && <Badge color="red" text="flagged" className={styles.smallBadge} />}
          </li>
        ))}
      </ul>
    </div>
  );
}

/** What moved on an endpoint: "p95 300ms → 1.20s, errors 0.4% → 6.0%". */
export function EndpointChangeText({ e }: { e: ReportEndpoint }) {
  const styles = useStyles2(getStyles);
  const parts: string[] = [];
  if (e.latencyChanged) {
    parts.push(`p95 ${formatMs(e.previousP95Ms)} → ${formatMs(e.p95Ms)}`);
  }
  if (e.errorsChanged) {
    parts.push(`errors ${formatPct(e.previousErrorRate)} → ${formatPct(e.errorRate)}`);
  }
  return <span className={styles.muted}>{parts.join(', ')}</span>;
}

function BudgetBar({ used }: { used: number }) {
  const styles = useStyles2(getStyles);
  const pct = Math.min(100, Math.max(0, used * 100));
  return (
    <span className={styles.budgetTrack} aria-hidden>
      <span
        className={cx(styles.budgetFill, used > 1 ? styles.budgetOver : used > 0.5 ? styles.budgetHigh : undefined)}
        style={{ width: `${pct}%` }}
      />
    </span>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  card: css`
    border: 1px solid ${theme.colors.border.weak};
    border-left: 3px solid ${theme.colors.border.medium};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.primary};
    padding: ${theme.spacing(1.25, 1.5)};
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
  `,
  regressed: css`
    border-left-color: ${theme.colors.error.main};
  `,
  new: css`
    border-left-color: ${theme.colors.info.main};
  `,
  improved: css`
    border-left-color: ${theme.colors.success.main};
  `,
  steady: css``,
  quiet: css``,
  head: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    flex-wrap: wrap;
  `,
  name: css`
    font-size: ${theme.typography.h5.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  chips: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5)};
    flex: 1;
  `,
  numbers: css`
    display: grid;
    grid-template-columns: repeat(4, minmax(120px, 1fr));
    gap: ${theme.spacing(1)};
    @media (max-width: 720px) {
      grid-template-columns: repeat(2, minmax(120px, 1fr));
    }
  `,
  number: css`
    display: flex;
    flex-direction: column;
    gap: 2px;
  `,
  numberLabel: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  numberValue: css`
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
  `,
  pending: css`
    color: ${theme.colors.text.disabled};
  `,
  delta: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    display: inline-flex;
    align-items: center;
    gap: 2px;
    font-variant-numeric: tabular-nums;
  `,
  worse: css`
    color: ${theme.colors.error.text};
  `,
  better: css`
    color: ${theme.colors.success.text};
  `,
  flat: css`
    color: ${theme.colors.text.secondary};
  `,
  note: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  details: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.75)};
    border-top: 1px solid ${theme.colors.border.weak};
    padding-top: ${theme.spacing(1)};
  `,
  flagList: css`
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.5)};
  `,
  flagLine: css`
    display: flex;
    gap: ${theme.spacing(0.75)};
    align-items: baseline;
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  detailRow: css`
    display: grid;
    grid-template-columns: 180px 1fr;
    gap: ${theme.spacing(1)};
    align-items: baseline;
    @media (max-width: 720px) {
      grid-template-columns: 1fr;
    }
  `,
  detailLabel: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  item: css`
    margin-right: ${theme.spacing(1.5)};
    white-space: nowrap;
  `,
  endpointList: css`
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.25)};
  `,
  smallBadge: css`
    margin-left: ${theme.spacing(0.5)};
    vertical-align: middle;
  `,
  budgetTrack: css`
    display: inline-block;
    width: 120px;
    height: 8px;
    margin-right: ${theme.spacing(1)};
    border-radius: 4px;
    background: ${theme.colors.background.secondary};
    border: 1px solid ${theme.colors.border.weak};
    overflow: hidden;
    vertical-align: middle;
  `,
  budgetFill: css`
    display: block;
    height: 100%;
    background: ${theme.colors.text.secondary};
  `,
  budgetHigh: css`
    background: ${theme.colors.warning.main};
  `,
  budgetOver: css`
    background: ${theme.colors.error.main};
  `,
});
