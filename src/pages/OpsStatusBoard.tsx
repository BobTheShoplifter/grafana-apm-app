import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { config, PluginPage } from '@grafana/runtime';
import {
  Alert,
  Button,
  Combobox,
  Icon,
  LoadingPlaceholder,
  MultiCombobox,
  RadioButtonGroup,
  useStyles2,
} from '@grafana/ui';
import { GrafanaTheme2, PageLayoutType } from '@grafana/data';
import { css } from '@emotion/css';
import { getServices, ServiceSummary } from '../api/client';
import { useTimeRange } from '../utils/timeRange';
import { useAppNavigate, sanitizeParam } from '../utils/navigation';
import { extractEnvironmentOptions } from '../utils/options';
import { useFetch } from '../utils/useFetch';
import { getServiceHealth, healthSeverity } from '../utils/health';
import { useAutoRefresh, REFRESH_INTERVALS } from '../utils/useInterval';
import { StatusCard, CardStatus, CardSize, CARD_DIMENSIONS } from '../components/StatusCard';
import { HeaderTimePicker } from '../components/HeaderTimeControls';
import { useOpsWatchlist, watchlistToSet, watchlistKey } from '../utils/useOpsWatchlist';
import { useUrlNumber } from '../utils/useUrlState';
import { OpsServicePicker } from '../components/OpsServicePicker';

/** Grid gap in pixels (matches theme.spacing(1.5) ≈ 12px). */
const GRID_GAP = 12;

/** Page rotation intervals. */
const ROTATION_INTERVALS = [
  { label: '5s', value: '5000' },
  { label: '10s', value: '10000' },
  { label: '15s', value: '15000' },
  { label: '30s', value: '30000' },
  { label: 'Off', value: '0' },
];

const CARD_SIZE_OPTIONS = [
  { label: 'S', value: 'sm' as const },
  { label: 'M', value: 'md' as const },
  { label: 'L', value: 'lg' as const },
];

const VALID_CARD_SIZES = new Set<string>(['sm', 'md', 'lg']);

/** Build a unique key for a service. */
/**
 * A service is on the board when the watchlist has it in its environment, or has it without one:
 * an entry saved before entries had an environment watches the service in every environment.
 */
function isWatched(watchlistSet: Set<string>, s: ServiceSummary): boolean {
  return (
    watchlistSet.has(watchlistKey(s.namespace, s.name, s.environment)) ||
    watchlistSet.has(watchlistKey(s.namespace, s.name))
  );
}

function svcKey(s: ServiceSummary): string {
  return `${s.namespace}/${s.name}/${s.environment ?? ''}`;
}

/** Whether a service passes the environment filter (none selected = every environment). */
function inEnvironments(environment: string | undefined, envFilters: string[]): boolean {
  return envFilters.length === 0 || (environment != null && envFilters.includes(environment));
}

/** Calculate how many cards fit in a given area. */
function calcGrid(
  containerWidth: number,
  containerHeight: number,
  size: CardSize
): { columns: number; rows: number; perPage: number } {
  const dims = CARD_DIMENSIONS[size];
  const columns = Math.max(1, Math.floor((containerWidth + GRID_GAP) / (dims.width + GRID_GAP)));
  const rows = Math.max(1, Math.floor((containerHeight + GRID_GAP) / (dims.height + GRID_GAP)));
  return { columns, rows, perPage: Math.max(1, columns * rows) };
}

