import React, { useMemo } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { css } from '@emotion/css';
import { GrafanaTheme2, PageLayoutType } from '@grafana/data';
import { PluginPage } from '@grafana/runtime';
import {
  Alert,
  Badge,
  ClipboardButton,
  Combobox,
  Icon,
  IconButton,
  Input,
  LoadingPlaceholder,
  RadioButtonGroup,
  TextLink,
  useStyles2,
} from '@grafana/ui';
import { PageHeader } from '../components/PageHeader';
import {
  ReportPeriod,
  ReportQuery,
  WeeklyReport as Report,
  getWeeklyReport,
  getWeeklyReportMarkdown,
} from '../api/weeklyReport';
import { useCapabilities } from '../utils/capabilities';
import { usePluginDatasources } from '../utils/datasources';
import { useAppNavigate, sanitizeParam } from '../utils/navigation';
import { useFetch } from '../utils/useFetch';
import { useUrlParams } from '../utils/useUrlState';
import { DEFAULT_SLO_TARGET, SLO_TARGETS, formatSloTarget } from './tabs/overview/sloData';
import { EndpointChangeText, ReportServiceCard } from './report/ReportServiceCard';
import {
  endpointHref,
  formatCount,
  latestFullDay,
  periodLabel,
  reportHref,
  serviceHref,
  shiftWeek,
} from './report/reportModel';

const PERIOD_OPTIONS: Array<{ label: string; value: ReportPeriod; description: string }> = [
  { label: 'Week', value: 'week', description: '7 full days (UTC) against the 7 days before' },
  { label: 'Last 24h', value: '24h', description: 'The last 24 hours against the same hours a week earlier' },
];
const TARGET_OPTIONS = SLO_TARGETS.map((t) => ({ label: `SLO ${formatSloTarget(t)}`, value: String(t) }));
const LATENCY_NOTE = 'Latency was not read';

/** A read's answer with the choice (the query key) it answers. */
interface Answer<T> {
  key: string;
  value: T;
}

/**
 * The read's answer if it is for `key`. `useFetch` keeps the last answer when a refetch fails or
 * is skipped, so an answer only counts for the choice it was asked for.
 */
function answerFor<T>(read: { data: Answer<T> | null }, key: string): T | null {
  return read.data && read.data.key === key ? read.data.value : null;
}

/** The `slo` param, as the overview's SLO panel reads it. */
function parseTarget(raw: string | null): number {
  const n = raw === null ? NaN : Number(raw);
  return (SLO_TARGETS as readonly number[]).includes(n) ? n : DEFAULT_SLO_TARGET;
}

/**
 * The weekly report: per service, what got worse or better this week against last week, like an
 * APM tool's weekly digest. For a namespace (`/namespaces/{namespace}/weekly-report`) or one
 * service (`/services/{namespace}/{service}/weekly-report`).
 *
 * Three reads of one backend report, shown as they arrive: requests and errors first (cheap
 * even when the metrics store has not read these days yet), then with latency, then with new
 * error types from the traces. A finished week is kept by the backend, so a reload answers at
 * once.
 */
