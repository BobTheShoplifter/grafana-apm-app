import React, { useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { PluginPage } from '@grafana/runtime';
import { Alert, Badge, LoadingPlaceholder, RadioButtonGroup, Stack, useStyles2 } from '@grafana/ui';
import { GrafanaTheme2, PageLayoutType, dateTimeFormat } from '@grafana/data';
import { css } from '@emotion/css';
import { EndpointTracesResponse } from '../api/client';
import {
  getQueueDetail,
  getQueueTraces,
  parseQueueSegment,
  QueueDetailResponse,
  QueueKind,
  QueueService,
} from '../api/queues';
import { useTimeRange } from '../utils/timeRange';
import { sanitizeParam, useAppNavigate } from '../utils/navigation';
import { useFetch } from '../utils/useFetch';
import { useSettled } from '../utils/useSettled';
import { useInView } from '../utils/useInView';
import { usePluginDatasources, usePluginLabelOverrides } from '../utils/datasources';
import { useCapabilities, datasourceStatus } from '../utils/capabilities';
import { BackButton } from '../components/BackButton';
import { HeaderTimeControls } from '../components/HeaderTimeControls';
import { TraceDrawer } from '../components/TraceDrawer/TraceDrawer';
import { getTableStyles } from '../components/SortableTable';
import { LoadWarnings, PageNote, Section, useFetchStatus } from './endpoint/Section';
import { RecentTraces, TraceScatter, TraceViewToggle, useTraceListState } from './endpoint/TraceViews';
import { traceListCaption } from './endpoint/traceSort';
import { formatMs } from './endpoint/format';
import { useStableScene } from './endpoint/useStableScene';
import { consumersUnknown, QueueRoleBadge, QueueStatePills, starving, UNKNOWN_CONSUMERS } from './queues/QueueParts';
import { buildQueueScene, QueueSceneInput, updateQueueScene } from './queues/queueScene';
import {
  brokerScopeNote,
  destinationNoun,
  displayName,
  formatAge,
  formatCount,
  formatPerSecond,
  queuePageParams,
  queuePagePath,
  queueTraceSampleNote,
  roleLabel,
  systemLabel,
} from './queues/queueModel';

/**
 * One queue: whether its consumers keep up (published against processed, backlog, consumers),
 * how long messages wait and take, who publishes and who consumes, and its slowest and failed
 * consumer traces in the trace drawer.
 */
function QueueDetail() {
  const params = useParams<{ system: string; name: string }>();
  const system = params.system === '_' ? '' : parseQueueSegment(params.system ?? '');
  const name = parseQueueSegment(params.name ?? '');
  const [searchParams] = useSearchParams();
  const kind: QueueKind = searchParams.get('kind') === 'exchange' ? 'exchange' : 'queue';
  const envFilter = sanitizeParam(searchParams.get('environment') ?? '');
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const { from, to, fromMs, toMs } = useTimeRange();
  const ds = usePluginDatasources(envFilter || undefined);
  const labelOverrides = usePluginLabelOverrides();
  const { caps } = useCapabilities();
  const tracesUid = ds.tracesUid ?? '';

  const detail = useFetch<QueueDetailResponse>(
    () => getQueueDetail(system, name, kind, fromMs, toMs, tracesUid || undefined, envFilter || undefined),
    [system, name, kind, fromMs, toMs, tracesUid, envFilter],
    { skip: !name }
  );
  const d = detail.data;
  const status = useFetchStatus(detail);
  const q = d?.queue;

  const sampleNote =
    d?.traces.mode === 'traces' && d.traces.pairs > 0
      ? `${d.traces.pairs} messages from ${d.traces.traces} sampled traces.`
      : undefined;
  const sceneInput: QueueSceneInput | undefined = d
    ? { timeline: d.timeline, from, to, loading: detail.stale, sampleNote }
    : undefined;
  const scene = useStableScene(
    name ? `${system}|${kind}|${name}` : null,
    sceneInput,
    buildQueueScene,
    updateQueueScene
  );

  // The trace list waits for the numbers at the top (10s at most) and to be scrolled to.
  const topSettled = useSettled(!!detail.data || !!detail.error || !name);
  const [tracesRef, tracesVisible] = useInView('400px', topSettled);
  const [traceList, setTraceList] = useTraceListState('qt');
  const [traceStatus, setTraceStatus] = useState<'' | 'error'>('');
  const slowest = traceList.view === 'slowest';
  const traces = useFetch<EndpointTracesResponse>(
    () =>
      getQueueTraces(
        system,
        name,
        kind,
        fromMs,
        toMs,
        tracesUid,
        traceStatus || undefined,
        slowest ? { order: 'slowest' } : undefined,
        envFilter || undefined
      ),
    [system, name, kind, fromMs, toMs, tracesUid, traceStatus, slowest, envFilter],
    { skip: !name || !tracesUid || !tracesVisible }
  );

  const openService = (s: QueueService) =>
    appNavigate(`services/${encodeURIComponent(s.namespace || '_')}/${encodeURIComponent(s.service)}`);
  const noun = destinationNoun(system, kind);
  const traceSide = kind === 'exchange' || (q && q.consumers.length === 0) ? 'producer' : 'consumer';

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.container}>
        <div className={styles.header}>
          <BackButton
            label="Queues"
            onClick={() => appNavigate('queues', envFilter ? { environment: envFilter } : undefined)}
          />
          <div className={styles.headerRight}>
            <HeaderTimeControls />
          </div>
        </div>

        <div className={styles.titleRow}>
          <h2 className={styles.title} title={name}>
            {displayName({ name, kind })}
          </h2>
          <Badge text={`${systemLabel(system)} ${noun}`} color="blue" />
          {q && <QueueRoleBadge role={q.role} />}
          {q && <QueueStatePills states={q.states} />}
        </div>

        <LoadWarnings error={detail.error} hasData={!!d} incomplete={d?.incomplete} source="spanmetrics" />
        <PageNote text={brokerScopeNote(d?.brokerScope ?? '', envFilter)} />
        {detail.loading && !d && <LoadingPlaceholder text="Reading the queue's spans and broker metrics…" />}
        {d && !d.found && (
          <Alert severity="info" title={`No ${noun} named "${name}" in this window`}>
            {d.note}
          </Alert>
        )}

        {d && q && d.found && (
          <>
            <div className={status ? styles.statsDimmed : styles.stats} data-testid="queue-stats">
              <Stat
                label="Published"
                value={`${q.publishEstimated ? '~' : ''}${formatPerSecond(q.publishRate)}`}
                hint={
                  q.published > 0
                    ? 'Producer spans naming this destination (every message)'
                    : q.publishRate > 0
                      ? 'The producers sampled traces tie to this queue, at their exact rates'
                      : 'No producer known'
                }
              />
              <Stat
                label="Processed"
                value={formatPerSecond(q.processRate)}
                hint="Consumer spans (every message), summed over the consumer services: a topic two consumer groups read counts each message once per group"
              />
              <Stat
                label="Failed"
                value={q.processed > 0 ? `${q.processErrorRate.toFixed(q.processErrorRate < 1 ? 2 : 1)}%` : '–'}
                bad={q.processErrors > 0}
                hint={`${formatCount(q.processErrors)} of ${formatCount(q.processed)} processed`}
              />
              <Stat
                label="Processing p50 / p95"
                value={q.processed > 0 ? `${formatMs(q.processP50Ms)} / ${formatMs(q.processP95Ms)}` : '–'}
              />
              <Stat
                label="Time in queue p50 / p95"
                value={q.timeInQueue ? `${formatMs(q.timeInQueue.p50Ms)} / ${formatMs(q.timeInQueue.p95Ms)}` : '–'}
                hint={
                  q.timeInQueue
                    ? `Sampled traces: ${q.timeInQueue.samples} messages`
                    : d.traces.mode === 'traces'
                      ? 'No producer/consumer pair in the sampled traces'
                      : (d.traces.note ?? 'No traces')
                }
              />
              <Stat
                label="Backlog"
                value={q.broker ? formatCount(q.broker.backlog) : '–'}
                bad={!!q.broker?.growing}
                hint={
                  q.broker
                    ? `${formatCount(q.broker.ready)} ready, ${formatCount(q.broker.unacked)} unacknowledged${q.broker.oldestAgeSec !== undefined ? `; oldest waited ${formatAge(q.broker.oldestAgeSec)}` : ''}`
                    : 'No broker metrics'
                }
              />
              <Stat
                label="Consumers"
                value={q.broker ? (consumersUnknown(q.broker) ? '?' : formatCount(q.broker.consumers)) : '–'}
                bad={!!q.broker && starving(q.broker, q.role)}
                hint={
                  !q.broker
                    ? 'No broker metrics'
                    : consumersUnknown(q.broker)
                      ? UNKNOWN_CONSUMERS
                      : `Most in the window: ${formatCount(q.broker.consumersSeen)}${q.broker.consumersUnknown ? '; one instance reports no count' : ''}`
                }
              />
            </div>

            {(q.role || (d.related?.length ?? 0) > 0) && (
              <Section
                title={q.role ? `${roleLabel(q.role)} queue` : 'Dead-letter and retry queues'}
                icon="envelope"
                status={status}
              >
                {q.role === 'dead-letter' && (
                  <p className={styles.note}>
                    Each message here is one {q.source ? `the consumer of ${q.source}` : 'a consumer'} gave up on:
                    rejected after its retries, expired or overflowed. None of them was processed, so they want a look
                    (and fixing or moving back to their queue) rather than to sit here.
                  </p>
                )}
                {q.role === 'retry' && (
                  <p className={styles.note}>
                    Messages wait here out a delay, then go back to {q.source || 'their queue'}. No consumer is normal;
                    a backlog that keeps growing is not.
                  </p>
                )}
                {(d.related?.length ?? 0) > 0 && (
                  <table className={styles.table} data-testid="queue-related">
                    <thead>
                      <tr>
                        <th>Queue</th>
                        <th style={{ textAlign: 'right' }}>Backlog</th>
                        <th>State</th>
                      </tr>
                    </thead>
                    <tbody>
                      {d.related!.map((r) => (
                        <tr
                          key={r.name}
                          className={styles.clickableRow}
                          onClick={() =>
                            appNavigate(
                              queuePagePath({ system, name: r.name }),
                              queuePageParams({ kind: 'queue' }, envFilter)
                            )
                          }
                        >
                          <td>
                            {r.name} <QueueRoleBadge role={r.role} />
                          </td>
                          <td className={styles.numCell}>{r.backlog !== undefined ? formatCount(r.backlog) : '–'}</td>
                          <td>
                            <QueueStatePills states={r.states} />
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </Section>
            )}

            {scene && (
              <div className={styles.charts}>
                <scene.Component model={scene} />
              </div>
            )}

            <div className={styles.sides}>
              <Section title="Producers" icon="arrow-right" status={status}>
                <ServiceTable
                  rows={q.producers}
                  side="producer"
                  queueName={name}
                  onOpen={openService}
                  empty={
                    kind === 'queue' && q.published === 0
                      ? 'No producer span names this queue, and sampled traces tied none to it.'
                      : 'No producer spans in the window.'
                  }
                />
                {d.routingKeys && d.routingKeys.length > 0 && (
                  <p className={styles.note}>Routing keys seen in sampled traces: {d.routingKeys.join(', ')}</p>
                )}
                {d.routesTo && d.routesTo.length > 0 && (
                  <p className={styles.note}>
                    Routes to:{' '}
                    {d.routesTo.map((queue, i) => (
                      <React.Fragment key={queue}>
                        {i > 0 && ', '}
                        <a
                          className={styles.link}
                          onClick={() =>
                            appNavigate(
                              queuePagePath({ system, name: queue }),
                              queuePageParams({ kind: 'queue' }, envFilter)
                            )
                          }
                        >
                          {queue}
                        </a>
                      </React.Fragment>
                    ))}{' '}
                    (sampled traces)
                  </p>
                )}
              </Section>
              <Section title="Consumers" icon="users-alt" status={status}>
                <ServiceTable
                  rows={q.consumers}
                  side="consumer"
                  queueName={name}
                  onOpen={openService}
                  empty="No consumer spans in the window."
                />
              </Section>
            </div>

            {q.broker && q.broker.instances.length > 0 && (
              <Section title="Broker" icon="layer-group" status={status} defaultOpen={q.broker.instances.length > 1}>
                <table className={styles.table}>
                  <thead>
                    <tr>
                      <th>Broker</th>
                      <th>Virtual host</th>
                      <th className={styles.right}>Ready</th>
                      <th className={styles.right}>Unacknowledged</th>
                      <th className={styles.right}>Consumers</th>
                      <th className={styles.right}>Most consumers</th>
                      <th className={styles.right}>Oldest message</th>
                    </tr>
                  </thead>
                  <tbody>
                    {q.broker.instances.map((b) => (
                      <tr key={`${b.broker}|${b.vhost}`}>
                        <td>
                          {b.broker || '–'}
                          {!b.scoped && (
                            <span
                              className={styles.muted}
                              title="This broker's metrics are not tied to the environment"
                            >
                              {' '}
                              (any environment)
                            </span>
                          )}
                        </td>
                        <td>{b.vhost || '–'}</td>
                        <td className={styles.numCell}>{formatCount(b.ready)}</td>
                        <td className={styles.numCell}>{formatCount(b.unacked)}</td>
                        <td
                          className={starving(b, q.role) ? styles.errorCell : styles.numCell}
                          title={consumersUnknown(b) ? UNKNOWN_CONSUMERS : undefined}
                        >
                          {consumersUnknown(b) ? '?' : formatCount(b.consumers)}
                        </td>
                        <td className={styles.numCell}>{formatCount(b.consumersSeen)}</td>
                        <td className={styles.numCell}>
                          {b.oldestAgeSec !== undefined ? formatAge(b.oldestAgeSec) : '–'}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </Section>
            )}

            {tracesUid && (
              <Section
                title={traceSide === 'consumer' ? 'Consumer traces' : 'Producer traces'}
                icon="gf-traces"
                right={
                  <Stack direction="row" gap={1}>
                    <TraceViewToggle state={traceList} onChange={setTraceList} />
                    <RadioButtonGroup<'' | 'error'>
                      size="sm"
                      value={traceStatus}
                      onChange={(v) => setTraceStatus(v === 'error' ? 'error' : '')}
                      options={[
                        { label: 'All', value: '' },
                        { label: 'Failed', value: 'error' },
                      ]}
                    />
                  </Stack>
                }
              >
                <div ref={tracesRef} />
                {((traces.loading && !traces.data) || traces.stale) && (
                  <LoadingPlaceholder text={slowest ? 'Finding the slowest messages…' : 'Sampling messages…'} />
                )}
                {traces.data && (
                  <>
                    <TraceScatter
                      points={traces.data.points}
                      fromMs={traces.data.from ?? fromMs}
                      toMs={traces.data.to ?? toMs}
                    />
                    {traces.data.traces.length > 0 ? (
                      <RecentTraces
                        rows={traces.data.traces}
                        showName
                        sort={traceList.sort}
                        onSort={(sort) => setTraceList({ ...traceList, sort })}
                        caption={traceListCaption(traces.data, traceList.view, fromMs)}
                      />
                    ) : (
                      <p className={styles.muted}>{traces.data.note ?? 'No messages in the window.'}</p>
                    )}
                  </>
                )}
              </Section>
            )}
            {d.traces.from ? (
              <PageNote
                text={queueTraceSampleNote(
                  d.traces,
                  `${dateTimeFormat(d.traces.from, { format: 'MMM DD HH:mm' })} to ${dateTimeFormat(d.traces.to ?? toMs, { format: 'MMM DD HH:mm' })}`
                )}
              />
            ) : null}
          </>
        )}
      </div>

      <TraceDrawer
        tracesUid={ds.tracesUid}
        logsUid={datasourceStatus(caps?.lokiByEnv, caps?.loki, envFilter)?.available !== false ? ds.logsUid : undefined}
        logsServiceLabel={labelOverrides.logsServiceNameLabel}
        clusterFilter={!ds.isLogsEnvSpecific ? envFilter || undefined : undefined}
        clusterLabel={labelOverrides.deploymentEnvLabel}
      />
    </PluginPage>
  );
}

function Stat({ label, value, hint, bad }: { label: string; value: string; hint?: string; bad?: boolean }) {
  const styles = useStyles2(getStyles);
  return (
    <div className={styles.stat} title={hint}>
      <span className={styles.statLabel}>{label}</span>
      <span className={bad ? styles.statValueBad : styles.statValue}>{value}</span>
    </div>
  );
}

/** A queue's producers or consumers, each linking to its service page. */
function ServiceTable({
  rows,
  side,
  queueName,
  onOpen,
  empty,
}: {
  rows: QueueService[];
  side: 'producer' | 'consumer';
  queueName: string;
  onOpen: (s: QueueService) => void;
  empty: string;
}) {
  const styles = useStyles2(getStyles);
  if (rows.length === 0) {
    return <p className={styles.muted}>{empty}</p>;
  }
  const viaColumn = side === 'producer' && rows.some((r) => r.via && r.via !== queueName);
  return (
    <table className={styles.table}>
      <thead>
        <tr>
          <th>Service</th>
          <th>Operation</th>
          {viaColumn && <th>Via</th>}
          <th className={styles.right}>Rate</th>
          <th className={styles.right}>Failed</th>
          {side === 'consumer' && <th className={styles.right}>p95</th>}
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => (
          <tr
            key={`${r.service}|${r.namespace}|${r.operation}`}
            className={styles.clickableRow}
            onClick={() => onOpen(r)}
          >
            <td className={styles.nameCell} title={r.namespace ? `${r.service} (${r.namespace})` : r.service}>
              {r.service}
              {r.namespace && <span className={styles.muted}> · {r.namespace}</span>}
            </td>
            <td className={styles.op} title={r.operation}>
              {r.operation}
            </td>
            {viaColumn && (
              <td
                title={
                  r.share !== undefined && r.share < 0.999
                    ? `${Math.round(r.share * 100)}% of its traced messages came here`
                    : undefined
                }
              >
                {r.via === '<default>' ? 'default exchange' : r.via}
                {r.share !== undefined && r.share < 0.999 && (
                  <span className={styles.muted}> · {Math.round(r.share * 100)}%</span>
                )}
              </td>
            )}
            <td className={styles.numCell}>{formatPerSecond(r.rate)}</td>
            <td className={r.errors > 0 ? styles.errorCell : styles.numCell}>
              {r.count > 0 ? `${r.errorRate.toFixed(r.errorRate < 1 ? 2 : 1)}%` : '–'}
            </td>
            {side === 'consumer' && <td className={styles.numCell}>{r.p95Ms ? formatMs(r.p95Ms) : '–'}</td>}
          </tr>
        ))}
      </tbody>
    </table>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(2)};
  `,
  header: css`
    display: flex;
    align-items: center;
  `,
  headerRight: css`
    margin-left: auto;
  `,
  titleRow: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
  `,
  title: css`
    margin: 0;
    font-size: ${theme.typography.h2.fontSize};
    word-break: break-all;
  `,
  stats: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(4)};
    padding: ${theme.spacing(2, 3)};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
  `,
  statsDimmed: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(4)};
    padding: ${theme.spacing(2, 3)};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.default};
    background: ${theme.colors.background.secondary};
    opacity: 0.6;
  `,
  stat: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(0.5)};
  `,
  statLabel: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  statValue: css`
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
  `,
  statValueBad: css`
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.error.text};
  `,
  charts: css`
    min-height: 460px;
  `,
  sides: css`
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(420px, 1fr));
    gap: ${theme.spacing(2)};
  `,
  op: css`
    max-width: 260px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    color: ${theme.colors.text.secondary};
  `,
  right: css`
    text-align: right;
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
  note: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    margin: ${theme.spacing(1, 0, 0)};
  `,
  link: css`
    color: ${theme.colors.text.link};
    cursor: pointer;
  `,
});

export default QueueDetail;
