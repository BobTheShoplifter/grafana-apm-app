import React, { useState } from 'react';
import { useStyles2, Icon, Tooltip, Badge } from '@grafana/ui';
import { GrafanaTheme2, dateTimeFormat } from '@grafana/data';
import { css } from '@emotion/css';
import { getNPlusOne, NPlusOnePattern, NPlusOneResponse, NPlusOneWhere } from '../../../api/analytics';
import { EndpointKind } from '../../../api/client';
import { useFetch } from '../../../utils/useFetch';
import { DepTypeIcon } from '../../../components/DepTypeIcon';
import { SectionLoading } from '../../endpoint/Section';
import { formatMs } from '../../endpoint/format';
import { openTraceOnClick, traceDrawerHref, validTraceId } from '../../../components/TraceDrawer/traceLinks';

/** Element id of the section, for the N+1 chips that scroll to it. */
export const NPLUSONE_SECTION_ID = 'database-nplusone';

/**
 * The service's N+1 patterns. The backend checks every request of the last hour of the window and
 * keeps the answer, so the Database tab and the Backend tab share one scan.
 */
export function useNPlusOne(
  namespace: string,
  service: string,
  fromMs: number,
  toMs: number,
  tracesUid: string,
  skip = false
) {
  return useFetch<NPlusOneResponse>(
    () => getNPlusOne(namespace, service, fromMs, toMs, tracesUid),
    [namespace, service, fromMs, toMs, tracesUid],
    { skip: skip || !tracesUid }
  );
}

interface Props {
  data: NPlusOneResponse | null;
  loading: boolean;
  error: string | null;
  tracesUid: string;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
}

/**
 * "N+1 queries" — requests that run the same statement many times (issue #119 §4.3).
 *
 * One row per pattern (endpoint, database system, statement), worst first by the time the repeated
 * calls took: how many of the endpoint's requests do it, how often per request, how long those
 * calls take and their share of the request, where the loop is in the code, and example traces.
 * Requests are named by the service's own entry span, never by the trace's root. Statements are
 * normalized on the backend (no literals).
 */
export function NPlusOneSection({ data, loading, error, tracesUid, onOpenEndpoint }: Props) {
  const styles = useStyles2(getStyles);
  const patterns = data?.patterns ?? [];
  const unavailable = data?.mode === 'unavailable';

  return (
    <div className={styles.section} id={NPLUSONE_SECTION_ID}>
      <h4 className={styles.sectionTitle}>
        N+1 queries
        {data && !unavailable && (
          <Badge
            text={patterns.length === 0 ? 'none' : `${patterns.length} pattern${patterns.length === 1 ? '' : 's'}`}
            color={patterns.length === 0 ? 'green' : 'orange'}
          />
        )}
      </h4>
      <p className={styles.sectionSubtitle}>
        Requests that run the same statement {data?.threshold ?? 10} times or more. Every request of the last hour of
        the range is checked; the worst patterns, by the time the repeated calls take, come first.
      </p>

      {!data && <SectionLoading loading={loading} text="Checking every request for repeated statements…" />}
      {error && !data && (
        <div className={styles.notice}>
          <Icon name="exclamation-triangle" />
          <span>Could not check for N+1 queries: {error}</span>
        </div>
      )}
      {unavailable && (
        <div className={styles.notice}>
          <Icon name="exclamation-triangle" />
          <span>{data?.note || 'Trace search is unavailable. Try again shortly.'}</span>
        </div>
      )}
      {data && !unavailable && patterns.length === 0 && (
        <div className={styles.notice}>
          <Icon name="check-circle" />
          <span>No request ran the same statement {data.threshold} times or more.</span>
        </div>
      )}
      {data && !unavailable && patterns.length > 0 && (
        <ul className={styles.list} aria-label="N+1 patterns">
          {patterns.map((p) => (
            <PatternRow
              key={`${p.endpointKind}|${p.endpoint}|${p.dbSystem}|${p.statement}`}
              pattern={p}
              tracesUid={tracesUid}
              onOpenEndpoint={onOpenEndpoint}
            />
          ))}
        </ul>
      )}
      {data && !unavailable && <ScanNote data={data} />}
    </div>
  );
}

