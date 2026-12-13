import React, { useMemo, useState, useCallback } from 'react';
import { useStyles2, LoadingPlaceholder, Alert, Icon, Badge, Input, IconButton } from '@grafana/ui';
import { GrafanaTheme2 } from '@grafana/data';
import { css } from '@emotion/css';
import {
  getEndpoints,
  getGraphQLMetrics,
  EndpointGroups,
  EndpointKind,
  EndpointSummary,
  GraphQLMetricsResponse,
  GraphQLOperation,
} from '../../api/client';
import { formatDuration, formatErrorRate, formatRate } from '../../utils/format';
import { useFetch } from '../../utils/useFetch';
import { useUrlString, useUrlNumber, useUrlParams } from '../../utils/useUrlState';
import { MissingNote } from '../endpoint/Section';

interface ServerTabProps {
  service: string;
  namespace: string;
  fromMs: number;
  toMs: number;
  environment?: string;
  onViewTraces?: (spanName: string, status?: string) => void;
  /** Opens the endpoint page for an inbound endpoint (server span) or a message consumer. */
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
}

type SortField = 'spanName' | 'rate' | 'errorRate' | 'p50Duration' | 'p95Duration' | 'p99Duration';

const PERCENTILE_HELP =
  'Percentiles (P50/P95/P99) are estimated from span metric histograms using histogram_quantile(). ' +
  'Accuracy depends on histogram bucket granularity configured in your OTel Collector or Tempo metrics-generator. ' +
  'If many endpoints show identical values (e.g. 30ms/50ms), the histogram buckets are likely too coarse — ' +
  'add finer sub-50ms boundaries (e.g. 1ms, 2ms, 5ms, 10ms, 25ms) to improve resolution.';

interface ServerData {
  endpoints: EndpointGroups;
  graphql: GraphQLMetricsResponse | null;
}

const GRPC_INBOUND_TITLE = 'gRPC Methods';

/**
 * The inbound endpoints' title, by the protocol they are known to speak (EndpointSummary.protocol):
 * "gRPC Methods" when every one is a gRPC method, "HTTP Endpoints" when every one is an HTTP
 * route, and "Endpoints" when they mix or some do not tell.
 */
export function inboundEndpointsTitle(endpoints: EndpointSummary[]): string {
  if (endpoints.length > 0 && endpoints.every((ep) => ep.protocol === 'grpc')) {
    return GRPC_INBOUND_TITLE;
  }
  if (endpoints.every((ep) => ep.protocol === 'http')) {
    return 'HTTP Endpoints';
  }
  return 'Endpoints';
}