function OpsStatusBoard() {
  const appNavigate = useAppNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const styles = useStyles2(getStyles);
  const envParam = sanitizeParam(searchParams.get('environment') ?? '');
  const envFilters = useMemo(() => (envParam ? envParam.split(',').filter(Boolean) : []), [envParam]);
  const { from, fromMs, toMs, refresh: refreshTimeRange } = useTimeRange();
  const { watchlist, loading: watchlistLoading, error: watchlistError, add, remove } = useOpsWatchlist();
  const [pickerOpen, setPickerOpen] = useState(false);

  // Card size from URL (validated)
  const rawSize = searchParams.get('size') ?? 'md';
  const cardSize: CardSize = VALID_CARD_SIZES.has(rawSize) ? (rawSize as CardSize) : 'md';

  const [refreshInterval, setRefreshInterval] = useUrlNumber('refresh', 60000);
  const [rotationInterval, setRotationInterval] = useUrlNumber('rotation', 10000);

  // Page state that auto-resets when filters change
  const filterKey = `${envParam}|${cardSize}`;
  const [pageState, setPageState] = useState({ page: 0, filterKey });
  const currentPage = pageState.filterKey === filterKey ? pageState.page : 0;
  const setCurrentPage = useCallback(
    (pageOrUpdater: number | ((prev: number) => number)) => {
      setPageState((prev) => {
        const newPage =
          typeof pageOrUpdater === 'function'
            ? pageOrUpdater(prev.filterKey === filterKey ? prev.page : 0)
            : pageOrUpdater;
        return { page: newPage, filterKey };
      });
    },
    [filterKey]
  );

  // Viewport measurement via callback ref
  const [gridDims, setGridDims] = useState({ width: 0, height: 0 });
  const observerRef = useRef<ResizeObserver | null>(null);
  const gridRef = useCallback((el: HTMLDivElement | null) => {
    if (observerRef.current) {
      observerRef.current.disconnect();
      observerRef.current = null;
    }
    if (!el) {
      return;
    }
    const observer = new ResizeObserver((entries) => {
      const entry = entries[0];
      if (entry) {
        setGridDims({
          width: Math.floor(entry.contentRect.width),
          height: Math.floor(entry.contentRect.height),
        });
      }
    });
    observer.observe(el);
    observerRef.current = observer;
  }, []);

  // Calculate pagination
  const { columns, perPage } = useMemo(
    () => calcGrid(gridDims.width, gridDims.height, cardSize),
    [gridDims.width, gridDims.height, cardSize]
  );

  const watchlistParam = useMemo(() => [...new Set(watchlist.map((w) => `${w.namespace}/${w.service}`))], [watchlist]);
  const watchlistParamKey = watchlistParam.join('\n');

  // Fetch services — we filter to watchlist client-side, but pass filters to backend for performance.
  // Each answer carries the watchlist it was fetched for: useFetch keeps showing the previous
  // answer while a changed watchlist loads (and after that load fails).
  const {
    data: fetched,
    loading: servicesLoading,
    error: servicesError,
    refetch,
  } = useFetch<{ key: string; services: ServiceSummary[] }>(
    () =>
      getServices(fromMs, toMs, 60, false, { services: watchlistParam }).then((services) => ({
        key: watchlistParamKey,
        services,
      })),
    [fromMs, toMs, watchlistParam],
    { skip: watchlistLoading }
  );
  const fetchResult = fetched?.services ?? null;
  const answersWatchlist = fetched?.key === watchlistParamKey;

  // Fetch previous period for delta arrows (skip for sm cards)
  const isRelativeRange = from.startsWith('now');
  const rangeDuration = toMs - fromMs;
  const prevFromMs = fromMs - rangeDuration;
  const prevToMs = fromMs;
  const skipPrev = !isRelativeRange || cardSize === 'sm' || watchlist.length === 0;
  const prev = useFetch<ServiceSummary[]>(
    () => getServices(prevFromMs, prevToMs, 60, false, { services: watchlistParam }),
    [prevFromMs, prevToMs, watchlistParam],
    { skip: skipPrev }
  );
  const refetchPrev = prev.refetch;
  // useFetch keeps its last answer when it is skipped or a refetch fails; that answer is for
  // another range, so it must not feed the deltas.
  const prevServices = skipPrev || prev.error ? null : prev.data;

  // Sparklines only for lg
  const { data: sparklineResult, refetch: refetchSparklines } = useFetch<ServiceSummary[]>(
    () => getServices(fromMs, toMs, 60, true, { services: watchlistParam }),
    [fromMs, toMs, watchlistParam],
    { skip: !fetchResult || cardSize !== 'lg' || watchlist.length === 0 }
  );

  // Auto-refresh. For relative ranges (now-1h), re-resolving the range updates
  // fromMs/toMs and every useFetch above refetches via its deps — without this
  // the board would re-query the window resolved at first render forever.
  const handleRefresh = useCallback(() => {
    if (isRelativeRange) {
      refreshTimeRange();
      return;
    }
    refetch();
    if (cardSize !== 'sm') {
      refetchPrev();
    }
    if (cardSize === 'lg') {
      refetchSparklines();
    }
  }, [isRelativeRange, refreshTimeRange, refetch, refetchPrev, refetchSparklines, cardSize]);

  const { secondsUntilRefresh } = useAutoRefresh(handleRefresh, refreshInterval);

  // Build watchlist lookup set
  const watchlistSet = useMemo(() => watchlistToSet(watchlist), [watchlist]);

  // All discovered services in the selected time range, excluding sidecars.
  const discoveredServices = useMemo(() => {
    if (!fetchResult) {
      return [];
    }
    return fetchResult.filter((s) => !s.isSidecar);
  }, [fetchResult]);

  // Watchlist services only — these are the cards shown on the board.
  const allServices = useMemo(() => {
    return discoveredServices.filter((s) => isWatched(watchlistSet, s));
  }, [discoveredServices, watchlistSet]);

  const envOptions = useMemo(() => extractEnvironmentOptions(allServices), [allServices]);

  // Apply env multi-select filter
  const services = useMemo(
    () => allServices.filter((s) => inEnvironments(s.environment, envFilters)),
    [allServices, envFilters]
  );

  // Watched services with no data in the window. They stay on the board as NO DATA cards: a
  // service that stops sending is the one the board must not lose. An entry without an
  // environment (saved before entries had one) counts as sending if any environment is. Only an
  // answer for the current watchlist can say a service is silent: an older one never asked
  // about a service added since.
  const silentServices = useMemo(() => {
    if (!fetchResult || !answersWatchlist) {
      return [];
    }
    const sending = new Set<string>();
    for (const s of fetchResult) {
      sending.add(watchlistKey(s.namespace, s.name, s.environment));
      sending.add(watchlistKey(s.namespace, s.name));
    }
    const silent = new Map<string, ServiceSummary>();
    for (const e of watchlist) {
      const key = watchlistKey(e.namespace, e.service, e.environment || undefined);
      if (!sending.has(key) && inEnvironments(e.environment || undefined, envFilters)) {
        silent.set(key, {
          name: e.service,
          namespace: e.namespace,
          environment: e.environment || undefined,
          rate: 0,
          errorRate: 0,
          p95Duration: 0,
          durationUnit: 'ms',
        });
      }
    }
    return [...silent.values()];
  }, [fetchResult, answersWatchlist, watchlist, envFilters]);

  // Previous-period map
  const previousMap = useMemo(() => {
    if (!prevServices) {
      return undefined;
    }
    const m = new Map<string, ServiceSummary>();
    for (const s of prevServices) {
      if (isWatched(watchlistSet, s)) {
        m.set(svcKey(s), s);
      }
    }
    return m;
  }, [prevServices, watchlistSet]);

  // Sparkline map
  const sparklineMap = useMemo(() => {
    if (!sparklineResult) {
      return new Map<string, ServiceSummary>();
    }
    return new Map(sparklineResult.filter((s) => isWatched(watchlistSet, s)).map((s) => [svcKey(s), s]));
  }, [sparklineResult, watchlistSet]);

  // Build the card list sorted by severity
  const cardItems = useMemo(() => {
    const items: Array<{
      service: ServiceSummary;
      status: CardStatus;
      previous?: ServiceSummary;
      sparkline?: ServiceSummary;
    }> = [];

    for (const svc of services) {
      const key = svcKey(svc);
      const health = getServiceHealth(svc.errorRate, svc.p95Duration, svc.durationUnit);
      items.push({
        service: svc,
        status: health,
        previous: previousMap?.get(key),
        sparkline: sparklineMap.get(key),
      });
    }
    for (const svc of silentServices) {
      items.push({ service: svc, status: 'noData' });
    }

    // Sort: critical > warning > noData > healthy, then by name
    items.sort((a, b) => {
      const severityA = a.status === 'noData' ? 0.5 : healthSeverity(a.status);
      const severityB = b.status === 'noData' ? 0.5 : healthSeverity(b.status);
      if (severityB !== severityA) {
        return severityB - severityA;
      }
      return a.service.name.localeCompare(b.service.name);
    });

    return items;
  }, [services, silentServices, previousMap, sparklineMap]);

  // Pagination
  const isMeasured = gridDims.width > 0 && gridDims.height > 0;
  const effectivePerPage = isMeasured ? perPage : cardItems.length || 1;
  const totalPages = Math.max(1, Math.ceil(cardItems.length / effectivePerPage));
  const clampedPage = Math.min(currentPage, totalPages - 1);
  const pageItems = cardItems.slice(clampedPage * effectivePerPage, clampedPage * effectivePerPage + effectivePerPage);

  // Page rotation timer
  useEffect(() => {
    if (rotationInterval <= 0 || totalPages <= 1) {
      return;
    }
    const id = setInterval(() => {
      setCurrentPage((p) => (p + 1) % totalPages);
    }, rotationInterval);
    return () => clearInterval(id);
  }, [rotationInterval, totalPages, setCurrentPage]);

  const setEnvFilters = useCallback(
    (envs: string[]) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          if (envs.length > 0) {
            next.set('environment', envs.join(','));
          } else {
            next.delete('environment');
          }
          return next;
        },
        { replace: true }
      );
    },
    [setSearchParams]
  );

  const setCardSize = useCallback(
    (size: CardSize) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.set('size', size);
          return next;
        },
        { replace: true }
      );
    },
    [setSearchParams]
  );

  const handleServiceClick = useCallback(
    (ns: string, svc: string, env?: string) => {
      appNavigate(
        `services/${encodeURIComponent(ns || '_')}/${encodeURIComponent(svc)}`,
        env ? { environment: env } : undefined
      );
    },
    [appNavigate]
  );

  const refreshOptions = useMemo(() => REFRESH_INTERVALS.map((r) => ({ label: r.label, value: String(r.value) })), []);
  const openPicker = useCallback(() => setPickerOpen(true), []);
  const closePicker = useCallback(() => setPickerOpen(false), []);

  // Count services that need attention (critical/warning) globally across all environments
  const needsAttentionCount = useMemo(() => {
    let count = 0;
    for (const svc of allServices) {
      const health = getServiceHealth(svc.errorRate, svc.p95Duration, svc.durationUnit);
      if (health === 'critical' || health === 'warning') {
        count++;
      }
    }
    return count;
  }, [allServices]);

  const isEmpty = watchlist.length === 0;

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.container}>
        <div className={styles.header}>
          <div className={styles.titleRow}>
            <h2 className={styles.title}>Ops Status Board</h2>
            {needsAttentionCount > 0 && (
              <span className={styles.attentionBadge}>{needsAttentionCount} needs attention</span>
            )}
            <span className={styles.watchlistCount}>
              {watchlist.length} service{watchlist.length !== 1 ? 's' : ''} monitored
            </span>
          </div>
          <div className={styles.controls}>
            <Button size="sm" variant="secondary" icon="plus" onClick={openPicker}>
              Add services
            </Button>
            {(envOptions.length > 1 || envFilters.length > 0) && (
              <MultiCombobox
                options={envOptions}
                value={envFilters}
                onChange={(selected) => setEnvFilters(selected.map((o) => o.value).filter(Boolean) as string[])}
                placeholder="All environments"
                width={28}
              />
            )}
            <RadioButtonGroup size="sm" options={CARD_SIZE_OPTIONS} value={cardSize} onChange={(v) => setCardSize(v)} />
            {/* The shared window; the board keeps its own refresh interval and rotation. */}
            <HeaderTimePicker />
            <Combobox
              options={refreshOptions}
              value={String(refreshInterval)}
              onChange={(v) => setRefreshInterval(Number(v.value))}
              width={12}
            />
            <Combobox
              options={ROTATION_INTERVALS}
              value={String(rotationInterval)}
              onChange={(v) => setRotationInterval(Number(v.value))}
              width={10}
              placeholder="Rotate"
            />
            <span className={styles.countdown}>
              <Icon name="sync" size="sm" />
              {secondsUntilRefresh}s
            </span>
          </div>
        </div>

        <div className={styles.gridViewport} ref={gridRef}>
          {servicesLoading || watchlistLoading ? (
            <LoadingPlaceholder text="Loading ops status..." />
          ) : servicesError ? (
            <Alert severity="error" title="Error loading services">
              {servicesError}
            </Alert>
          ) : (
            <>
              {watchlistError && (
                <Alert severity="warning" title="Could not load plugin settings">
                  {watchlistError}
                </Alert>
              )}

              {isEmpty && !watchlistError ? (
                <div className={styles.emptyState}>
                  <Icon name="monitor" size="xxxl" />
                  <h3>No services configured</h3>
                  <p>
                    Add services directly from this dashboard, or use the{' '}
                    <a href={`${config.appSubUrl ?? ''}/plugins/nais-apm-app`}>plugin configuration</a> as a fallback.
                  </p>
                  <Button variant="secondary" onClick={openPicker}>
                    Add services
                  </Button>
                </div>
              ) : cardItems.length === 0 ? (
                <Alert severity="info" title="No matching services">
                  {envFilters.length > 0
                    ? `No watchlist services found in environment${envFilters.length > 1 ? 's' : ''} ${envFilters.join(', ')}.`
                    : 'No data available for the configured watchlist services in the selected time range.'}
                </Alert>
              ) : (
                <div
                  className={styles.grid}
                  style={{
                    gridTemplateColumns: isMeasured
                      ? `repeat(${columns}, 1fr)`
                      : `repeat(auto-fill, minmax(${CARD_DIMENSIONS[cardSize].width}px, 1fr))`,
                  }}
                >
                  {pageItems.map((item) => (
                    <StatusCard
                      key={svcKey(item.service)}
                      service={item.service}
                      status={item.status}
                      size={cardSize}
                      previous={item.previous}
                      sparkline={item.sparkline}
                      onClick={() =>
                        handleServiceClick(item.service.namespace, item.service.name, item.service.environment)
                      }
                    />
                  ))}
                </div>
              )}
            </>
          )}
        </div>

        {/* Page indicator */}
        {totalPages > 1 && (
          <div className={styles.pager}>
            {Array.from({ length: totalPages }, (_, i) => (
              <button
                key={i}
                className={i === clampedPage ? styles.dotActive : styles.dot}
                onClick={() => setCurrentPage(i)}
                aria-label={`Page ${i + 1}`}
              />
            ))}
            <span className={styles.pageLabel}>
              {clampedPage + 1} / {totalPages}
            </span>
          </div>
        )}
      </div>
      <OpsServicePicker
        isOpen={pickerOpen}
        services={discoveredServices}
        watchlist={watchlist}
        onDismiss={closePicker}
        onAdd={add}
        onRemove={remove}
      />
    </PluginPage>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  container: css`
    display: flex;
    flex-direction: column;
    flex: 1;
    min-height: 0;
    padding: 0;
    height: 100%;
    overflow: hidden;
  `,
  header: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(1)};
    padding: ${theme.spacing(1.5)} ${theme.spacing(2)} ${theme.spacing(1)};
    flex-shrink: 0;
  `,
  titleRow: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1.5)};
  `,
  title: css`
    margin: 0;
    font-size: ${theme.typography.h4.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  attentionBadge: css`
    display: inline-flex;
    align-items: center;
    padding: ${theme.spacing(0.25)} ${theme.spacing(1)};
    border-radius: ${theme.shape.radius.pill};
    background: ${theme.colors.warning.transparent};
    color: ${theme.colors.warning.text};
    font-size: ${theme.typography.bodySmall.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  watchlistCount: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
  `,
  controls: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    flex-wrap: wrap;
  `,
  gridViewport: css`
    flex: 1;
    min-height: 0;
    overflow: hidden;
    position: relative;
  `,
  grid: css`
    display: grid;
    gap: ${GRID_GAP}px;
    padding: ${theme.spacing(0.5)} ${theme.spacing(2)};
    height: 100%;
    align-content: start;
  `,
  emptyState: css`
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    height: 100%;
    gap: ${theme.spacing(2)};
    color: ${theme.colors.text.secondary};
    text-align: center;
    padding: ${theme.spacing(4)};

    h3 {
      margin: 0;
      color: ${theme.colors.text.primary};
    }

    p {
      max-width: 400px;
    }

    a {
      color: ${theme.colors.text.link};
    }
  `,
  countdown: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    font-variant-numeric: tabular-nums;
    min-width: 48px;
  `,
  pager: css`
    display: flex;
    align-items: center;
    justify-content: center;
    gap: ${theme.spacing(0.75)};
    padding: ${theme.spacing(0.75)} 0;
    flex-shrink: 0;
    height: 32px;
  `,
  dot: css`
    width: 8px;
    height: 8px;
    border-radius: 50%;
    border: none;
    background: ${theme.colors.border.medium};
    cursor: pointer;
    padding: 0;
    transition: background 0.15s;
    &:hover {
      background: ${theme.colors.text.secondary};
    }
  `,
  dotActive: css`
    width: 10px;
    height: 10px;
    border-radius: 50%;
    border: none;
    background: ${theme.colors.text.link};
    cursor: pointer;
    padding: 0;
  `,
  pageLabel: css`
    font-size: ${theme.typography.bodySmall.fontSize};
    color: ${theme.colors.text.secondary};
    margin-left: ${theme.spacing(1)};
    font-variant-numeric: tabular-nums;
  `,
});

export default OpsStatusBoard;