function ScanNote({ data }: { data: NPlusOneResponse }) {
  const styles = useStyles2(getStyles);
  const span = `${dateTimeFormat(data.from, { format: 'HH:mm' })}–${dateTimeFormat(data.to, { format: 'HH:mm' })}`;
  return (
    <p className={styles.footnote}>
      {data.requests > 0 ? `Scanned ${data.requests.toLocaleString()} requests` : 'Scanned every request'} in the last{' '}
      {formatWindow(data.windowSeconds)} ({span}).
      {data.truncated && ' The search reached its limit, so the counts are a lower bound.'}
      {data.unattributed > 0 &&
        ` ${data.unattributed} repeated statement${data.unattributed === 1 ? '' : 's'} ran outside any request ` +
          '(work that outlived the request that started it, such as a timer) and are not shown.'}
      {data.incomplete && data.incomplete.length > 0 && ` Tempo did not answer for: ${data.incomplete.join(', ')}.`}
    </p>
  );
}

function PatternRow({
  pattern: p,
  tracesUid,
  onOpenEndpoint,
}: {
  pattern: NPlusOnePattern;
  tracesUid: string;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
}) {
  const styles = useStyles2(getStyles);
  const [expanded, setExpanded] = useState(false);
  const canOpen = !!onOpenEndpoint && (p.endpointKind === 'server' || p.endpointKind === 'consumer');
  const share = p.endpointRequests ? p.requests / p.endpointRequests : 0;

  return (
    <li className={styles.row}>
      <div className={styles.head}>
        <span className={styles.system}>
          <DepTypeIcon type={p.dbSystem} size={16} />
          <span>{p.dbSystem}</span>
        </span>
        <button
          type="button"
          className={expanded ? styles.statementExpanded : styles.statement}
          onClick={() => setExpanded((v) => !v)}
          title={expanded ? 'Collapse' : 'Expand full statement'}
        >
          {p.statement}
        </button>
        <Examples pattern={p} tracesUid={tracesUid} />
      </div>
      <div className={styles.facts}>
        <span>
          in{' '}
          {canOpen ? (
            <button
              type="button"
              className={styles.endpointLink}
              onClick={() => onOpenEndpoint!(p.endpoint, p.endpointKind as EndpointKind)}
            >
              {p.endpoint}
            </button>
          ) : (
            <span className={styles.endpoint}>{p.endpoint}</span>
          )}
          {p.endpointKind === 'job' && ' (scheduled job)'}
        </span>
        <span>
          <strong>{p.requests.toLocaleString()}</strong>
          {p.endpointRequests ? ` of ${p.endpointRequests.toLocaleString()}` : ''} request
          {(p.endpointRequests ?? p.requests) === 1 ? '' : 's'}
          {share > 0 && ` (${formatShare(share)})`}
        </span>
        <span>
          <strong>{p.medianRepeats}×</strong> per request{p.maxRepeats > p.medianRepeats && ` (up to ${p.maxRepeats}×)`}
        </span>
        <span>
          <strong>{formatMs(p.medianTimeMs)}</strong> per request
          {p.medianShare > 0 && `, ${formatShare(p.medianShare)} of it`}
        </span>
        <Tooltip content="The repeated calls' time over every affected request: what the patterns are sorted by.">
          <span className={styles.total}>{formatMs(p.totalTimeMs)} in total</span>
        </Tooltip>
      </div>
      {p.where && <WhereLine where={p.where} />}
      <p className={styles.hint}>
        <Icon name="wrench" size="sm" /> {p.remediation}
      </p>
    </li>
  );
}

/** Where the loop is, from the first example trace. */
export function WhereLine({ where: w }: { where: NPlusOneWhere }) {
  const styles = useStyles2(getStyles);
  if (w.spread && w.spread.length > 0) {
    return (
      <p className={styles.where}>
        <Icon name="code-branch" size="sm" /> No single loop: the calls come from{' '}
        {w.spread.map((s, i) => (
          <React.Fragment key={s.function}>
            {i > 0 && ', '}
            <code className={styles.code}>{s.function}</code> ({s.count})
          </React.Fragment>
        ))}
        .
      </p>
    );
  }
  const of = w.of > w.repeats ? ` — ${w.repeats} of the ${w.of} calls` : '';
  if (w.inHandler) {
    return (
      <p className={styles.where}>
        <Icon name="code-branch" size="sm" /> The loop is in the request handler itself{of}.
      </p>
    );
  }
  return (
    <p className={styles.where}>
      <Icon name="code-branch" size="sm" /> Loop in <code className={styles.code}>{w.function}</code>
      {w.calls ? (
        <>
          , calling <code className={styles.code}>{w.calls}</code>
          {w.iterations ? ` ${w.iterations}×` : ''}
        </>
      ) : (
        ''
      )}
      {of}.
    </p>
  );
}