export function ServerTab({
  service,
  namespace,
  fromMs,
  toMs,
  environment,
  onViewTraces,
  onOpenEndpoint,
}: ServerTabProps) {
  const styles = useStyles2(getStyles);
  const { data, loading, error } = useFetch<ServerData>(async () => {
    const [endpoints, graphql] = await Promise.all([
      getEndpoints(namespace, service, fromMs, toMs, environment),
      getGraphQLMetrics(namespace, service, fromMs, toMs, environment).catch(() => null),
    ]);
    return { endpoints, graphql };
  }, [service, namespace, fromMs, toMs, environment]);

  if (loading) {
    return <LoadingPlaceholder text="Loading endpoints..." />;
  }

  if (error) {
    return (
      <Alert severity="error" title="Error">
        {error}
      </Alert>
    );
  }

  if (!data) {
    return null;
  }

  const { endpoints, graphql } = data;
  const inboundTitle = inboundEndpointsTitle(endpoints.http);
  // Groups some of whose queries got no answer: shown even when empty, with a note in them. The
  // backend names an empty group only when the query that defines its rows failed (its endpoints
  // are unknown); a failed latency or error query on an empty group is not named, so it stays out.
  const missing = new Set(endpoints.incomplete ?? []);

  const hasHTTP = endpoints.http.length > 0 || missing.has('http');
  const hasGRPC = endpoints.grpc.length > 0 || missing.has('grpc');
  const hasDB = endpoints.database.length > 0 || missing.has('database');
  const hasMessaging = endpoints.messaging?.length > 0 || missing.has('messaging');
  const hasInternal = endpoints.internal.length > 0 || missing.has('internal');
  const hasClient = endpoints.client?.length > 0 || missing.has('client');
  const hasGraphQL = graphql?.detected === true;
  const hasAny = hasHTTP || hasGRPC || hasDB || hasMessaging || hasInternal || hasClient || hasGraphQL;

  if (!hasAny) {
    return (
      <Alert severity="info" title="No endpoint data">
        No endpoint span metrics found in the queried time window. Check the time range or OpenTelemetry
        instrumentation.
      </Alert>
    );
  }

  return (
    <div className={styles.container}>
      {hasGraphQL && graphql && (
        <>
          {graphql.operations && graphql.operations.length > 0 && (
            <GraphQLSection
              title="GraphQL Operations"
              subtitle={graphql.framework ?? ''}
              operations={graphql.operations}
              urlPrefix="gql"
            />
          )}
          {graphql.fetchers && graphql.fetchers.length > 0 && (
            <GraphQLSection title="GraphQL Resolvers" subtitle="Datafetchers" operations={graphql.fetchers} />
          )}
        </>
      )}

      {hasHTTP && (
        <EndpointSection
          title={inboundTitle}
          subtitle="Inbound"
          icon={inboundTitle === GRPC_INBOUND_TITLE ? 'exchange-alt' : 'cloud'}
          color="blue"
          endpoints={endpoints.http}
          incomplete={missing.has('http')}
          durationUnit={endpoints.durationUnit}
          onViewTraces={onViewTraces}
          onOpenEndpoint={onOpenEndpoint}
          endpointKind={() => 'server'}
          urlPrefix="ep"
          renderName={(ep) => (
            <span className={styles.httpEndpoint}>
              {ep.httpMethod && <span className={styles.httpMethod}>{ep.httpMethod}</span>}
              {ep.protocol === 'grpc' && inboundTitle !== GRPC_INBOUND_TITLE && (
                <span className={styles.httpMethod}>gRPC</span>
              )}
              <span>{ep.httpRoute || ep.spanName}</span>
            </span>
          )}
        />
      )}

      {hasClient && (
        <EndpointSection
          title="Outbound Calls"
          subtitle="Client"
          icon="arrow-right"
          color="blue"
          endpoints={endpoints.client}
          incomplete={missing.has('client')}
          durationUnit={endpoints.durationUnit}
          onViewTraces={onViewTraces}
          renderName={(ep) => (
            <span className={styles.httpEndpoint}>
              {ep.httpMethod && <span className={styles.httpMethod}>{ep.httpMethod}</span>}
              <span>{ep.httpRoute || ep.spanName}</span>
            </span>
          )}
        />
      )}

      {hasGRPC && (
        <EndpointSection
          title="gRPC Methods"
          subtitle="Outbound"
          icon="exchange-alt"
          color="purple"
          endpoints={endpoints.grpc}
          incomplete={missing.has('grpc')}
          durationUnit={endpoints.durationUnit}
          onViewTraces={onViewTraces}
          renderName={(ep) => (
            <span className={styles.grpcEndpoint}>
              <span className={styles.grpcService}>{ep.rpcService}</span>
              <span className={styles.grpcSeparator}>/</span>
              <span>{ep.rpcMethod}</span>
            </span>
          )}
        />
      )}

      {hasDB && (
        <EndpointSection
          title="Database Operations"
          subtitle="Outbound"
          icon="database"
          color="orange"
          endpoints={endpoints.database}
          incomplete={missing.has('database')}
          durationUnit={endpoints.durationUnit}
          onViewTraces={onViewTraces}
          renderName={(ep) => (
            <span className={styles.dbEndpoint}>
              <Badge text={ep.dbSystem ?? 'db'} color="orange" />
              <span>{ep.spanName}</span>
            </span>
          )}
        />
      )}

      {hasMessaging && (
        <EndpointSection
          title="Messaging"
          subtitle=""
          icon="envelope"
          color="purple"
          endpoints={endpoints.messaging}
          incomplete={missing.has('messaging')}
          durationUnit={endpoints.durationUnit}
          onViewTraces={onViewTraces}
          onOpenEndpoint={onOpenEndpoint}
          endpointKind={(ep) => (ep.messagingKind === 'consumer' ? 'consumer' : undefined)}
          renderName={(ep) => (
            <span className={styles.httpEndpoint}>
              <Badge text={ep.messagingKind ?? 'messaging'} color="purple" />
              <span>{ep.spanName}</span>
            </span>
          )}
        />
      )}

      {hasInternal && (
        <EndpointSection
          title="Internal Operations"
          subtitle=""
          icon="process"
          color="green"
          endpoints={endpoints.internal}
          incomplete={missing.has('internal')}
          durationUnit={endpoints.durationUnit}
          onViewTraces={onViewTraces}
          renderName={(ep) => <span>{ep.spanName}</span>}
        />
      )}
    </div>
  );
}