function WeeklyReport() {
  const { namespace: rawNs = '', service: rawSvc } = useParams<{ namespace: string; service?: string }>();
  // react-router hands params over decoded; decoding again broke a service named like "50%off".
  const namespace = rawNs === '_' ? '' : rawNs;
  const service = rawSvc || undefined;
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const [searchParams] = useSearchParams();
  const update = useUrlParams();

  const period: ReportPeriod = searchParams.get('period') === '24h' ? '24h' : 'week';
  const latest = latestFullDay();
  const weekParam = searchParams.get('week') ?? '';
  const week = /^\d{4}-\d{2}-\d{2}$/.test(weekParam) && weekParam <= latest ? weekParam : '';
  const environment = sanitizeParam(searchParams.get('environment') ?? '');
  const slo = parseTarget(searchParams.get('slo'));
  const { tracesUid } = usePluginDatasources(environment || undefined);
  const { caps } = useCapabilities();

  const base: Omit<ReportQuery, 'latency' | 'errors'> = useMemo(
    () => ({
      namespace,
      service,
      period,
      week: week || undefined,
      environment: environment || undefined,
      slo,
      tracesUid,
    }),
    [namespace, service, period, week, environment, slo, tracesUid]
  );
  const key = JSON.stringify(base);
  const tag = <T,>(p: Promise<T>): Promise<Answer<T>> => p.then((value) => ({ key, value }));
  const counts = useFetch(() => tag(getWeeklyReport({ ...base, latency: false, errors: false })), [key]);
  const full = useFetch(() => tag(getWeeklyReport({ ...base, latency: true, errors: false })), [key]);
  const withErrors = useFetch(() => tag(getWeeklyReport({ ...base, latency: true, errors: true })), [key]);
  const withErrorsAnswer = answerFor(withErrors, key);
  const markdown = useFetch(() => tag(getWeeklyReportMarkdown({ ...base, latency: true, errors: true })), [key], {
    skip: !withErrorsAnswer,
  });
  const markdownText = answerFor(markdown, key);

  // The most complete answer for the current choice; an earlier choice's only while a read for
  // this one is still running. Once every read has failed, the error shows instead.
  const reads = [withErrors, full, counts];
  const fresh = reads.map((r) => answerFor(r, key)).find((r) => r !== null) ?? null;
  const reading = reads.some((r) => r.loading || r.stale);
  const report: Report | null = fresh ?? (reading ? (reads.find((r) => r.data)?.data?.value ?? null) : null);
  const updating = !fresh && !!report;
  const latencyPending = !!report && !report.latencyIncluded && !full.error;
  const errorsPending = !withErrorsAnswer && !withErrors.error;
  const failed = !report && counts.error ? counts.error : null;

  const envOptions = useMemo(
    () => [
      { label: 'All environments', value: '' },
      ...(caps?.environments ?? []).map((e) => ({ label: e, value: e })),
    ],
    [caps]
  );
  const shownWeek = week || report?.weekEnding || latest;
  const notes = (report?.notes ?? []).filter((n) => !(latencyPending && n.startsWith(LATENCY_NOTE)));
  const active = (report?.services ?? []).filter((s) => s.state !== 'quiet');
  const quiet = (report?.services ?? []).filter((s) => s.state === 'quiet');
  const title = service ? `${service}` : namespace;
  const keep = {
    period: period === '24h' ? '24h' : undefined,
    week: week || undefined,
    environment: environment || undefined,
    slo: searchParams.get('slo') ?? undefined,
  };

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.page}>
        <PageHeader
          title={
            <>
              {period === '24h' ? 'Daily report' : 'Weekly report'} · {title}
            </>
          }
          backLabel={service ? service : namespace}
          onBack={() =>
            service
              ? appNavigate(
                  `services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}`,
                  environment ? { environment } : undefined
                )
              : appNavigate(`namespaces/${encodeURIComponent(namespace)}`, environment ? { environment } : undefined)
          }
          controls={
            <>
              <RadioButtonGroup
                size="sm"
                options={PERIOD_OPTIONS}
                value={period}
                onChange={(v) => update({ period: v === '24h' ? '24h' : null })}
              />
              {period === 'week' && (
                <div className={styles.weekPicker}>
                  <IconButton
                    name="angle-left"
                    aria-label="Previous week"
                    tooltip="Previous week"
                    onClick={() => update({ week: shiftWeek(shownWeek, -1) })}
                  />
                  <Input
                    type="date"
                    aria-label="Week ending"
                    title="The week's last day (UTC)"
                    width={18}
                    value={shownWeek}
                    max={latest}
                    onChange={(e) => {
                      const v = e.currentTarget.value;
                      update({ week: v && v < latest ? v : null });
                    }}
                  />
                  <IconButton
                    name="angle-right"
                    aria-label="Next week"
                    tooltip="Next week"
                    disabled={shownWeek >= latest}
                    onClick={() => {
                      const next = shiftWeek(shownWeek, 1);
                      update({ week: next < latest ? next : null });
                    }}
                  />
                </div>
              )}
              {envOptions.length > 2 && (
                <Combobox
                  options={envOptions}
                  value={environment}
                  onChange={(v) => update({ environment: v?.value || null })}
                  width={22}
                />
              )}
              <Combobox
                options={TARGET_OPTIONS}
                value={String(slo)}
                onChange={(v) => update({ slo: v && Number(v.value) !== DEFAULT_SLO_TARGET ? v.value : null })}
                width={16}
              />
              <ClipboardButton
                icon="copy"
                variant="secondary"
                size="sm"
                disabled={!markdownText}
                getText={() => markdownText ?? ''}
                tooltip={
                  markdownText
                    ? 'The whole report as Markdown, for a chat message or an email'
                    : 'Preparing the report…'
                }
              >
                Copy as Markdown
              </ClipboardButton>
            </>
          }
        />

        {!report && !failed && <LoadingPlaceholder text="Reading the week…" />}
        {failed && (
          <Alert severity="error" title="Could not build the report">
            {failed}
          </Alert>
        )}

        {report && (
          <div className={updating ? styles.dimmed : undefined} aria-busy={updating}>
            <div className={styles.period}>
              {periodLabel(report)}
              {report.environment ? ` · ${report.environment}` : ''}
              {service && namespace && (
                <>
                  {' · '}
                  <TextLink href={reportHref(namespace, undefined, keep)} inline>
                    {namespace}&apos;s report
                  </TextLink>
                </>
              )}
            </div>

            <SummaryBar report={report} errorsPending={errorsPending} />

            {(report.incomplete?.length ?? 0) > 0 && (
              <Alert severity="warning" title="Part of the report is missing">
                The metrics store did not answer for: {report.incomplete!.join(', ')}. Those numbers are unknown, not
                zero.
              </Alert>
            )}
            {latencyPending && (
              <div className={styles.pendingLine}>
                <Icon name="fa fa-spinner" /> Reading latency (p95, p99): the first read of a day takes a while, later
                reads are quick.
              </div>
            )}

            {!service && report.endpoints.length > 0 && (
              <section className={styles.section}>
                <h3 className={styles.sectionTitle}>Biggest endpoint regressions</h3>
                <table className={styles.table}>
                  <thead>
                    <tr>
                      <th>Service</th>
                      <th>Endpoint</th>
                      <th>What changed</th>
                      <th>Requests</th>
                    </tr>
                  </thead>
                  <tbody>
                    {report.endpoints.map((e) => (
                      <tr key={`${e.service}|${e.kind}|${e.name}`}>
                        <td>
                          <TextLink href={serviceHref(namespace, e.service, report.environment)} inline={false}>
                            {e.service}
                          </TextLink>
                        </td>
                        <td>
                          <TextLink
                            href={endpointHref(
                              namespace,
                              e.service,
                              e.name,
                              e.kind,
                              report.from,
                              report.to,
                              report.environment
                            )}
                            inline={false}
                          >
                            {e.name}
                          </TextLink>
                          {e.significant && <Badge color="red" text="flagged" className={styles.inlineBadge} />}
                        </td>
                        <td>
                          <EndpointChangeText e={e} />
                        </td>
                        <td className={styles.num}>{formatCount(e.requests)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </section>
            )}

            <section className={styles.section}>
              {!service && <h3 className={styles.sectionTitle}>Services</h3>}
              {active.length === 0 && quiet.length === 0 && (
                <div className={styles.muted}>No requests in this period.</div>
              )}
              <div className={styles.cards}>
                {active.map((s) => (
                  <ReportServiceCard
                    key={s.name}
                    service={s}
                    report={report}
                    single={!!service}
                    latencyPending={latencyPending}
                    serviceReportHref={service ? undefined : reportHref(s.namespace, s.name, keep)}
                  />
                ))}
              </div>
              {quiet.length > 0 && (
                <div className={styles.quiet}>
                  <span className={styles.muted}>Quiet (under 100 requests):</span>{' '}
                  {quiet.map((s, i) => (
                    <React.Fragment key={s.name}>
                      {i > 0 && ', '}
                      <TextLink href={serviceHref(s.namespace, s.name, report.environment)} inline>
                        {s.name}
                      </TextLink>{' '}
                      <span className={styles.muted}>({formatCount(s.current.requests)})</span>
                    </React.Fragment>
                  ))}
                </div>
              )}
            </section>

            <footer className={styles.notes}>
              {errorsPending && <div>Looking for new error types in the traces…</div>}
              {withErrors.error && !withErrorsAnswer && (
                <div>Could not look for new error types: {withErrors.error}</div>
              )}
              {report.errorTypes && !report.errorTypes.failed && (
                <div>
                  New error types: {report.errorTypes.checked ? 'checked' : 'not checked'} in{' '}
                  {(report.errorTypes.tookMs / 1000).toFixed(1)}s.
                </div>
              )}
              {notes.map((n) => (
                <div key={n}>{n}</div>
              ))}
            </footer>
          </div>
        )}
      </div>
    </PluginPage>
  );
}

/** The report in one line of chips: how many services regressed, improved, and so on. */
function SummaryBar({ report, errorsPending }: { report: Report; errorsPending: boolean }) {
  const styles = useStyles2(getStyles);
  const s = report.summary;
  if (!report.compared) {
    return (
      <div className={styles.summary}>
        <Badge color="darkgrey" icon="info-circle" text="Not compared" />
        <span className={styles.muted}>
          Last week is only partly covered by span metrics ({Math.round(report.previousCoverage * 100)}% of it), so
          nothing is flagged.
        </span>
      </div>
    );
  }
  const calm = s.regressed === 0 && (s.newErrorTypes === 0 || errorsPending);
  return (
    <div className={styles.summary} aria-label="Summary">
      {calm && (
        <span className={styles.calm}>
          <Icon name="check-circle" /> Nothing got worse against last week
          {errorsPending ? ' (still looking for new error types)' : ''}.
        </span>
      )}
      {s.regressed > 0 && <Badge color="red" icon="arrow-up" text={`${s.regressed} regressed`} />}
      {s.improved > 0 && <Badge color="green" icon="arrow-down" text={`${s.improved} improved`} />}
      {s.new > 0 && <Badge color="blue" icon="plus-circle" text={`${s.new} new`} />}
      {s.steady > 0 && <Badge color="darkgrey" text={`${s.steady} steady`} />}
      {s.quiet > 0 && <Badge color="darkgrey" text={`${s.quiet} quiet`} />}
      {s.newErrorTypes > 0 && (
        <Badge
          color="orange"
          icon="bug"
          text={`${s.newErrorTypes} new error ${s.newErrorTypes === 1 ? 'type' : 'types'}`}
        />
      )}
      {s.deploys > 0 && (
        <Badge color="purple" icon="code-branch" text={`${s.deploys} ${s.deploys === 1 ? 'deploy' : 'deploys'}`} />
      )}
      {s.overBudget > 0 && <Badge color="red" icon="fire" text={`${s.overBudget} over error budget`} />}
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  page: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
  `,
  weekPicker: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
  `,
  period: css`
    color: ${theme.colors.text.secondary};
    margin-bottom: ${theme.spacing(1.5)};
  `,
  summary: css`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(0.75)};
    margin-bottom: ${theme.spacing(2)};
  `,
  calm: css`
    color: ${theme.colors.success.text};
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    margin-right: ${theme.spacing(1)};
  `,
  pendingLine: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin-bottom: ${theme.spacing(1)};
  `,
  section: css`
    margin-top: ${theme.spacing(2)};
  `,
  sectionTitle: css`
    font-size: ${theme.typography.h4.fontSize};
    margin-bottom: ${theme.spacing(1)};
  `,
  table: css`
    width: 100%;
    border-collapse: collapse;
    th,
    td {
      text-align: left;
      padding: ${theme.spacing(0.5, 1)};
      border-bottom: 1px solid ${theme.colors.border.weak};
      vertical-align: top;
    }
    th {
      color: ${theme.colors.text.secondary};
      font-weight: ${theme.typography.fontWeightMedium};
      font-size: ${theme.typography.bodySmall.fontSize};
    }
  `,
  num: css`
    font-variant-numeric: tabular-nums;
    text-align: right;
  `,
  inlineBadge: css`
    margin-left: ${theme.spacing(0.5)};
    vertical-align: middle;
  `,
  cards: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
  `,
  quiet: css`
    margin-top: ${theme.spacing(1.5)};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  notes: css`
    margin-top: ${theme.spacing(3)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.5)};
  `,
  dimmed: css`
    opacity: 0.6;
    transition: opacity 0.2s;
  `,
});

export default WeeklyReport;
