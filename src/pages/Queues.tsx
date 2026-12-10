import React, { useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { PluginPage } from '@grafana/runtime';
import { Alert, Combobox, FilterPill, Icon, Input, LoadingPlaceholder, useStyles2, useTheme2 } from '@grafana/ui';
import { GrafanaTheme2, PageLayoutType } from '@grafana/data';
import { css } from '@emotion/css';
import { getQueueLinks, getQueues, QueueLinksResponse, QueuesResponse, QueueService } from '../api/queues';
import { useTimeRange } from '../utils/timeRange';
import { sanitizeParam, useAppNavigate } from '../utils/navigation';
import { useFetch } from '../utils/useFetch';
import { useSettled } from '../utils/useSettled';
import { useUrlParams } from '../utils/useUrlState';
import { useConfiguredEnvironments, usePluginDatasources } from '../utils/datasources';
import { HeaderTimeControls } from '../components/HeaderTimeControls';
import { SortHeader, getTableStyles, useTableSort } from '../components/SortableTable';
import { formatMs } from './endpoint/format';
import { LoadWarnings, PageNote } from './endpoint/Section';
import {
  BacklogCell,
  ConsumersCell,
  QueueRoleBadge,
  QueueStatePills,
  RateCell,
  ServiceChips,
  TimeInQueueCell,
} from './queues/QueueParts';
import {
  QueueSortField,
  brokerScopeNote,
  destinationNoun,
  displayName,
  matchesQueueSearch,
  needsAttention,
  queueKey,
  queuePageParams,
  queuePagePath,
  sortRow,
  systemLabel,
  visibleQueueRows,
} from './queues/queueModel';

/**
 * The Queues page: every message queue the services publish to or consume from, with whether
 * consumers keep up. Rates, errors and durations from span metrics (every message); backlog and
 * consumers from the broker's own metrics when it exports them; time in queue and which
 * producer feeds a RabbitMQ queue from sampled traces, loaded after the table.
 */
/** The queuesSystem value for queues without a messaging system. */
const NO_SYSTEM = '_';

function Queues() {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const appNavigate = useAppNavigate();
  const [searchParams] = useSearchParams();
  const setUrl = useUrlParams();
  const envFilter = sanitizeParam(searchParams.get('environment') ?? '');
  const search = searchParams.get('queuesQ') ?? '';
  // null: every system. Queues without a messaging system have system '' ("Messaging"), kept
  // in the URL as "_" since an empty value means no filter.
  const systemParam = searchParams.get('queuesSystem');
  const systemFilter = systemParam === null ? null : systemParam === NO_SYSTEM ? '' : systemParam;
  const attentionOnly = searchParams.get('queuesView') === 'attention';
  const { fromMs, toMs } = useTimeRange();
  const configuredEnvs = useConfiguredEnvironments();
  const ds = usePluginDatasources(envFilter || undefined);
  const tracesUid = ds.tracesUid ?? '';

  const list = useFetch<QueuesResponse>(
    () => getQueues(fromMs, toMs, envFilter || undefined),
    [fromMs, toMs, envFilter]
  );
  // The trace sample waits for the table: its Tempo searches would compete with the numbers.
  const listSettled = useSettled(!!list.data || !!list.error);
  const links = useFetch<QueueLinksResponse>(
    () => getQueueLinks(fromMs, toMs, tracesUid, envFilter || undefined),
    [fromMs, toMs, tracesUid, envFilter],
    { skip: !tracesUid || !listSettled }
  );
  // The trace sample of another environment, traces datasource or window length is not this
  // list's: while it reloads, its cells wait instead of mixing the old answer into new numbers.
  // A refresh of the same window keeps showing the previous sample.
  const linksKey = `${envFilter}|${tracesUid}|${Math.round((toMs - fromMs) / 60_000)}`;
  const [linksOf, setLinksOf] = useState<{ data: QueueLinksResponse; key: string } | null>(null);
  if (links.data && !links.stale && linksOf?.data !== links.data) {
    setLinksOf({ data: links.data, key: linksKey });
  }
  const linksData = links.data && linksOf?.data === links.data && linksOf.key === linksKey ? links.data : null;
  const linksPending = !!tracesUid && !linksData && !links.error;

  const rows = useMemo(
    () => visibleQueueRows(list.data?.queues ?? [], linksData, linksPending),
    [list.data, linksData, linksPending]
  );
  const systems = useMemo(() => {
    const counts = new Map<string, number>();
    for (const r of rows) {
      counts.set(r.system, (counts.get(r.system) ?? 0) + 1);
    }
    return [...counts.entries()].sort((a, b) => b[1] - a[1]);
  }, [rows]);
  const attentionCount = rows.filter(needsAttention).length;

  const { sortField, sortDir, toggleSort, comparator } = useTableSort<QueueSortField>('attention', 'desc', 'queues');
  const shown = rows
    .filter((r) => (systemFilter === null || r.system === systemFilter) && (!attentionOnly || needsAttention(r)))
    .filter((r) => matchesQueueSearch(r, search))
    .map(sortRow)
    .sort(comparator);

  const openService = (s: QueueService) =>
    appNavigate(`services/${encodeURIComponent(s.namespace || '_')}/${encodeURIComponent(s.service)}`);

  const scopeNote = brokerScopeNote(list.data?.brokerScope ?? '', envFilter);
  const linksNote = (() => {
    const l = linksData;
    if (!tracesUid) {
      return 'No traces datasource: time in queue and the producers of RabbitMQ queues are not shown.';
    }
    if (!l) {
      return null;
    }
    if (l.mode !== 'traces') {
      return `Time in queue: ${l.note ?? 'no trace sample'}.`;
    }
    const part = l.from > fromMs + 60_000 ? ' in the last 24 hours of the window' : '';
    return `Time in queue and the producers of RabbitMQ queues come from ${l.pairs} producer/consumer pairs in ${l.traces} sampled traces${part}.`;
  })();

  const header = (field: QueueSortField, label: string) => (
    <SortHeader field={field} label={label} sortField={sortField} sortDir={sortDir} onSort={toggleSort} />
  );

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.container}>
        <div className={styles.headerRow}>
          <p className={styles.description}>
            Message queues your services publish to and consume from: are consumers keeping up, are messages waiting,
            and who is on each side.
          </p>
          <HeaderTimeControls />
        </div>

        <div className={styles.filters}>
          <Input
            prefix={<Icon name="search" />}
            placeholder="Search queues and services…"
            width={32}
            value={search}
            onChange={(e) => setUrl({ queuesQ: e.currentTarget.value }, { replace: true })}
          />
          {configuredEnvs.length > 0 && (
            <Combobox
              options={[
                { label: 'All environments', value: '' },
                ...configuredEnvs.map((e) => ({ label: e, value: e })),
              ]}
              value={envFilter}
              onChange={(v) => setUrl({ environment: v?.value ?? '' }, { replace: true })}
              width={24}
              placeholder="Environment"
            />
          )}
          {/* Also while a filter is on, so one that matches nothing here can still be cleared. */}
          {(systems.length > 1 || systemFilter !== null) && (
            <span className={styles.pills}>
              <FilterPill
                label="All systems"
                selected={systemFilter === null}
                onClick={() => setUrl({ queuesSystem: null })}
              />
              {systems.map(([s, n]) => (
                <FilterPill
                  key={s || NO_SYSTEM}
                  label={`${systemLabel(s)} (${n})`}
                  selected={systemFilter === s}
                  onClick={() => setUrl({ queuesSystem: systemFilter === s ? null : s || NO_SYSTEM })}
                />
              ))}
            </span>
          )}
          <FilterPill
            label={`Needs attention (${attentionCount} of ${rows.length})`}
            selected={attentionOnly}
            onClick={() => setUrl({ queuesView: attentionOnly ? null : 'attention' })}
          />
        </div>

        <LoadWarnings
          error={list.error}
          hasData={!!list.data}
          incomplete={list.data?.incomplete}
          source="spanmetrics"
        />
        <PageNote text={scopeNote} />

        {list.loading && !list.data && <LoadingPlaceholder text="Reading every producer and consumer span…" />}

        {list.data && rows.length === 0 && !linksPending && (
          <Alert severity="info" title="No queues in this window">
            No producer or consumer spans, and no broker metrics with queue depths. Queues show up here when services
            are instrumented with OpenTelemetry messaging instrumentation (spans of kind producer and consumer), and the
            broker&apos;s numbers when it exports Prometheus metrics per queue (RabbitMQ&apos;s detailed metrics).
          </Alert>
        )}

        {rows.length > 0 && (
          <div className={list.stale ? styles.dimmed : undefined}>
            <table className={styles.table} data-testid="queues-table">
              {/* The table lays out fixed: without widths every column got the same share and the
                  queue names, the one thing to read, were cut. */}
              <colgroup>
                <col style={{ width: '22%' }} />
                <col style={{ width: '15%' }} />
                <col span={7} />
              </colgroup>
              <thead>
                <tr>
                  {header('name', 'Queue')}
                  <th scope="col">Producers → consumers</th>
                  {header('publishRate', 'Published')}
                  {header('processRate', 'Processed')}
                  {header('processErrorRate', 'Errors')}
                  {header('processP95Ms', 'Process p95')}
                  {header('timeInQueueMs', 'Time in queue')}
                  {header('backlog', 'Backlog')}
                  {header('consumers', 'Consumers')}
                </tr>
              </thead>
              <tbody>
                {shown.map(({ row }) => (
                  <tr
                    key={queueKey(row)}
                    className={styles.clickableRow}
                    onClick={() => appNavigate(queuePagePath(row), queuePageParams(row, envFilter))}
                  >
                    <td className={styles.queueCell}>
                      <div className={styles.queueName} title={row.name}>
                        {displayName(row)}
                      </div>
                      <div className={styles.queueMeta}>
                        {systemLabel(row.system)} {destinationNoun(row.system, row.kind)}
                        <QueueRoleBadge role={row.role} />
                        <QueueStatePills states={row.states} />
                      </div>
                    </td>
                    <td>
                      <span className={styles.flow}>
                        <ServiceChips services={row.producers} onOpen={openService} />
                        <Icon name="arrow-right" size="sm" className={styles.arrow} />
                        <ServiceChips services={row.consumers} onOpen={openService} />
                      </span>
                    </td>
                    <td className={styles.numCell}>
                      {row.kind === 'queue' && row.published === 0 && linksPending && row.system === 'rabbitmq' ? (
                        <span className={styles.muted}>…</span>
                      ) : (
                        <RateCell
                          value={row.publishRate}
                          series={row.published > 0 ? row.publishSeries : undefined}
                          color={theme.visualization.getColorByName('blue')}
                          prefix={row.publishEstimated ? '~' : undefined}
                          title={
                            row.publishEstimated
                              ? "Estimated: the producers' exact rates split between queues by sampled traces"
                              : undefined
                          }
                        />
                      )}
                    </td>
                    <td className={styles.numCell}>
                      {row.processed > 0 ? (
                        <RateCell
                          value={row.processRate}
                          series={row.processSeries}
                          color={theme.visualization.getColorByName('green')}
                        />
                      ) : (
                        <span className={styles.muted}>–</span>
                      )}
                    </td>
                    <td className={row.processErrors > 0 ? styles.errorCell : styles.numCell}>
                      {row.processed > 0 ? `${row.processErrorRate.toFixed(row.processErrorRate < 1 ? 2 : 1)}%` : '–'}
                    </td>
                    <td className={styles.numCell}>{row.processed > 0 ? formatMs(row.processP95Ms) : '–'}</td>
                    <td className={styles.numCell}>
                      <TimeInQueueCell row={row} pending={linksPending} />
                    </td>
                    <td className={styles.numCell}>
                      <BacklogCell row={row} />
                    </td>
                    <td className={styles.numCell}>
                      <ConsumersCell row={row} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {shown.length === 0 && <p className={styles.muted}>No queues match the filters.</p>}
          </div>
        )}
        <div className={styles.notes}>
          <PageNote text={linksNote} />
        </div>
      </div>
    </PluginPage>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1.5)};
  `,
  headerRow: css`
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: ${theme.spacing(1)};
    flex-wrap: wrap;
  `,
  description: css`
    color: ${theme.colors.text.secondary};
    margin: 0;
  `,
  filters: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1.5)};
    flex-wrap: wrap;
  `,
  pills: css`
    display: inline-flex;
    gap: ${theme.spacing(0.5)};
    flex-wrap: wrap;
  `,
  queueCell: css`
    max-width: 360px;
  `,
  queueName: css`
    font-weight: ${theme.typography.fontWeightMedium};
    color: ${theme.colors.text.link};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  queueMeta: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin-top: ${theme.spacing(0.25)};
  `,
  flow: css`
    display: inline-flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.5)};
  `,
  arrow: css`
    color: ${theme.colors.text.secondary};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  dimmed: css`
    opacity: 0.6;
    transition: opacity 150ms;
  `,
  notes: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.5)};
  `,
});

export default Queues;
