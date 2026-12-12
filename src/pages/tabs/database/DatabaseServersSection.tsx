import React from 'react';
import { css, cx } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, Icon, TextLink, Tooltip, useStyles2 } from '@grafana/ui';
import { DatabaseServer, DatabaseServersResponse, ServerStat } from '../../../api/analytics';
import { DepTypeIcon } from '../../../components/DepTypeIcon';
import { SectionLoading } from '../../endpoint/Section';
import { formatMs } from '../../endpoint/format';

interface Props {
  data: DatabaseServersResponse | null;
  loading: boolean;
  error: string | null;
  /** The link to a server's page on the Databases page, by its id. */
  serverHref?: (id: string) => string;
}

/**
 * "Database servers" — the databases' own numbers next to the app's (issue #119).
 *
 * Each host the service calls, with the app's side (calls, errors, p95 from its spans) and, when
 * an exporter (mysqld_exporter, redis_exporter, CloudNativePG) can be tied to the host, the
 * server's health over the window and how it was tied. A host no exporter can be tied to is
 * listed with the reason; another server's numbers are never shown in its place.
 */
export function DatabaseServersSection({ data, loading, error, serverHref }: Props) {
  const styles = useStyles2(getStyles);
  const servers = data?.servers ?? [];
  const unmatched = data?.unmatched ?? [];
  if (data && data.mode === 'ok' && servers.length === 0 && unmatched.length === 0) {
    return null;
  }
  return (
    <div className={styles.section}>
      <h4 className={styles.sectionTitle}>Database servers</h4>
      <p className={styles.sectionSubtitle}>
        The hosts this service calls: its own calls, errors and P95 next to the database server&apos;s numbers from its
        exporter, when one can be tied to the host.
      </p>
      {!data && <SectionLoading loading={loading} text="Looking up the database servers…" />}
      {error && !data && <p className={styles.note}>Could not load the database servers: {error}</p>}
      {data?.mode === 'unavailable' && <p className={styles.note}>{data.note || 'Not available.'}</p>}
      {servers.length > 0 && (
        <div className={styles.grid}>
          {servers.map((s) => (
            <ServerCard
              key={`${s.kind}|${s.host.address}`}
              server={s}
              href={s.serverId && serverHref ? serverHref(s.serverId) : undefined}
            />
          ))}
        </div>
      )}
      {unmatched.length > 0 && (
        <ul className={styles.unmatched} aria-label="Hosts without server numbers">
          {unmatched.map((h) => (
            <li key={`${h.system}|${h.address}`}>
              <span className={styles.hostLine}>
                <DepTypeIcon type={h.system} size={16} />
                <span className={styles.address}>{h.address}</span>
                <span className={styles.muted}>
                  {h.calls.toLocaleString()} calls{h.errors > 0 ? `, ${h.errors.toLocaleString()} errors` : ''}
                  {h.p95Ms > 0 ? `, P95 ${formatMs(h.p95Ms)}` : ''}
                </span>
              </span>
              <span className={styles.reason}>No server numbers: {h.reason}</span>
            </li>
          ))}
        </ul>
      )}
      {data?.incomplete && data.incomplete.length > 0 && (
        <p className={styles.note}>No answer for: {data.incomplete.join(', ')}.</p>
      )}
    </div>
  );
}