const PAGE_SIZE = 25;

/**
 * The page to show: a page from the URL (a shared link, or a list that has since shrunk) can be
 * past the end or not a number, and would show an empty table. Pure.
 */
function clampPage(requested: number, totalPages: number): number {
  return Math.max(0, Math.min(Number.isFinite(requested) ? Math.floor(requested) : 0, totalPages - 1));
}

/** "26–50 of 80", or "0 of 0" when nothing matches. Pure. */
function pageRange(page: number, rows: number): string {
  return rows === 0 ? '0 of 0' : `${page * PAGE_SIZE + 1}–${Math.min((page + 1) * PAGE_SIZE, rows)} of ${rows}`;
}

function EndpointSection({
  title,
  subtitle,
  icon,
  color,
  endpoints,
  incomplete,
  durationUnit,
  renderName,
  onViewTraces,
  onOpenEndpoint,
  endpointKind,
  urlPrefix,
}: {
  title: string;
  subtitle: string;
  icon: string;
  color: string;
  endpoints: EndpointSummary[];
  /**
   * Some of the group's queries got no answer (EndpointGroups.incomplete names it). With no
   * endpoints, it was the one that defines the rows: they are unknown, not absent.
   */
  incomplete?: boolean;
  durationUnit: string;
  renderName: (ep: EndpointSummary) => React.ReactNode;
  onViewTraces?: (spanName: string, status?: string) => void;
  onOpenEndpoint?: (spanName: string, kind: EndpointKind, order?: Array<{ name: string; kind: EndpointKind }>) => void;
  /** The endpoint kind of a row that has an endpoint page, else undefined. */
  endpointKind?: (ep: EndpointSummary) => EndpointKind | undefined;
  urlPrefix?: string;
}) {
  const styles = useStyles2(getStyles);

  // URL-backed state when urlPrefix is provided, otherwise local state
  const [urlSortField] = useUrlString(urlPrefix ? `${urlPrefix}Sort` : '', 'rate');
  const [urlSortDir] = useUrlString(urlPrefix ? `${urlPrefix}Dir` : '', 'desc');
  const [urlSearch] = useUrlString(urlPrefix ? `${urlPrefix}Search` : '', '');
  const [urlPage, setUrlPage] = useUrlNumber(urlPrefix ? `${urlPrefix}Page` : '', 0);

  const [localSortField, setLocalSortField] = useState<SortField>('rate');
  const [localSortDir, setLocalSortDir] = useState<'asc' | 'desc'>('desc');
  const [localSearch, setLocalSearch] = useState('');
  const [localPage, setLocalPage] = useState(0);
  const [collapsed, setCollapsed] = useState(false);

  const sortField = (urlPrefix ? urlSortField : localSortField) as SortField;
  const sortDir = (urlPrefix ? urlSortDir : localSortDir) as 'asc' | 'desc';
  const search = urlPrefix ? urlSearch : localSearch;
  const requestedPage = urlPrefix ? urlPage : localPage;

  // Several URL params that change together must change in ONE update: React Router hands
  // every setSearchParams call of a render the same "previous" params, so a second call
  // undoes the first (switching the sort column only flipped the direction, and typing a
  // search was lost when the page reset).
  const setUrl = useUrlParams();
  const setPage = urlPrefix ? setUrlPage : setLocalPage;
  const setSort = useCallback(
    (field: SortField, dir: 'asc' | 'desc') => {
      if (urlPrefix) {
        setUrl({
          [`${urlPrefix}Sort`]: field === 'rate' ? null : field,
          [`${urlPrefix}Dir`]: dir === 'desc' ? null : dir,
        });
      } else {
        setLocalSortField(field);
        setLocalSortDir(dir);
      }
    },
    [urlPrefix, setUrl]
  );

  // Reset page when search changes
  const onSearch = useCallback(
    (v: string) => {
      if (urlPrefix) {
        setUrl({ [`${urlPrefix}Search`]: v || null, [`${urlPrefix}Page`]: null });
      } else {
        setLocalSearch(v);
        setLocalPage(0);
      }
    },
    [urlPrefix, setUrl]
  );

  const filtered = useMemo(() => {
    if (!search) {
      return endpoints;
    }
    const q = search.toLowerCase();
    return endpoints.filter((ep) => {
      const name = (ep.httpRoute || ep.spanName || ep.rpcMethod || '').toLowerCase();
      const method = (ep.httpMethod || '').toLowerCase();
      return name.includes(q) || method.includes(q);
    });
  }, [endpoints, search]);

  const sorted = useMemo(() => {
    return [...filtered].sort((a, b) => {
      const av = a[sortField];
      const bv = b[sortField];
      if (typeof av === 'string' && typeof bv === 'string') {
        return sortDir === 'asc' ? av.localeCompare(bv) : bv.localeCompare(av);
      }
      return sortDir === 'asc' ? (av as number) - (bv as number) : (bv as number) - (av as number);
    });
  }, [filtered, sortField, sortDir]);

  const totalPages = Math.ceil(sorted.length / PAGE_SIZE);
  const page = clampPage(requestedPage, totalPages);
  const paged = sorted.length > PAGE_SIZE ? sorted.slice(page * PAGE_SIZE, (page + 1) * PAGE_SIZE) : sorted;

  const toggleSort = (field: SortField) => {
    if (sortField === field) {
      setSort(field, sortDir === 'asc' ? 'desc' : 'asc');
    } else {
      setSort(field, field === 'spanName' ? 'asc' : 'desc');
    }
  };

  return (
    <div className={styles.section}>
      <h4 className={styles.sectionHeader} onClick={() => setCollapsed((c) => !c)} style={{ cursor: 'pointer' }}>
        <Icon name={collapsed ? 'angle-right' : 'angle-down'} />
        <Icon name={icon as any} />
        <span>{title}</span>
        {subtitle && <span className={styles.sectionSubtitle}>({subtitle})</span>}
        <span className={styles.countBadge}>{incomplete && endpoints.length === 0 ? '?' : endpoints.length}</span>
        <span className={styles.helpIcon} title={PERCENTILE_HELP} onClick={(e) => e.stopPropagation()}>
          <Icon name="info-circle" size="sm" />
        </span>
      </h4>
      {!collapsed && incomplete && (
        <MissingNote className={styles.missing}>
          {endpoints.length === 0
            ? "Some of this group's queries got no answer, so its endpoints are unknown here, not absent. Reload to try again."
            : "Some of this group's queries got no answer: a 0 here may be unknown, and endpoints may be missing. Reload to try again."}
        </MissingNote>
      )}
      {!collapsed && endpoints.length > 0 && (
        <>
          {/* Shown while a filter is set too, so a search from the URL can be seen and cleared. */}
          {(endpoints.length > PAGE_SIZE || !!search) && (
            <div className={styles.tableControls}>
              <Input
                prefix={<Icon name="search" />}
                placeholder="Filter endpoints..."
                value={search}
                onChange={(e) => onSearch(e.currentTarget.value)}
                width={30}
              />
              {search && (
                <span className={styles.filterCount}>
                  {filtered.length} of {endpoints.length}
                </span>
              )}
              <div className={styles.pagination}>
                <span className={styles.pageInfo}>{pageRange(page, sorted.length)}</span>
                <IconButton
                  name="angle-left"
                  aria-label="Previous page"
                  onClick={() => setPage(Math.max(0, page - 1))}
                  disabled={page === 0}
                  size="sm"
                />
                <IconButton
                  name="angle-right"
                  aria-label="Next page"
                  onClick={() => setPage(Math.min(totalPages - 1, page + 1))}
                  disabled={page >= totalPages - 1}
                  size="sm"
                />
              </div>
            </div>
          )}
          <table className={styles.table}>
            <colgroup>
              <col style={{ width: 'auto' }} />
              <col style={{ width: '100px' }} />
              <col style={{ width: '80px' }} />
              <col style={{ width: '80px' }} />
              <col style={{ width: '80px' }} />
              <col style={{ width: '80px' }} />
            </colgroup>
            <thead>
              <tr>
                <SortableHeader
                  field="spanName"
                  label="Endpoint"
                  current={sortField}
                  dir={sortDir}
                  onSort={toggleSort}
                />
                <SortableHeader
                  field="rate"
                  label="Rate"
                  current={sortField}
                  dir={sortDir}
                  onSort={toggleSort}
                  align="right"
                />
                <SortableHeader
                  field="errorRate"
                  label="Error %"
                  current={sortField}
                  dir={sortDir}
                  onSort={toggleSort}
                  align="right"
                />
                <SortableHeader
                  field="p50Duration"
                  label="P50"
                  current={sortField}
                  dir={sortDir}
                  onSort={toggleSort}
                  align="right"
                />
                <SortableHeader
                  field="p95Duration"
                  label="P95"
                  current={sortField}
                  dir={sortDir}
                  onSort={toggleSort}
                  align="right"
                />
                <SortableHeader
                  field="p99Duration"
                  label="P99"
                  current={sortField}
                  dir={sortDir}
                  onSort={toggleSort}
                  align="right"
                />
              </tr>
            </thead>
            <tbody>
              {paged.map((ep) => {
                const spanName = ep.httpRoute || ep.spanName || ep.rpcMethod || '';
                const kind = onOpenEndpoint && ep.spanName ? endpointKind?.(ep) : undefined;
                const onClick = kind
                  ? () =>
                      onOpenEndpoint!(
                        ep.spanName,
                        kind,
                        sorted.flatMap((e) => {
                          const k = e.spanName ? endpointKind?.(e) : undefined;
                          return k ? [{ name: e.spanName, kind: k }] : [];
                        })
                      )
                  : onViewTraces && spanName
                    ? () => onViewTraces(spanName, ep.errorRate > 0 ? 'error' : '')
                    : undefined;
                return (
                  <tr
                    key={ep.spanName}
                    className={onClick ? styles.clickableRow : undefined}
                    onClick={onClick}
                    title={kind ? `Open ${ep.spanName}` : onClick ? `View traces for ${spanName}` : undefined}
                  >
                    <td className={styles.nameCell}>
                      <div className={styles.nameCellInner} title={spanName}>
                        {renderName(ep)}
                      </div>
                    </td>
                    <td className={styles.numCell}>{formatRate(ep.rate)}</td>
                    <td className={ep.errorRate > 0 ? styles.errorCell : styles.numCell}>
                      {formatErrorRate(ep.errorRate)}
                    </td>
                    <td className={styles.numCell}>{formatDuration(ep.p50Duration, durationUnit)}</td>
                    <td className={styles.numCell}>{formatDuration(ep.p95Duration, durationUnit)}</td>
                    <td className={styles.numCell}>{formatDuration(ep.p99Duration, durationUnit)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
          {sorted.length > PAGE_SIZE && (
            <div className={styles.bottomPagination}>
              <span className={styles.pageInfo}>
                Page {page + 1} of {totalPages}
              </span>
              <IconButton
                name="angle-left"
                aria-label="Previous page"
                onClick={() => setPage(Math.max(0, page - 1))}
                disabled={page === 0}
                size="sm"
              />
              <IconButton
                name="angle-right"
                aria-label="Next page"
                onClick={() => setPage(Math.min(totalPages - 1, page + 1))}
                disabled={page >= totalPages - 1}
                size="sm"
              />
            </div>
          )}
        </>
      )}
    </div>
  );
}

function SortableHeader({
  field,
  label,
  current,
  dir,
  onSort,
  align = 'left',
}: {
  field: SortField;
  label: string;
  current: SortField;
  dir: 'asc' | 'desc';
  onSort: (f: SortField) => void;
  align?: 'left' | 'right';
}) {
  const styles = useStyles2(getStyles);
  const cls = align === 'right' ? styles.sortableHeaderRight : styles.sortableHeader;
  return (
    <th className={cls} onClick={() => onSort(field)}>
      {label} {current === field && <Icon name={dir === 'asc' ? 'arrow-up' : 'arrow-down'} size="sm" />}
    </th>
  );
}

type GQLSortField = 'name' | 'rate' | 'errorRate' | 'avgLatency';

function GraphQLSection({
  title,
  subtitle,
  operations,
  urlPrefix,
}: {
  title: string;
  subtitle: string;
  operations: GraphQLOperation[];
  urlPrefix?: string;
}) {
  const styles = useStyles2(getStyles);

  const [urlSortField] = useUrlString(urlPrefix ? `${urlPrefix}Sort` : '', 'rate');
  const [urlSortDir] = useUrlString(urlPrefix ? `${urlPrefix}Dir` : '', 'desc');
  const [urlSearch] = useUrlString(urlPrefix ? `${urlPrefix}Search` : '', '');
  const [urlPage, setUrlPage] = useUrlNumber(urlPrefix ? `${urlPrefix}Page` : '', 0);
  const setUrl = useUrlParams();

  const [localSortField, setLocalSortField] = useState<GQLSortField>('rate');
  const [localSortDir, setLocalSortDir] = useState<'asc' | 'desc'>('desc');
  const [localSearch, setLocalSearch] = useState('');
  const [localPage, setLocalPage] = useState(0);
  const [collapsed, setCollapsed] = useState(false);

  const sortField = (urlPrefix ? urlSortField : localSortField) as GQLSortField;
  const sortDir = (urlPrefix ? urlSortDir : localSortDir) as 'asc' | 'desc';
  const search = urlPrefix ? urlSearch : localSearch;
  const requestedPage = urlPrefix ? urlPage : localPage;

  // One URL update per change: see EndpointSection.
  const setPage = urlPrefix ? setUrlPage : setLocalPage;
  const setSort = useCallback(
    (field: GQLSortField, dir: 'asc' | 'desc') => {
      if (urlPrefix) {
        setUrl({
          [`${urlPrefix}Sort`]: field === 'rate' ? null : field,
          [`${urlPrefix}Dir`]: dir === 'desc' ? null : dir,
        });
      } else {
        setLocalSortField(field);
        setLocalSortDir(dir);
      }
    },
    [urlPrefix, setUrl]
  );

  const onSearch = useCallback(
    (v: string) => {
      if (urlPrefix) {
        setUrl({ [`${urlPrefix}Search`]: v || null, [`${urlPrefix}Page`]: null });
      } else {
        setLocalSearch(v);
        setLocalPage(0);
      }
    },
    [urlPrefix, setUrl]
  );

  const filtered = useMemo(() => {
    if (!search) {
      return operations;
    }
    const q = search.toLowerCase();
    return operations.filter((op) => {
      return op.name.toLowerCase().includes(q) || (op.type ?? '').toLowerCase().includes(q);
    });
  }, [operations, search]);

  const sorted = useMemo(() => {
    return [...filtered].sort((a, b) => {
      let av: number | string;
      let bv: number | string;
      switch (sortField) {
        case 'name':
          av = a.name;
          bv = b.name;
          break;
        case 'rate':
          av = a.rate;
          bv = b.rate;
          break;
        case 'errorRate':
          av = a.errorRate ?? -1;
          bv = b.errorRate ?? -1;
          break;
        case 'avgLatency':
          av = a.avgLatency;
          bv = b.avgLatency;
          break;
        default:
          av = a.rate;
          bv = b.rate;
      }
      if (typeof av === 'string' && typeof bv === 'string') {
        return sortDir === 'asc' ? av.localeCompare(bv) : bv.localeCompare(av);
      }
      return sortDir === 'asc' ? (av as number) - (bv as number) : (bv as number) - (av as number);
    });
  }, [filtered, sortField, sortDir]);

  const totalPages = Math.ceil(sorted.length / PAGE_SIZE);
  const page = clampPage(requestedPage, totalPages);
  const paged = sorted.length > PAGE_SIZE ? sorted.slice(page * PAGE_SIZE, (page + 1) * PAGE_SIZE) : sorted;

  const toggleSort = (field: GQLSortField) => {
    if (sortField === field) {
      setSort(field, sortDir === 'asc' ? 'desc' : 'asc');
    } else {
      setSort(field, field === 'name' ? 'asc' : 'desc');
    }
  };

  const gqlSortIcon = (field: GQLSortField) => {
    if (sortField !== field) {
      return null;
    }
    return <Icon name={sortDir === 'asc' ? 'arrow-up' : 'arrow-down'} size="sm" />;
  };

  const hasType = operations.some((op) => op.type);

  return (
    <div className={styles.section}>
      <h4 className={styles.sectionHeader} onClick={() => setCollapsed((c) => !c)} style={{ cursor: 'pointer' }}>
        <Icon name={collapsed ? 'angle-right' : 'angle-down'} />
        <Icon name="graph-bar" />
        <span>{title}</span>
        {subtitle && <span className={styles.sectionSubtitle}>({subtitle})</span>}
        <span className={styles.countBadge}>{operations.length}</span>
      </h4>
      {!collapsed && (
        <>
          {/* Shown while a filter is set too, so a search from the URL can be seen and cleared. */}
          {(operations.length > PAGE_SIZE || !!search) && (
            <div className={styles.tableControls}>
              <Input
                prefix={<Icon name="search" />}
                placeholder="Filter operations..."
                value={search}
                onChange={(e) => onSearch(e.currentTarget.value)}
                width={30}
              />
              {search && (
                <span className={styles.filterCount}>
                  {filtered.length} of {operations.length}
                </span>
              )}
              <div className={styles.pagination}>
                <span className={styles.pageInfo}>{pageRange(page, sorted.length)}</span>
                <IconButton
                  name="angle-left"
                  aria-label="Previous page"
                  onClick={() => setPage(Math.max(0, page - 1))}
                  disabled={page === 0}
                  size="sm"
                />
                <IconButton
                  name="angle-right"
                  aria-label="Next page"
                  onClick={() => setPage(Math.min(totalPages - 1, page + 1))}
                  disabled={page >= totalPages - 1}
                  size="sm"
                />
              </div>
            </div>
          )}
          <table className={styles.table}>
            <thead>
              <tr>
                <th className={styles.sortableHeader} onClick={() => toggleSort('name')}>
                  Operation {gqlSortIcon('name')}
                </th>
                {hasType && <th>Type</th>}
                <th className={styles.sortableHeaderRight} onClick={() => toggleSort('rate')}>
                  Rate {gqlSortIcon('rate')}
                </th>
                <th className={styles.sortableHeaderRight} onClick={() => toggleSort('errorRate')}>
                  Error % {gqlSortIcon('errorRate')}
                </th>
                <th className={styles.sortableHeaderRight} onClick={() => toggleSort('avgLatency')}>
                  Avg Latency {gqlSortIcon('avgLatency')}
                </th>
              </tr>
            </thead>
            <tbody>
              {paged.map((op) => (
                <tr key={op.name + (op.type ?? '')}>
                  <td className={styles.nameCell} title={op.name}>
                    <span className={styles.gqlOpName}>{op.name}</span>
                  </td>
                  {hasType && (
                    <td>
                      {op.type && (
                        <Badge text={op.type.toUpperCase()} color={op.type === 'mutation' ? 'orange' : 'blue'} />
                      )}
                    </td>
                  )}
                  <td className={styles.numCell}>{formatRate(op.rate)}</td>
                  <td className={op.errorRate != null && op.errorRate > 0 ? styles.errorCell : styles.numCell}>
                    {op.errorRate != null ? formatErrorRate(op.errorRate) : '—'}
                  </td>
                  <td className={styles.numCell}>{formatDuration(op.avgLatency, op.latencyUnit)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {sorted.length > PAGE_SIZE && (
            <div className={styles.bottomPagination}>
              <span className={styles.pageInfo}>
                Page {page + 1} of {totalPages}
              </span>
              <IconButton
                name="angle-left"
                aria-label="Previous page"
                onClick={() => setPage(Math.max(0, page - 1))}
                disabled={page === 0}
                size="sm"
              />
              <IconButton
                name="angle-right"
                aria-label="Next page"
                onClick={() => setPage(Math.min(totalPages - 1, page + 1))}
                disabled={page >= totalPages - 1}
                size="sm"
              />
            </div>
          )}
        </>
      )}
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  container: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(3)};
  `,
  section: css`
    display: flex;
    flex-direction: column;
  `,
  sectionHeader: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    font-size: ${theme.typography.h5.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    margin-bottom: ${theme.spacing(1)};
    color: ${theme.colors.text.primary};
  `,
  sectionSubtitle: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    font-weight: normal;
  `,
  missing: css`
    margin-bottom: ${theme.spacing(1)};
  `,
  countBadge: css`
    display: inline-flex;
    align-items: center;
    justify-content: center;
    min-width: 20px;
    height: 20px;
    padding: 0 6px;
    border-radius: 10px;
    background: ${theme.colors.background.secondary};
    color: ${theme.colors.text.secondary};
    font-size: 11px;
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  helpIcon: css`
    color: ${theme.colors.text.secondary};
    cursor: help;
    opacity: 0.6;
    &:hover {
      opacity: 1;
    }
  `,
  table: css`
    width: 100%;
    border-collapse: separate;
    border-spacing: 0;
    table-layout: fixed;
    th {
      text-align: left;
      padding: ${theme.spacing(1)} ${theme.spacing(1.5)};
      color: ${theme.colors.text.secondary};
      font-size: ${theme.typography.bodySmall.fontSize};
      font-weight: ${theme.typography.fontWeightMedium};
      border-bottom: 1px solid ${theme.colors.border.medium};
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    td {
      padding: ${theme.spacing(1)} ${theme.spacing(1.5)};
      border-bottom: 1px solid ${theme.colors.border.weak};
      vertical-align: middle;
    }
    tr:hover {
      background: ${theme.colors.background.secondary};
    }
  `,
  sortableHeader: css`
    cursor: pointer;
    user-select: none;
    &:hover {
      color: ${theme.colors.text.primary};
    }
  `,
  sortableHeaderRight: css`
    cursor: pointer;
    user-select: none;
    &:hover {
      color: ${theme.colors.text.primary};
    }
    && {
      text-align: right;
    }
  `,
  nameCell: css`
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  nameCellInner: css`
    overflow: hidden;
    text-overflow: ellipsis;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow-wrap: anywhere;
  `,
  numCell: css`
    text-align: right;
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  `,
  errorCell: css`
    text-align: right;
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
    color: ${theme.colors.error.text};
    font-weight: ${theme.typography.fontWeightMedium};
  `,
  clickableRow: css`
    cursor: pointer;
    &:hover td {
      color: ${theme.colors.text.maxContrast};
    }
  `,
  httpEndpoint: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(1)};
  `,
  httpMethod: css`
    display: inline-block;
    /* Never split "GET" when the name beside it wraps (narrow screens). */
    flex-shrink: 0;
    white-space: nowrap;
    padding: 1px 6px;
    border-radius: 3px;
    font-size: 11px;
    font-weight: ${theme.typography.fontWeightBold};
    font-family: ${theme.typography.fontFamilyMonospace};
    background: ${theme.colors.info.transparent};
    color: ${theme.colors.info.text};
    letter-spacing: 0.3px;
  `,
  grpcEndpoint: css`
    display: inline-flex;
    align-items: center;
    gap: 2px;
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  grpcService: css`
    color: ${theme.colors.text.secondary};
  `,
  grpcSeparator: css`
    color: ${theme.colors.text.disabled};
  `,
  dbEndpoint: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  gqlOpName: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  tableControls: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1.5)};
    margin-bottom: ${theme.spacing(1)};
    flex-wrap: wrap;
  `,
  filterCount: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  pagination: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    margin-left: auto;
  `,
  pageInfo: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
    white-space: nowrap;
  `,
  bottomPagination: css`
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: ${theme.spacing(0.5)};
    padding: ${theme.spacing(1)} 0;
  `,
});
