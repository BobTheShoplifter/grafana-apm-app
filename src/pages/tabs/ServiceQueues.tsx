import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { LoadingPlaceholder, useStyles2, useTheme2 } from '@grafana/ui';
import { getServiceQueues, QueueRow, ServiceQueuesResponse } from '../../api/queues';
import { getTableStyles } from '../../components/SortableTable';
import { useFetch } from '../../utils/useFetch';
import { formatMs } from '../endpoint/format';
import { BacklogCell, ConsumersCell, QueueRoleBadge, QueueStatePills, RateCell } from '../queues/QueueParts';
import { destinationNoun, displayName, queueKey, systemLabel } from '../queues/queueModel';

interface ServiceQueuesProps {
  service: string;
  namespace: string;
  fromMs: number;
  toMs: number;
  environment?: string;
  onOpenQueue: (row: QueueRow) => void;
}

/**
 * The queues a service consumes from and the destinations it publishes to (span metrics, with
 * the broker's backlog and consumers), each opening its queue page. Renders nothing for a
 * service that does no messaging.
 */
export function ServiceQueues({ service, namespace, fromMs, toMs, environment, onOpenQueue }: ServiceQueuesProps) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const { data, loading, error } = useFetch<ServiceQueuesResponse>(
    () => getServiceQueues(namespace, service, fromMs, toMs, environment),
    [namespace, service, fromMs, toMs, environment]
  );
  if (loading && !data) {
    return <LoadingPlaceholder text="Looking for queues…" />;
  }
  if (error && !data) {
    return <p className={styles.muted}>Could not load the queues: {error}</p>;
  }
  if (!data || (data.consumes.length === 0 && data.produces.length === 0)) {
    return null;
  }
  const blue = theme.visualization.getColorByName('blue');
  const green = theme.visualization.getColorByName('green');
  const nameCell = (r: QueueRow) => (
    <td className={styles.queueCell}>
      <div className={styles.queueName} title={r.name}>
        {displayName(r)}
      </div>
      <div className={styles.meta}>
        {systemLabel(r.system)} {destinationNoun(r.system, r.kind)}
        <QueueRoleBadge role={r.role} />
        <QueueStatePills states={r.states} />
      </div>
    </td>
  );
  return (
    <div className={styles.section} data-testid="service-queues">
      <h3 className={styles.sectionTitle}>Queues</h3>
      <p className={styles.sectionSubtitle}>
        Queues {service} consumes from and destinations it publishes to, from its producer and consumer spans. Open one
        for its backlog, time in queue and traces.
      </p>
      {data.consumes.length > 0 && (
        <>
          <div className={styles.groupLabel}>Consumes from</div>
          <table className={styles.table}>
            <thead>
              <tr>
                <th>Queue</th>
                <th className={styles.right}>Processed</th>
                <th className={styles.right}>Failed</th>
                <th className={styles.right}>p95</th>
                <th className={styles.right}>Backlog</th>
                <th className={styles.right}>Consumers</th>
              </tr>
            </thead>
            <tbody>
              {data.consumes.map((r) => (
                <tr key={queueKey(r)} className={styles.clickableRow} onClick={() => onOpenQueue(r)}>
                  {nameCell(r)}
                  <td className={styles.numCell}>
                    <RateCell value={r.processRate} series={r.processSeries} color={green} />
                  </td>
                  <td className={r.processErrors > 0 ? styles.errorCell : styles.numCell}>
                    {`${r.processErrorRate.toFixed(r.processErrorRate < 1 ? 2 : 1)}%`}
                  </td>
                  <td className={styles.numCell}>{formatMs(r.processP95Ms)}</td>
                  <td className={styles.numCell}>
                    <BacklogCell row={r} />
                  </td>
                  <td className={styles.numCell}>
                    <ConsumersCell row={r} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      {data.produces.length > 0 && (
        <>
          <div className={styles.groupLabel}>Publishes to</div>
          <table className={styles.table}>
            <thead>
              <tr>
                <th>Destination</th>
                <th className={styles.right}>Published</th>
                <th>Consumed by</th>
              </tr>
            </thead>
            <tbody>
              {data.produces.map((r) => (
                <tr key={queueKey(r)} className={styles.clickableRow} onClick={() => onOpenQueue(r)}>
                  {nameCell(r)}
                  <td className={styles.numCell}>
                    <RateCell value={r.publishRate} series={r.publishSeries} color={blue} />
                  </td>
                  <td className={styles.muted}>
                    {r.consumers.length > 0
                      ? [...new Set(r.consumers.map((c) => c.service))].join(', ')
                      : r.kind === 'exchange'
                        ? 'Open the exchange to see the queues it feeds'
                        : '–'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  ...getTableStyles(theme),
  section: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
  `,
  sectionTitle: css`
    font-size: ${theme.typography.h4.fontSize};
    margin: 0;
  `,
  sectionSubtitle: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    margin: 0;
  `,
  groupLabel: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    color: ${theme.colors.text.secondary};
    text-transform: uppercase;
    letter-spacing: 0.5px;
    margin-top: ${theme.spacing(1)};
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
  meta: css`
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: ${theme.spacing(1)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  right: css`
    text-align: right;
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
  `,
});
