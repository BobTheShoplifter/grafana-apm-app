import React, { useCallback, useEffect } from 'react';
import { useSearchParams } from 'react-router-dom';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Badge, Button, Drawer, IconButton, useStyles2 } from '@grafana/ui';
import { EndpointKind } from '../../api/client';
import { HeaderTimeControls } from '../../components/HeaderTimeControls';
import { TRACE_ID_PARAM } from '../../components/TraceDrawer/traceLinks';
import { CHANGES_AT_PARAM } from './changeMarkers';
import { useUrlParams } from '../../utils/useUrlState';
import { EndpointView, splitMethod } from './EndpointView';

/** The URL parameters of the endpoint panel: the endpoint's name, and `consumer` for a consumer. */
export const ENDPOINT_PARAM = 'endpoint';
export const ENDPOINT_KIND_PARAM = 'endpointKind';

/** An endpoint of the service, as the list it was opened from orders them. */
export interface EndpointRef {
  name: string;
  kind: EndpointKind;
}

/** The URL changes that open an endpoint in the panel (or close it, for null). Pure. */
export function endpointParams(e: EndpointRef | null): Record<string, string | null> {
  return {
    [ENDPOINT_PARAM]: e?.name ?? null,
    [ENDPOINT_KIND_PARAM]: e?.kind === 'consumer' ? 'consumer' : null,
  };
}

/**
 * The endpoint a step of ↑/↓ moves to in the list the panel was opened from: null at either end,
 * or when the open endpoint is not in the list. Pure.
 */
export function stepEndpoint(order: EndpointRef[], current: EndpointRef, delta: number): EndpointRef | null {
  const i = order.findIndex((e) => e.name === current.name && e.kind === current.kind);
  if (i < 0) {
    return null;
  }
  return order[i + delta] ?? null;
}

/** Whether a key press belongs to a field being typed in rather than to the panel. */
function typingIn(target: EventTarget | null): boolean {
  const el = target as HTMLElement | null;
  if (!el || !el.tagName) {
    return false;
  }
  return el.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(el.tagName);
}

interface Props {
  namespace: string;
  service: string;
  /** The environment filter ('' for all). */
  envFilter: string;
  /** The endpoints in the order of the list the panel was opened from, for ↑/↓. */
  order: EndpointRef[];
  /** Opens the endpoint as its own page. */
  onOpenPage: (e: EndpointRef) => void;
}

/**
 * An endpoint of the service in a panel over the service page, as an APM tool's resource panel:
 * the whole endpoint view, ↑/↓ (or the arrows in the header) to the previous or next endpoint of
 * the list it was opened from, and the endpoint's own page a click away. The endpoint lives in the
 * URL (ENDPOINT_PARAM), so a link opens the panel and Back closes it; a trace or a change opened
 * from the panel lies over it.
 */
export function EndpointDrawer(props: Props) {
  const [searchParams] = useSearchParams();
  const name = searchParams.get(ENDPOINT_PARAM) ?? '';
  if (!name) {
    return null;
  }
  const kind: EndpointKind = searchParams.get(ENDPOINT_KIND_PARAM) === 'consumer' ? 'consumer' : 'server';
  return <EndpointDrawerContent {...props} current={{ name, kind }} />;
}

function EndpointDrawerContent({
  namespace,
  service,
  envFilter,
  order,
  onOpenPage,
  current,
}: Props & { current: EndpointRef }) {
  const styles = useStyles2(getStyles);
  const [searchParams] = useSearchParams();
  const update = useUrlParams();
  const prev = stepEndpoint(order, current, -1);
  const next = stepEndpoint(order, current, 1);
  const position = order.findIndex((e) => e.name === current.name && e.kind === current.kind);
  // Stepping replaces the entry, so Back closes the panel instead of walking the list back.
  const go = useCallback((e: EndpointRef | null) => e && update(endpointParams(e), { replace: true }), [update]);
  const close = () => update(endpointParams(null));
  // A trace or a change opened over the panel keeps the arrow keys.
  const covered = searchParams.has(TRACE_ID_PARAM) || searchParams.has(CHANGES_AT_PARAM);

  useEffect(() => {
    if (covered) {
      return;
    }
    const onKey = (ev: KeyboardEvent) => {
      if ((ev.key !== 'ArrowUp' && ev.key !== 'ArrowDown') || ev.altKey || ev.ctrlKey || ev.metaKey || ev.shiftKey) {
        return;
      }
      if (typingIn(ev.target)) {
        return;
      }
      const target = ev.key === 'ArrowUp' ? prev : next;
      if (target) {
        ev.preventDefault();
        go(target);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [covered, prev, next, go]);

  const [method, path] = splitMethod(current.name);
  return (
    <Drawer
      title={current.name}
      subtitle={
        <div className={styles.subtitle}>
          <span className={styles.crumb}>
            {service} › {current.kind === 'consumer' ? 'consumer' : 'endpoint'}
            {method && <Badge text={method} color="blue" className={styles.method} />}
            <span className={styles.path}>{path}</span>
          </span>
          <span className={styles.actions}>
            {order.length > 1 && position >= 0 && (
              <span className={styles.stepper}>
                <IconButton
                  name="angle-up"
                  tooltip="Previous endpoint (↑)"
                  aria-label="Previous endpoint"
                  disabled={!prev}
                  onClick={() => go(prev)}
                />
                <span className={styles.position}>
                  {position + 1} of {order.length}
                </span>
                <IconButton
                  name="angle-down"
                  tooltip="Next endpoint (↓)"
                  aria-label="Next endpoint"
                  disabled={!next}
                  onClick={() => go(next)}
                />
              </span>
            )}
            <Button
              size="sm"
              variant="secondary"
              fill="outline"
              icon="external-link-alt"
              onClick={() => onOpenPage(current)}
            >
              Open as page
            </Button>
            <HeaderTimeControls />
          </span>
        </div>
      }
      onClose={close}
      size="lg"
    >
      <EndpointView
        key={`${current.kind}|${current.name}`}
        namespace={namespace}
        service={service}
        name={current.name}
        kind={current.kind}
        envFilter={envFilter}
      />
    </Drawer>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  subtitle: css`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(1, 2)};
    justify-content: space-between;
  `,
  crumb: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    min-width: 0;
    color: ${theme.colors.text.secondary};
  `,
  method: css`
    flex-shrink: 0;
  `,
  path: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    color: ${theme.colors.text.primary};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  actions: css`
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: ${theme.spacing(1)};
  `,
  stepper: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
  `,
  position: css`
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.text.secondary};
    white-space: nowrap;
  `,
});