function Examples({ pattern, tracesUid }: { pattern: NPlusOnePattern; tracesUid: string }) {
  const styles = useStyles2(getStyles);
  if (!tracesUid || pattern.examples.length === 0) {
    return null;
  }
  return (
    <span className={styles.examples}>
      {pattern.examples.map((e, i) => {
        const id = validTraceId(e.traceId);
        if (!id) {
          return null;
        }
        // Opens on the request's own span; the loop's span for the example it was read from.
        const span = i === 0 && pattern.where?.spanId ? pattern.where.spanId : e.spanId;
        return (
          <Tooltip
            key={id}
            content={`${e.repeats}× in this request, ${formatMs(e.timeMs)} of ${formatMs(e.durationMs)}`}
          >
            <a
              href={traceDrawerHref(id, span)}
              onClick={openTraceOnClick(id, span)}
              className={styles.traceLink}
              aria-label={`Example trace ${i + 1}`}
            >
              <Icon name="compass" size="sm" /> {i + 1}
            </a>
          </Tooltip>
        );
      })}
    </span>
  );
}

function formatShare(r: number): string {
  const pct = r * 100;
  if (pct > 0 && pct < 1) {
    return '<1%';
  }
  return `${Math.round(pct)}%`;
}

function formatWindow(seconds: number): string {
  if (seconds >= 3600) {
    const h = seconds / 3600;
    return h === 1 ? 'hour' : `${h % 1 === 0 ? h : h.toFixed(1)} hours`;
  }
  const m = Math.max(1, Math.round(seconds / 60));
  return m === 1 ? 'minute' : `${m} minutes`;
}

const getStyles = (theme: GrafanaTheme2) => ({
  section: css`
    display: flex;
    flex-direction: column;
    scroll-margin-top: ${theme.spacing(8)};
  `,
  sectionTitle: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    font-size: ${theme.typography.h5.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    margin: 0 0 ${theme.spacing(0.5)} 0;
    color: ${theme.colors.text.primary};
  `,
  sectionSubtitle: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    margin: 0 0 ${theme.spacing(1)} 0;
  `,
  list: css`
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
  `,
  row: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.5)};
    padding: ${theme.spacing(1, 1.5)};
    & + & {
      border-top: 1px solid ${theme.colors.border.weak};
    }
  `,
  head: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    min-width: 0;
  `,
  system: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    flex-shrink: 0;
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  statement: css`
    flex: 1;
    min-width: 0;
    text-align: left;
    background: none;
    border: none;
    padding: 0;
    cursor: pointer;
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.primary};
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    &:hover {
      color: ${theme.colors.text.link};
    }
  `,
  statementExpanded: css`
    flex: 1;
    min-width: 0;
    text-align: left;
    background: none;
    border: none;
    padding: 0;
    cursor: pointer;
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.primary};
    white-space: pre-wrap;
    word-break: break-word;
  `,
  facts: css`
    display: flex;
    flex-wrap: wrap;
    column-gap: ${theme.spacing(2)};
    row-gap: ${theme.spacing(0.25)};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    strong {
      color: ${theme.colors.text.primary};
      font-weight: ${theme.typography.fontWeightMedium};
      font-variant-numeric: tabular-nums;
    }
  `,
  endpoint: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    color: ${theme.colors.text.primary};
  `,
  endpointLink: css`
    background: none;
    border: none;
    padding: 0;
    cursor: pointer;
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: inherit;
    color: ${theme.colors.text.link};
    &:hover {
      text-decoration: underline;
    }
  `,
  total: css`
    color: ${theme.colors.text.secondary};
  `,
  where: css`
    margin: 0;
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.primary};
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(0.5)};
  `,
  code: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    background: ${theme.colors.background.secondary};
    border-radius: ${theme.shape.radius.default};
    padding: 0 ${theme.spacing(0.5)};
  `,
  hint: css`
    margin: 0;
    display: flex;
    align-items: center;
    gap: ${theme.spacing(0.75)};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
  `,
  examples: css`
    display: inline-flex;
    gap: ${theme.spacing(1)};
    flex-shrink: 0;
  `,
  traceLink: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.25)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    &:hover {
      color: ${theme.colors.text.link};
    }
  `,
  notice: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    padding: ${theme.spacing(1.5)};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  footnote: css`
    margin: ${theme.spacing(1)} 0 0 0;
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
  `,
});
