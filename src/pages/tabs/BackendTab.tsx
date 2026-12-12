import React from 'react';
import { CollapsibleSection } from '../../components/CollapsibleSection';
import { LoadWhenVisible } from '../../components/LoadWhenVisible';
import { useStyles2 } from '@grafana/ui';
import { GrafanaTheme2 } from '@grafana/data';
import { css } from '@emotion/css';
import { ServerTab } from './ServerTab';
import { ServiceSummary } from './backend/ServiceSummary';
import { EndpointKind } from '../../api/client';
import { RuntimeTab } from './RuntimeTab';
import { RuntimeTimeline } from './backend/RuntimeTimeline';
import { JobsAndHandlers } from './backend/JobsAndHandlers';

interface BackendTabProps {
  service: string;
  namespace: string;
  fromMs: number;
  toMs: number;
  environment?: string;
  onViewTraces?: (spanName: string, status?: string) => void;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
}

/**
 * Backend tab — answers "the server side of my service": is the workload
 * healthy, and if not, is it the workload (RED — rate/errors/duration per
 * operation) or the resources (USE — CPU/memory/GC/pool saturation)?
 *
 * Merges the former standalone Endpoints and Runtime tabs into one tab with
 * two clearly-labeled sections, ordered symptom → cause (docs/ia-review-2.md,
 * rules 1/2/4). Reuses ServerTab and RuntimeTab verbatim — no panel logic is
 * reimplemented here, this component only adds section chrome around them.
 *
 * Jobs & handlers (cron jobs, WebSocket, RPC, RabbitMQ, event and queue handlers, from the
 * service's own counters) sits between them, and only when the service exports such counters.
 *
 * Endpoints is always expanded (it's the primary reason someone opens this
 * tab). Runtime is collapsed by default (rule 6: content-gate rather than
 * clutter when resources look nominal). This v1 always collapses regardless
 * of the actual data — a later refinement could auto-expand when resources
 * are genuinely saturated (CPU/mem/GC/pool thresholds), but that health
 * detection is deliberately not built yet to avoid over-engineering; tracked
 * as a follow-up.
 */
export function BackendTab({
  service,
  namespace,
  fromMs,
  toMs,
  environment,
  onViewTraces,
  onOpenEndpoint,
}: BackendTabProps) {
  const styles = useStyles2(getStyles);

  return (
    <div className={styles.container}>
      <ServiceSummary
        service={service}
        namespace={namespace}
        environment={environment}
        onOpenEndpoint={onOpenEndpoint}
      />

      <section className={styles.section}>
        <div className={styles.sectionHeader}>
          <h3 className={styles.sectionTitle}>All operations</h3>
          <span className={styles.sectionSubtitle}>
            Inbound, outbound, database, messaging and internal spans, from span metrics
          </span>
        </div>
        <LoadWhenVisible>
          <ServerTab
            service={service}
            namespace={namespace}
            fromMs={fromMs}
            toMs={toMs}
            environment={environment}
            onViewTraces={onViewTraces}
            onOpenEndpoint={onOpenEndpoint}
          />
        </LoadWhenVisible>
      </section>

      <LoadWhenVisible minHeight={0}>
        <JobsAndHandlers
          service={service}
          namespace={namespace}
          fromMs={fromMs}
          toMs={toMs}
          environment={environment}
        />
      </LoadWhenVisible>

      <section className={styles.section}>
        <CollapsibleSection label="Runtime and infrastructure — container and process resources" defaultOpen>
          <LoadWhenVisible>
            <RuntimeTimeline service={service} namespace={namespace} environment={environment} />
            <RuntimeTab service={service} namespace={namespace} environment={environment} fromMs={fromMs} toMs={toMs} />
          </LoadWhenVisible>
        </CollapsibleSection>
      </section>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(4)};
  `,
  section: css`
    display: flex;
    flex-direction: column;
  `,
  sectionHeader: css`
    display: flex;
    /* The description moves under the title when both don't fit (phones). */
    flex-wrap: wrap;
    align-items: baseline;
    gap: ${theme.spacing(1)};
    margin-bottom: ${theme.spacing(2)};
  `,
  sectionTitle: css`
    margin: 0;
    white-space: nowrap;
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    color: ${theme.colors.text.primary};
  `,
  sectionSubtitle: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
});