function ServerCard({ server: s, href }: { server: DatabaseServer; href?: string }) {
  const styles = useStyles2(getStyles);
  return (
    <section className={styles.card} aria-label={`${s.host.system} server ${s.host.address}`}>
      <header className={styles.cardHead}>
        <DepTypeIcon type={s.host.system} size={18} />
        <span className={styles.address} title={s.host.address}>
          {s.host.address}
        </span>
        {!s.up && <Badge text="down in the window" color="red" />}
        <Tooltip content={s.matchedBy}>
          <span className={styles.matched}>
            <Icon name="link" size="sm" /> {s.target}
          </span>
        </Tooltip>
      </header>
      <dl className={styles.stats}>
        <Stat label="App's calls" value={s.host.calls.toLocaleString()} />
        <Stat label="App's errors" value={s.host.errors.toLocaleString()} status={s.host.errors > 0 ? 'warn' : ''} />
        <Stat label="App's P95" value={s.host.p95Ms > 0 ? formatMs(s.host.p95Ms) : '–'} />
        {s.stats.map((st) => (
          <Stat key={st.key} label={st.label} value={statValue(st)} status={st.status} help={st.help} />
        ))}
      </dl>
      {href && (
        <TextLink href={href} icon="arrow-right" inline={false}>
          {`The server's page: every client's load, ${s.kind === 'mysql' ? 'its statements and tables' : s.kind === 'postgres' ? 'its statements and charts' : 'its charts'}`}
        </TextLink>
      )}
      {s.commands && s.commands.length > 0 && (
        <table className={styles.commands} aria-label="Server latency per command">
          <thead>
            <tr>
              <th>Command</th>
              <th>This service</th>
              <th>Server, all clients</th>
              <th>Server avg</th>
              <th>Server p99</th>
            </tr>
          </thead>
          <tbody>
            {s.commands.map((c) => (
              <tr key={c.command}>
                <td className={styles.mono}>{c.command}</td>
                <td>{c.clientCalls.toLocaleString()}</td>
                <td>{c.calls.toLocaleString()}</td>
                <td>{formatUs(c.avgUs)}</td>
                <td>{c.p99Us ? formatUs(c.p99Us) : '–'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

function Stat({ label, value, status, help }: { label: string; value: string; status?: string; help?: string }) {
  const styles = useStyles2(getStyles);
  const body = (
    <div className={styles.stat}>
      <dt>{label}</dt>
      <dd className={cx(status === 'bad' && styles.bad, status === 'warn' && styles.warn)}>
        {status ? <Icon name="exclamation-triangle" size="xs" /> : null} {value}
      </dd>
    </div>
  );
  return help ? <Tooltip content={help}>{body}</Tooltip> : body;
}

export function statValue(s: ServerStat): string {
  switch (s.unit) {
    case 'text':
      return s.text ?? '';
    case 'percent':
      return `${s.value.toFixed(s.value >= 99.95 || s.value < 10 ? 2 : 1)}%`;
    case 'ms':
      return formatMs(s.value);
    case 's':
      return formatMs(s.value * 1000);
    case 'bytes':
      return formatBytes(s.value);
    case 'ops':
      return `${s.value.toLocaleString(undefined, { maximumFractionDigits: 1 })}/s`;
    default:
      return s.value.toLocaleString(undefined, { maximumFractionDigits: 1 });
  }
}

function formatBytes(b: number): string {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let i = 0;
  while (b >= 1024 && i < units.length - 1) {
    b /= 1024;
    i++;
  }
  return `${b.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

function formatUs(us: number): string {
  return us >= 1000 ? formatMs(us / 1000) : `${Math.round(us)}µs`;
}

const getStyles = (theme: GrafanaTheme2) => ({
  section: css`
    display: flex;
    flex-direction: column;
  `,
  sectionTitle: css`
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
  grid: css`
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(420px, 100%), 1fr));
    gap: ${theme.spacing(1.5)};
  `,
  card: css`
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    padding: ${theme.spacing(1.5)};
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
    min-width: 0;
  `,
  cardHead: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    min-width: 0;
  `,
  address: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    min-width: 0;
  `,
  matched: css`
    margin-left: auto;
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    white-space: nowrap;
    cursor: help;
  `,
  stats: css`
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(130px, 1fr));
    gap: ${theme.spacing(1, 1.5)};
    margin: 0;
  `,
  stat: css`
    display: flex;
    flex-direction: column;
    gap: 2px;
    dt {
      font-size: ${theme.typography.bodySmall.fontSize};
      color: ${theme.colors.text.secondary};
    }
    dd {
      margin: 0;
      font-variant-numeric: tabular-nums;
      color: ${theme.colors.text.primary};
    }
  `,
  warn: css`
    color: ${theme.colors.warning.text} !important;
  `,
  bad: css`
    color: ${theme.colors.error.text} !important;
  `,
  commands: css`
    width: 100%;
    border-collapse: collapse;
    font-size: ${theme.typography.bodySmall.fontSize};
    th {
      text-align: left;
      font-weight: ${theme.typography.fontWeightMedium};
      color: ${theme.colors.text.secondary};
      padding: ${theme.spacing(0.25, 0.5)};
      border-bottom: 1px solid ${theme.colors.border.weak};
    }
    td {
      padding: ${theme.spacing(0.25, 0.5)};
      font-variant-numeric: tabular-nums;
    }
  `,
  mono: css`
    font-family: ${theme.typography.fontFamilyMonospace};
  `,
  unmatched: css`
    list-style: none;
    margin: ${theme.spacing(1)} 0 0 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
    li {
      display: flex;
      flex-direction: column;
      gap: 2px;
    }
  `,
  hostLine: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    min-width: 0;
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    white-space: nowrap;
  `,
  reason: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    padding-left: ${theme.spacing(3)};
  `,
  note: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin: ${theme.spacing(1)} 0 0 0;
  `,
});
