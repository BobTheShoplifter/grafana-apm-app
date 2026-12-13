import { getBackendSrv } from '@grafana/runtime';
import type { FaultyDeploy } from './faultyDeploys';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';
import type { LatencyDistribution } from './trafficShape';
import type { SecuritySources } from './security';
import { errorText } from '../utils/errorText';

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

export interface SpanMetricsCapability {
  detected: boolean;
  namespace?: string;
  callsMetric?: string;
  durationMetric?: string;
  durationUnit?: string;
  /**
   * The metrics store takes the `anchored` range modifier: span metrics count exactly per
   * step, so the backend reads them for windows of any length (longRange.ts).
   */
  anchored?: boolean;
}

export interface ServiceGraphCapability {
  detected: boolean;
  prefix?: string;
}

export interface DataSourceStatus {
  available: boolean;
  error?: string;
}

export interface Capabilities {
  spanMetrics: SpanMetricsCapability;
  serviceGraph: ServiceGraphCapability;
  tempo: DataSourceStatus;
  loki: DataSourceStatus;
  services: string[];
  environments?: string[];
  tempoByEnv?: Record<string, DataSourceStatus>;
  lokiByEnv?: Record<string, DataSourceStatus>;
  /** Optional security sources (Trivy Operator, Falco); missing on older backends. */
  security?: SecuritySources;
}

export interface DataPoint {
  t: number;
  v: number;
}

export interface ServiceSummary {
  name: string;
  namespace: string;
  environment?: string;
  sdkLanguage?: string;
  framework?: string;
  hasFrontend?: boolean;
  isSidecar?: boolean;
  hasServerSpans?: boolean;
  rate: number;
  errorRate: number;
  p95Duration: number;
  durationUnit: string;
  rateSeries?: DataPoint[];
  errorSeries?: DataPoint[];
  durationSeries?: DataPoint[];
}

/** Encode namespace for URL path segments, using '_' as placeholder for empty. */
function nsParam(namespace: string): string {
  return encodeURIComponent(namespace || '_');
}

async function fetchResource<T>(path: string, params?: Record<string, string>): Promise<T> {
  const url = params ? `${BASE_URL}${path}?${new URLSearchParams(params).toString()}` : `${BASE_URL}${path}`;

  const response = await lastValueFrom(getBackendSrv().fetch<T>({ url, method: 'GET' }));
  return response.data;
}

/** Convert millisecond timestamps to the seconds-based params the backend expects. */
function timeParams(from: number, to: number): Record<string, string> {
  return { from: String(Math.floor(from / 1000)), to: String(Math.floor(to / 1000)) };
}

export async function getCapabilities(): Promise<Capabilities> {
  return fetchResource<Capabilities>('/capabilities');
}

export async function getServices(
  from: number,
  to: number,
  step = 60,
  withSeries = true,
  filters?: { namespace?: string; environment?: string; services?: string[] }
): Promise<ServiceSummary[]> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
    step: String(step),
    withSeries: String(withSeries),
  };
  if (filters?.namespace) {
    params.namespace = filters.namespace;
  }
  if (filters?.environment) {
    params.environment = filters.environment;
  }
  if (filters?.services?.length) {
    params.services = filters.services.join(',');
  }
  return fetchResource<ServiceSummary[]>('/services', params);
}

export interface OperationSummary {
  spanName: string;
  spanKind: string;
  spanKindRaw: string;
  rate: number;
  errorRate: number;
  p50Duration: number;
  p95Duration: number;
  p99Duration: number;
  durationUnit: string;
}

export async function getOperations(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<OperationSummary[]> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<OperationSummary[]>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/operations`,
    params
  );
}

// ---- Health summary ----

export interface DegradedOperation {
  spanName: string;
  spanKind: string;
  rate: number;
  errorRate: number;
  p95Duration: number;
  durationUnit: string;
  prevErrorRate: number;
  prevP95Duration: number;
  errorAnomaly?: boolean;
  latencyAnomaly?: boolean;
}

export interface DegradedDependency {
  name: string;
  type: string;
  rate: number;
  errorRate: number;
  p95Duration: number;
  durationUnit: string;
  prevErrorRate: number;
  prevP95Duration: number;
  errorAnomaly?: boolean;
  latencyAnomaly?: boolean;
}

export interface HealthSummary {
  rate: number;
  errorRate: number;
  p95Duration: number;
  durationUnit: string;
  prevRate?: number;
  prevErrorRate?: number;
  prevP95Duration?: number;
  degradedOps?: DegradedOperation[];
  degradedDeps?: DegradedDependency[];
  causeCategory?: string;
}

export async function getHealthSummary(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string,
  serverSpans?: boolean
): Promise<HealthSummary> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  if (serverSpans) {
    params.serverSpans = 'true';
  }
  return fetchResource<HealthSummary>(`/services/${nsParam(namespace)}/${encodeURIComponent(service)}/health`, params);
}

export interface ServiceMapNode {
  id: string;
  title: string;
  subtitle?: string;
  mainStat?: string;
  secondaryStat?: string;
  arc__errors: number;
  arc__ok: number;
  nodeType?: 'service' | 'database' | 'messaging' | 'external';
  isSidecar?: boolean;
  isHub?: boolean;
  hubDegree?: number;
  callerCount?: number;
  errorRate: number;
}

export interface ServiceMapEdge {
  id: string;
  source: string;
  target: string;
  mainStat?: string;
  secondaryStat?: string;
}

export interface ServiceMapResponse {
  nodes: ServiceMapNode[];
  edges: ServiceMapEdge[];
}

export async function getServiceMap(
  from: number,
  to: number,
  service?: string,
  namespace?: string,
  environment?: string,
  depth?: number
): Promise<ServiceMapResponse> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (service) {
    params.service = service;
  }
  if (namespace) {
    params.namespace = namespace;
  }
  if (environment) {
    params.environment = environment;
  }
  if (depth && depth > 1) {
    params.depth = String(depth);
  }
  return fetchResource<ServiceMapResponse>('/service-map', params);
}

// ---- Connected Services ----

export interface ConnectedService {
  name: string;
  connectionType?: string;
  isSidecar?: boolean;
  rate: number;
  errorRate: number;
  p95Duration: number;
  durationUnit: string;
}

export interface ConnectedServicesResponse {
  inbound: ConnectedService[];
  outbound: ConnectedService[];
  /**
   * The queries the metrics store did not answer ("inRate", "smInRate", "outErr", …): the
   * connections they read are missing or their numbers unknown. Absent when everything answered.
   */
  incomplete?: string[];
}

export async function getConnectedServices(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<ConnectedServicesResponse> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<ConnectedServicesResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/connected`,
    params
  );
}

// ---- Dependencies ----

export interface DependencySummary {
  name: string;
  displayName?: string;
  type: string;
  rate: number;
  errorRate: number;
  p95Duration: number;
  durationUnit: string;
  impact: number;
}

export interface DependenciesResponse {
  dependencies: DependencySummary[];
  /**
   * The queries that failed ("rate", "error", "p95", "sm_rate", "sm_error"): the dependencies
   * they read are missing or their numbers 0. Absent when everything answered.
   */
  incomplete?: string[];
}

export interface DependencyOperation {
  spanName: string;
  callingService: string;
  dbName?: string;
  dbOperation?: string;
  messagingDestination?: string;
  rate: number;
  errorRate: number;
  p95Duration: number;
  durationUnit: string;
}

export interface DependencyDetailResponse {
  dependency: DependencySummary;
  upstreams: DependencySummary[];
  operations: DependencyOperation[];
}

export async function getServiceDependencies(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<DependenciesResponse> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<DependenciesResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/dependencies`,
    params
  );
}

export async function getGlobalDependencies(
  from: number,
  to: number,
  environment?: string
): Promise<DependenciesResponse> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<DependenciesResponse>('/dependencies', params);
}

// ---- Namespace Dependencies ----

export interface NamespaceDependency {
  name: string;
  displayName?: string;
  type: string;
  callerCount: number;
  rate: number;
  errorRate: number;
  p95Duration: number;
  durationUnit: string;
}

export interface NamespaceDependenciesResponse {
  dependencies: NamespaceDependency[];
}

export async function getNamespaceDependencies(
  namespace: string,
  from: number,
  to: number,
  environment?: string
): Promise<NamespaceDependenciesResponse> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<NamespaceDependenciesResponse>(
    `/namespaces/${encodeURIComponent(namespace)}/dependencies`,
    params
  );
}

// ---- Namespace Alerts ----

/**
 * One active (firing/pending) instance of an alert rule: the concrete label set
 * that matched and the value that tripped the threshold (#33). Mirrors the
 * Prometheus-compatible rules API's inline alerts[]. Capped server-side; see
 * AlertRuleSummary.instancesTruncated.
 */
export interface AlertInstance {
  state: 'firing' | 'pending';
  value?: string;
  activeAt?: string;
  labels?: Record<string, string>;
}

export interface AlertRuleSummary {
  name: string;
  state: 'firing' | 'pending' | 'inactive';
  severity: string;
  summary: string;
  description: string;
  activeSince: string;
  activeCount: number;
  groupName: string;
  /** Where the rule is defined: Mimir ruler or Grafana unified alerting. */
  source?: 'mimir' | 'grafana';
  /** Raw PromQL/LogQL query, for the drawer's collapsible condition block (#32). */
  expression?: string;
  /** The rule's `for` window in seconds (how long the condition must hold). */
  forDuration?: number;
  /** Standard runbook_url annotation, surfaced verbatim as a button (#32). */
  runbookUrl?: string;
  /** Per-instance firing detail (value vs threshold, matched labels), capped (#33). */
  instances?: AlertInstance[];
  /** True when more active instances existed than the server-side cap surfaced. */
  instancesTruncated?: boolean;
}

export interface NamespaceAlertsResponse {
  rules: AlertRuleSummary[];
  unavailable?: boolean;
  errorMessage?: string;
}

export async function getNamespaceAlerts(namespace: string): Promise<NamespaceAlertsResponse> {
  return fetchResource<NamespaceAlertsResponse>(`/namespaces/${encodeURIComponent(namespace)}/alerts`);
}

// ---- Alert rule templates (#65 Phase 1) ----

export type AlertTemplateKind =
  | 'error-rate'
  | 'exception-spike'
  | 'web-vitals'
  | 'new-exceptions'
  | 'slo-burn-rate'
  | 'crash-loop-back-off'
  | 'custom';

export interface AlertTemplateResponse {
  /**
   * Ready-to-navigate Grafana URL (`/alerting/new?defaults=<encoded JSON>`).
   * Append `&returnTo=<encoded current plugin URL>` before navigating — see
   * buildAlertRuleUrl().
   */
  url: string;
  /** The decoded RuleFormValues-shaped defaults object (debugging aid). */
  defaults: unknown;
}

export async function getAlertTemplate(
  kind: AlertTemplateKind,
  opts: {
    namespace?: string;
    service: string;
    environment?: string;
    fingerprint?: string;
    hashes?: string[];
    /** slo-burn-rate: which burn tier ('fast' pages, 'slow' tickets). */
    window?: 'fast' | 'slow';
    /** slo-burn-rate: SLO target as a fraction (e.g. 0.999). */
    slo?: number;
  }
): Promise<AlertTemplateResponse> {
  const params: Record<string, string> = { service: opts.service };
  if (opts.namespace) {
    params.namespace = opts.namespace;
  }
  if (opts.environment) {
    params.environment = opts.environment;
  }
  if (opts.fingerprint) {
    params.fingerprint = opts.fingerprint;
  }
  if (opts.hashes?.length) {
    params.hash = opts.hashes.join(',');
  }
  if (opts.window) {
    params.window = opts.window;
  }
  if (opts.slo !== undefined) {
    params.slo = String(opts.slo);
  }
  return fetchResource<AlertTemplateResponse>(`/alert-templates/${kind}`, params);
}

/**
 * The `new-exceptions` detection rendered as a PrometheusRule manifest the team
 * commits next to their app (#123 Phase 1) — so a new issue reaches their Slack
 * channel through the alerting they already run. Returns raw YAML, not JSON;
 * `responseType: 'text'` stops backendSrv from trying to parse it.
 */
export async function getNewExceptionsPrometheusRule(opts: {
  namespace?: string;
  service: string;
  environment?: string;
}): Promise<string> {
  const params: Record<string, string> = { service: opts.service, format: 'prometheusrule' };
  if (opts.namespace) {
    params.namespace = opts.namespace;
  }
  if (opts.environment) {
    params.environment = opts.environment;
  }
  const response = await lastValueFrom(
    getBackendSrv().fetch<string>({
      url: `${BASE_URL}/alert-templates/new-exceptions?${new URLSearchParams(params).toString()}`,
      method: 'GET',
      responseType: 'text',
    })
  );
  return response.data;
}

// ---- Service alerts (rules mentioning a service, #32/#33 home) ----

/**
 * Active-instance firing detail for a rule: what is firing, since when, at what
 * value vs threshold, and the matched instances (#33). Derived from the inline
 * active instances the Prometheus-compatible rules API already returns
 * (deriveFiringState); the #32 detail drawer and Alertmanager silences layer on
 * top of this as a later follow-up.
 */
export interface AlertFiringState {
  state: 'firing' | 'pending' | 'inactive';
  activeSince?: string;
  /** Current value of the first active instance (a representative reading). */
  value?: string;
  activeCount: number;
  instances: AlertInstance[];
  instancesTruncated?: boolean;
}

/** A rule mentioning a service, from the merged Mimir + Grafana rule fetch. */
export interface ServiceAlertRule extends AlertRuleSummary {
  /** Read-only firing state (#33), derived from the rule's inline instances. */
  firingState?: AlertFiringState;
}

export interface ServiceAlertsResponse {
  rules: ServiceAlertRule[];
  partial?: boolean;
  /** Both rule sources were configured but unreachable. */
  unavailable?: boolean;
  errorMessage?: string;
}

/**
 * Derive the read-only firing state (#33) from a rule's inline active
 * instances. The Prometheus-compatible rules API returns these inline; the
 * backend caps and forwards them, and here we shape them into the seam the
 * Alerts tab renders.
 */
export function deriveFiringState(rule: AlertRuleSummary): AlertFiringState {
  const instances = rule.instances ?? [];
  return {
    state: rule.state,
    activeSince: rule.activeSince || undefined,
    value: instances[0]?.value,
    activeCount: rule.activeCount,
    instances,
    instancesTruncated: rule.instancesTruncated,
  };
}

export async function getServiceAlerts(
  namespace: string,
  service: string,
  environment?: string
): Promise<ServiceAlertsResponse> {
  const resp = await fetchResource<ServiceAlertsResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/alerts`,
    environment ? { environment } : undefined
  );
  return {
    ...resp,
    rules: (resp.rules ?? []).map((rule) => ({ ...rule, firingState: deriveFiringState(rule) })),
  };
}

/**
 * Append returnTo (the current plugin URL) to a template URL so Grafana's
 * alert editor navigates back here on save/cancel. Call at click time — the
 * template URL from the backend never embeds returnTo.
 */
export function buildAlertRuleUrl(templateUrl: string): string {
  const returnTo = window.location.pathname + window.location.search;
  return `${templateUrl}&returnTo=${encodeURIComponent(returnTo)}`;
}

// ---- Exception groups (fingerprint-keyed issues, #62) ----

export interface ExceptionGroup {
  /** Versioned fingerprint, e.g. "v1:9f2ab31c04d7e655" — the stable issue identity. */
  fingerprint: string;
  tier: number;
  title: string;
  types?: string[];
  count: number;
  sessions: number;
  /** Upstream Alloy hashes merged into this group (drawer queries by these). */
  memberHashes: string[];
  truncated?: boolean;
}

export interface ExceptionGroupsResponse {
  fingerprintVersion: string;
  groups: ExceptionGroup[];
  unavailable?: boolean;
  /** Sessions were computed over this narrower window (Loki series-limit fallback). */
  sessionsWindowSeconds?: number;
  /** Session counts could not be computed at all — render a dash, not 0. */
  sessionsUnavailable?: boolean;
}

export async function getExceptionGroups(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<ExceptionGroupsResponse> {
  const params: Record<string, string> = { ...timeParams(from, to) };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<ExceptionGroupsResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/exceptions/groups`,
    params
  );
}

// ---- Unified issues (browser + server errors, #63) ----

export type IssueSource = 'browser' | 'server';

export interface IssueImpact {
  /** Distinct pods with occurrences (server issues; may be 0). */
  pods: number;
  /** App versions with occurrences (may be empty). */
  versions: string[];
}

export interface UnifiedIssue {
  /** Versioned fingerprint, e.g. "v1:9f2ab31c04d7e655" — the stable issue identity. */
  fingerprint: string;
  tier: number;
  title: string;
  types?: string[];
  count: number;
  /** Distinct sessions — always 0 for server issues (no session concept). */
  sessions: number;
  /** Upstream Alloy hashes merged into this group — empty for server issues. */
  memberHashes: string[];
  truncated?: boolean;
  source: IssueSource;
  impact?: IssueImpact;
}

/** One discovered facet value with its occurrence count in range. */
export interface IssueFacetValue {
  value: string;
  count: number;
}

/** Discoverable browser-facet values (top 15 by occurrence) for narrowing the list. */
export interface IssueFacets {
  versions: IssueFacetValue[];
  browsers: IssueFacetValue[];
  topPages: IssueFacetValue[];
}

/** Active browser facets that scope the issues list to Faro telemetry. */
export interface IssueFacetSelection {
  version?: string;
  browser?: string;
  page?: string;
}

export interface IssuesResponse {
  fingerprintVersion: string;
  /** Which sources contributed data (probe results). */
  sources: { browser: boolean; serverLogs: boolean };
  issues: UnifiedIssue[];
  unavailable?: boolean;
  /** Sessions were computed over this narrower window (Loki series-limit fallback). */
  sessionsWindowSeconds?: number;
  /** Session counts could not be computed at all — render a dash, not 0. */
  sessionsUnavailable?: boolean;
  /** Discoverable facet values for narrowing (absent when Faro is unavailable). */
  facets?: IssueFacets;
  /** 'browser' when a facet is active: the list is scoped to browser telemetry. */
  facetedSource?: IssueSource;
  /**
   * The server-log shapes whose query got no answer, e.g. "server exceptions (OTLP logs)": their
   * issues are missing from the list, not absent.
   */
  incomplete?: string[];
}

export async function getIssues(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string,
  facets?: IssueFacetSelection
): Promise<IssuesResponse> {
  const params: Record<string, string> = { ...timeParams(from, to) };
  if (environment) {
    params.environment = environment;
  }
  if (facets?.version) {
    params.version = facets.version;
  }
  if (facets?.browser) {
    params.browser = facets.browser;
  }
  if (facets?.page) {
    params.page = facets.page;
  }
  return fetchResource<IssuesResponse>(`/services/${nsParam(namespace)}/${encodeURIComponent(service)}/issues`, params);
}

// ---- Server-issue occurrences (server-issue drawer, #84) ----

/** One matched server-log line for an issue, extracted per log shape. */
export interface IssueOccurrence {
  /** Occurrence timestamp in epoch milliseconds. */
  timeMs: number;
  /** Kubernetes pod the line came from (server issues; may be empty). */
  pod?: string;
  /** Log level (explicit field or Loki's detected_level). */
  level?: string;
  message: string;
  stacktrace?: string;
  /** App version — populated for shape (a) only in Phase 1; blank otherwise. */
  version?: string;
  /** Exception type (semconv shape only). */
  type?: string;
  /** Distributed-trace correlation ID — deep-links this line to its full trace. */
  traceId?: string;
  /** Span ID within the correlated trace (best-effort). */
  spanId?: string;
  /**
   * Remaining structured-metadata / body fields the line carries (k8s attrs,
   * logger, http.route/status, app-added fields) minus the modeled ones above.
   * Absent when the line adds no extra context.
   */
  attributes?: Record<string, string>;
}

/** Aggregate blast radius across the returned occurrences (sessions ↔ pods). */
export interface IssueOccurrenceStats {
  total: number;
  pods: number;
  firstSeenMs?: number;
  lastSeenMs?: number;
  versions: string[];
}

export interface IssueOccurrencesResponse {
  fingerprint: string;
  /** Server-log shape the matched lines came from. */
  shape?: 'otlp' | 'json' | 'plaintext';
  occurrences: IssueOccurrence[];
  stats: IssueOccurrenceStats;
  /** A shape scan hit its line cap — more occurrences exist. */
  truncated?: boolean;
  /** Loki is not configured for the environment. */
  unavailable?: boolean;
}

/**
 * Fetch the server-log occurrences for one issue fingerprint (#84). This is the
 * server-issue counterpart to the browser drawer's hash→Loki query: server
 * issues have no Alloy hash, so the backend re-scans the log pipelines and
 * filters by recomputed fingerprint.
 */
export async function getIssueOccurrences(
  namespace: string,
  service: string,
  fingerprint: string,
  from: number,
  to: number,
  environment?: string,
  hints?: {
    /**
     * The group title (fingerprint-normalized template) — lets the backend
     * anchor its capped line scan to lines that can actually match, instead of
     * blindly sampling the newest error lines (which on a chatty service often
     * misses the clicked issue entirely).
     */
    title?: string;
    /** Exception type, when the issue carries one (shape (a) narrowing). */
    type?: string;
  }
): Promise<IssueOccurrencesResponse> {
  const params: Record<string, string> = { ...timeParams(from, to), fingerprint };
  if (environment) {
    params.environment = environment;
  }
  if (hints?.title) {
    params.title = hints.title;
  }
  if (hints?.type) {
    params.type = hints.type;
  }
  return fetchResource<IssueOccurrencesResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/issues/occurrences`,
    params
  );
}

// ---- Frontend versions (release health, #64) ----

export interface VersionStat {
  /** Release identity — the git commit SHA by convention (#64). */
  version: string;
  /** Distinct sessions observed on this version in range. */
  sessions: number;
  /** Share of all sessions in range on this version (0..1). */
  adoption: number;
  /** 1 - (sessions with >=1 exception / sessions), 0..1. 0 when sessions is 0. */
  errorFreeRate: number;
  /** Exception occurrences on this version in range. */
  exceptions: number;
  /** Deploy annotation timestamp (epoch ms), when a deploy marker exists. */
  deployedAtMs?: number;
}

export interface FrontendVersionsResponse {
  versions: VersionStat[];
  /** Version tag on the newest deploy annotation in range. */
  latestVersion?: string;
  unavailable?: boolean;
}

export async function getFrontendVersions(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<FrontendVersionsResponse> {
  const params: Record<string, string> = { ...timeParams(from, to) };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<FrontendVersionsResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/frontend/versions`,
    params
  );
}

// ---- Frontend sessions (M5) ----

export interface SessionSummary {
  sessionId: string;
  /** Activity bounds from the metadata harvest (epoch ms); 0 when unknown. */
  firstSeenMs: number;
  lastSeenMs: number;
  /** Total Faro lines (all kinds) for the session in range. */
  events: number;
  /** Exception count for the session in range. */
  errors: number;
  userId: string;
  userEmail: string;
  browser: string;
  os: string;
  appVersion: string;
  /** Distinct page URLs seen for the session in the metadata harvest. */
  pages: number;
}

export interface FrontendSessionsResponse {
  sessions: SessionSummary[];
  /** True when more sessions matched than the response cap (50). */
  truncated: boolean;
  unavailable: boolean;
  /** Set when counts cover a narrower recent window than the requested range. */
  windowSeconds?: number;
}

export async function getFrontendSessions(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string,
  q?: string
): Promise<FrontendSessionsResponse> {
  const params: Record<string, string> = { ...timeParams(from, to) };
  if (environment) {
    params.environment = environment;
  }
  if (q) {
    params.q = q;
  }
  return fetchResource<FrontendSessionsResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/frontend/sessions`,
    params
  );
}

// ---- Issue triage (#57) ----

export interface TriageState {
  status: 'active' | 'resolved' | 'ignored';
  assignee?: string;
  resolvedInVersion?: string;
  updatedAt: number;
  updatedBy: string;
  /** When the status last changed (an assignment does not move it); missing on older backends. */
  statusAt?: number;
}

export interface TriageAction {
  action: 'resolve' | 'ignore' | 'unresolve' | 'assign';
  assignee?: string;
  resolvedInVersion?: string;
  note?: string;
}

export async function getTriageStates(namespace: string, service: string): Promise<Record<string, TriageState>> {
  const resp = await fetchResource<{ states: Record<string, TriageState> }>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/triage`
  );
  return resp.states ?? {};
}

export async function postTriageAction(
  namespace: string,
  service: string,
  fingerprint: string,
  body: TriageAction
): Promise<TriageState> {
  const response = await lastValueFrom(
    getBackendSrv().fetch<TriageState>({
      url: `${BASE_URL}/services/${nsParam(namespace)}/${encodeURIComponent(service)}/triage/${encodeURIComponent(fingerprint)}`,
      method: 'POST',
      data: body,
    })
  );
  return response.data;
}

export async function getDependencyDetail(
  name: string,
  from: number,
  to: number,
  environment?: string
): Promise<DependencyDetailResponse> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<DependencyDetailResponse>(`/dependencies/${encodeURIComponent(name)}`, params);
}

// ---- Endpoints (Server tab) ----

export interface EndpointSummary {
  spanName: string;
  rate: number;
  errorRate: number;
  p50Duration: number;
  p95Duration: number;
  p99Duration: number;
  durationUnit: string;
  httpMethod?: string;
  httpRoute?: string;
  rpcService?: string;
  rpcMethod?: string;
  dbSystem?: string;
  messagingKind?: string;
  /**
   * An inbound endpoint's protocol: "http" (its span name starts with an HTTP method), "grpc"
   * (its spans carry the gRPC service); absent when neither tells.
   */
  protocol?: 'http' | 'grpc';
}

export interface EndpointGroups {
  /** Every inbound (server) endpoint, HTTP or gRPC: see EndpointSummary.protocol. */
  http: EndpointSummary[];
  /** The gRPC methods the service calls. */
  grpc: EndpointSummary[];
  database: EndpointSummary[];
  messaging: EndpointSummary[];
  internal: EndpointSummary[];
  client: EndpointSummary[];
  durationUnit: string;
  /**
   * The groups ("http", "grpc", "database", "messaging", "internal", "client") some of whose
   * queries the metrics store did not answer: their numbers may read 0 but are unknown, and
   * endpoints may be missing. An empty group is named only when the query that defines its
   * rows failed, so its endpoints are unknown, not absent. Absent when nothing is missing.
   */
  incomplete?: string[];
}

export async function getEndpoints(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<EndpointGroups> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<EndpointGroups>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/endpoints`,
    params
  );
}

// ---- Frontend / Faro metrics ----

export interface FrontendMetricsResponse {
  available: boolean;
  source?: string;
  vitals?: Record<string, number>;
  errorRate: number;
  hasLoki?: boolean;
}

// Client-side cache for frontend metrics (avoids redundant backend calls on re-renders)
const frontendMetricsCache = new Map<string, { data: FrontendMetricsResponse; ts: number }>();
const FRONTEND_CACHE_TTL = 30_000; // 30 seconds

export async function getFrontendMetrics(
  namespace: string,
  service: string,
  environment?: string
): Promise<FrontendMetricsResponse> {
  const cacheKey = `${namespace}|${service}|${environment ?? ''}`;
  const cached = frontendMetricsCache.get(cacheKey);
  if (cached && Date.now() - cached.ts < FRONTEND_CACHE_TTL) {
    return cached.data;
  }

  const params: Record<string, string> = {};
  if (environment) {
    params.environment = environment;
  }
  const data = await fetchResource<FrontendMetricsResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/frontend`,
    Object.keys(params).length > 0 ? params : undefined
  );

  frontendMetricsCache.set(cacheKey, { data, ts: Date.now() });
  return data;
}

export interface GraphQLOperation {
  name: string;
  type?: string;
  rate: number;
  errorRate: number | null;
  avgLatency: number;
  latencyUnit: string;
}

export interface GraphQLMetricsResponse {
  detected: boolean;
  framework?: string;
  operations?: GraphQLOperation[];
  fetchers?: GraphQLOperation[];
}

export async function getGraphQLMetrics(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<GraphQLMetricsResponse> {
  const params: Record<string, string> = {
    ...timeParams(from, to),
  };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<GraphQLMetricsResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/graphql`,
    params
  );
}

// ---- Runtime metrics (JVM, Node.js, DB Pool, Kafka) ----

export type DetectionStatus = 'detected' | 'absent' | 'error';

export interface RuntimeVersion {
  version: string;
  runtime?: string;
  count: number;
}

export interface JVMRuntime {
  status: DetectionStatus;
  heapUsed: number;
  heapMax: number;
  heapCommitted: number;
  nonHeapUsed: number;
  gcPauseRate: number;
  gcPauseAvg: number;
  gcOverhead: number;
  threadsLive: number;
  threadsDaemon: number;
  threadsPeak: number;
  threadStates?: Record<string, number>;
  classesLoaded: number;
  cpuUtilization: number;
  cpuCount: number;
  uptime: number;
  bufferUsed: number;
  bufferCapacity: number;
  memoryPools?: MemoryPool[];
  gcTypes?: GCType[];
  versions?: RuntimeVersion[];
  podCount: number;
}

export interface MemoryPool {
  name: string;
  area: string;
  used: number;
  max: number;
}

export interface GCType {
  name: string;
  rate: number;
  avgPause: number;
  p99Pause: number;
}

export interface NodeJSRuntime {
  status: DetectionStatus;
  eventLoopP99: number;
  eventLoopP90: number;
  eventLoopP50: number;
  eventLoopMean: number;
  eventLoopUtil: number;
  heapUsed: number;
  /** The heap V8 has committed so far (it keeps this just above what is in use): not the limit. */
  heapTotal: number;
  /** V8's heap size limit: what the heap can grow to. 0 or absent when the exporter lacks the series. */
  heapLimit?: number;
  externalMem: number;
  rss: number;
  gcRate: number;
  activeHandles: number;
  activeRequests: number;
  cpuUsage: number;
  openFds: number;
  maxFds: number;
  versions?: RuntimeVersion[];
  podCount: number;
}

export interface DBPool {
  name: string;
  type: string;
  active: number;
  idle: number;
  max: number;
  pending: number;
  timeoutRate: number;
  utilization: number;
}

export interface DBPoolRuntime {
  status: DetectionStatus;
  pools: DBPool[];
}

export interface KafkaTopic {
  topic: string;
  maxLag: number;
  partitions: number;
  consumeRate: number;
  produceRate: number;
}

export interface KafkaRuntime {
  status: DetectionStatus;
  topics: KafkaTopic[];
}

export interface ContainerRuntime {
  status: DetectionStatus;
  cpuUsage: number;
  cpuRequests: number;
  cpuLimits: number;
  cpuThrottled: number;
  memoryUsage: number;
  memoryRequests: number;
  memoryLimits: number;
  restarts: number;
  podCount: number;
  desiredReplicas: number;
}

export interface GoRuntime {
  status: DetectionStatus;
  goroutines: number;
  threads: number;
  memAlloc: number;
  memSys: number;
  gcRate: number;
  gcPauseAvg: number;
  cpuUsage: number;
  openFds: number;
  maxFds: number;
  versions?: RuntimeVersion[];
  podCount: number;
}

export interface RuntimeResponse {
  container?: ContainerRuntime;
  jvm?: JVMRuntime;
  nodejs?: NodeJSRuntime;
  go?: GoRuntime;
  dbPool?: DBPoolRuntime;
  kafka?: KafkaRuntime;
}

export async function getRuntimeMetrics(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<RuntimeResponse> {
  const params: Record<string, string> = timeParams(from, to);
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<RuntimeResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/runtime`,
    params
  );
}

/** One series of a runtime timeline: [unix seconds, value] points. */
export interface RuntimeTimelineSeries {
  /** eventLoopDelayP99, gcPause, heapUsed, cpuUsed, memoryLimit, restarts, hpaMax, ... */
  metric: string;
  /** Breakdown value, e.g. the GC kind for gcPause. */
  label?: string;
  points: Array<[number, number]>;
}

/** Runtime and infrastructure over time (backend runtimetimeline.go). */
export interface RuntimeTimelineResponse {
  from: number;
  to: number;
  /** Seconds between points; each point covers the interval before it. */
  step: number;
  runtime?: 'nodejs' | 'jvm' | 'go';
  series: RuntimeTimelineSeries[];
  /** Sections the metrics store did not answer for. */
  incomplete?: string[];
}

export async function getRuntimeTimeline(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<RuntimeTimelineResponse> {
  const params: Record<string, string> = timeParams(from, to);
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<RuntimeTimelineResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/runtime/timeline`,
    params
  );
}

/** A rollout: a new ReplicaSet of the service's workload. */
export interface DeployMarker {
  /** Unix seconds the ReplicaSet was created. */
  time: number;
  replicaSet: string;
  /** Image tag or short digest, when known. */
  version?: string;
  /** `image`: a new version; `config`: the previous ReplicaSet's image (an env, config or spec change). */
  change?: 'image' | 'config';
  /** The previous ReplicaSet's version, when known. */
  previous?: string;
  /** Set on the deploy that looks like it broke the service (marked in the browser). */
  faulty?: FaultyDeploy;
}

export interface DeploysResponse {
  deploys: DeployMarker[];
  incomplete?: string[];
}

export async function getDeploys(
  namespace: string,
  service: string,
  from: number,
  to: number
): Promise<DeploysResponse> {
  return fetchResource<DeploysResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/deploys`,
    timeParams(from, to)
  );
}

// --- Ops Watchlist API ---

export interface OpsWatchlistEntry {
  namespace: string;
  service: string;
  /**
   * Environment the service is watched in. One entry per environment, so
   * watching prod doesn't pull in dev. Empty/undefined = legacy entry watched
   * across all environments.
   */
  environment?: string;
}

function extractErrorDetail(error: unknown): string {
  return errorText(error);
}

function formatWatchlistError(action: string, error: unknown): Error {
  const status =
    typeof (error as { status?: unknown }).status === 'number' ? ` (${(error as { status: number }).status})` : '';
  const detail = extractErrorDetail(error).replace(/\s+/g, ' ').trim();
  const clipped = detail.length > 300 ? `${detail.slice(0, 300)}…` : detail;
  return new Error(`${action}${status}: ${clipped}`);
}

export async function getOpsWatchlist(): Promise<OpsWatchlistEntry[]> {
  try {
    const response = await lastValueFrom(
      getBackendSrv().fetch<OpsWatchlistEntry[]>({
        url: `${BASE_URL}/ops-watchlist`,
        method: 'GET',
      })
    );
    return response.data;
  } catch (error) {
    throw formatWatchlistError('failed to fetch plugin settings', error);
  }
}

export async function saveOpsWatchlist(entries: OpsWatchlistEntry[]): Promise<OpsWatchlistEntry[]> {
  try {
    const response = await lastValueFrom(
      getBackendSrv().fetch<OpsWatchlistEntry[]>({
        url: `${BASE_URL}/ops-watchlist`,
        method: 'POST',
        data: entries,
      })
    );
    return response.data;
  } catch (error) {
    throw formatWatchlistError('failed to save plugin settings', error);
  }
}

// ---- Custom metrics (#68 Phase 0) ----

export interface CustomMetric {
  name: string;
  /** Prometheus metadata type (counter, gauge, histogram, …) or a suffix-heuristic guess. */
  type: string;
  help: string;
  unit: string;
  /** Active series count for the family within the service filter. */
  series: number;
  /** Families over the series threshold are listed but not auto-charted. */
  highCardinality: boolean;
  /** Auto-chart hint derived from the metric type (#68 Phase 1). */
  chart: 'rate' | 'p95' | 'summary' | 'gauge';
}

export interface CustomMetricsResponse {
  metrics: CustomMetric[];
  truncated: boolean;
}

export async function getCustomMetrics(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<CustomMetricsResponse> {
  const params: Record<string, string> = { ...timeParams(from, to) };
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<CustomMetricsResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/custom-metrics`,
    params
  );
}

// ---- User feedback (M6) ----

export interface FeedbackEntry {
  timeMs: number;
  message: string;
  category: string;
  email?: string;
  sessionId?: string;
  fingerprint?: string;
  pageUrl?: string;
  appVersion?: string;
}

export interface FeedbackResponse {
  feedback: FeedbackEntry[];
  unavailable?: boolean;
}

// ---- Source-map doctor (#60) ----

export type SourcemapCheckStatus = 'pass' | 'fail' | 'skip';

/** One pass/fail step in the source-map diagnosis. */
export interface SourcemapCheck {
  name: string;
  status: SourcemapCheckStatus;
  detail?: string;
}

/**
 * Result of the server-side source-map "doctor": whether the referenced bundle
 * advertises a source map and whether that map is fetchable. This is pure
 * diagnostics — the plugin never resolves/symbolicates the stack itself
 * (that happens at ingest in Alloy's faro.receiver).
 */
export interface SourcemapDoctorResult {
  url: string;
  ok: boolean;
  checks: SourcemapCheck[];
  sourceMapUrl?: string;
}

/**
 * Diagnose why a minified frame's source map wasn't resolved. The backend
 * fetches the bundle from cdn.nav.no (host-allowlisted, server-side) and
 * reports a pass/fail checklist. `frameUrl` must be an absolute cdn.nav.no
 * script URL (see frames.firstScriptUrl).
 */
export async function getSourcemapDoctor(
  namespace: string,
  service: string,
  frameUrl: string
): Promise<SourcemapDoctorResult> {
  return fetchResource<SourcemapDoctorResult>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/sourcemap-doctor`,
    { url: frameUrl }
  );
}

/** Feedback captured via @nais/apm's captureFeedback(), newest first. */
export async function getFeedback(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string,
  sessionId?: string,
  fingerprint?: string
): Promise<FeedbackResponse> {
  const params: Record<string, string> = { ...timeParams(from, to) };
  if (environment) {
    params.environment = environment;
  }
  if (sessionId) {
    params.sessionId = sessionId;
  }
  if (fingerprint) {
    params.fingerprint = fingerprint;
  }
  return fetchResource<FeedbackResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/feedback`,
    params
  );
}

// ---- Endpoint detail (one server or consumer span name, from TraceQL metrics) ----

export type EndpointKind = 'server' | 'consumer';

export interface EndpointPeer {
  key: string;
  name: string;
  type: 'service' | 'database' | 'http' | 'messaging' | 'other';
  service?: string;
  dbSystem?: string;
  address?: string;
  calls: number;
  rate: number;
  errorRate: number;
  p95Ms: number;
  perRequest: number;
  timeShare: number;
}

export interface EndpointVersion {
  version: string;
  firstSeen: number;
  lastSeen: number;
  requests: number;
  rate: number;
  errorRate: number;
  p95Ms: number;
  active: boolean;
}

export interface EndpointSpanRow {
  service: string;
  span: string;
  kind: string;
  perRequest: number;
  avgMs: number;
  errorRate: number;
  timeShare: number;
}

export interface EndpointErrorGroup {
  where: string;
  type: string;
  statusCode?: string;
  count: number;
  firstSeen: number;
  lastSeen: number;
  buckets: number[];
  message?: string;
  traceId?: string;
  spanId?: string;
}

export interface EndpointStatusErrors {
  /** Empty for failed requests without a status code. */
  statusCode: string;
  /** "http" or "grpc" (a gRPC request without a code too); absent when there is no status code. */
  protocol?: 'http' | 'grpc';
  count: number;
  /** Per span-metric step (metricsStepMs), from the step the status code starts in. */
  buckets: number[];
}

/** One series of a long-window chart: a value per timeline bucket, null without data. */
export interface ChartSeries {
  name: string;
  values: Array<number | null>;
}

/** A span-metric answer per bucket: the charts of a long window. */
export interface SpanMetricsTimeline {
  /** Bucket starts (ms) and lengths (s): whole steps, and partial ones at the window's ends. */
  times: number[];
  seconds: number[];
  /** Requests that did not fail, and failed ones, per second. */
  requests: number[];
  errors: number[];
  /** p50 to p99 in ms, named "0.5" to "0.99". */
  latency: ChartSeries[];
  /**
   * Failed requests per second by status code, from statusCodesFrom on, named for the chart:
   * "500", "13 INTERNAL", "no status code (gRPC)", "" for no status code.
   */
  errorsByStatus: ChartSeries[];
  /** Seconds spent in calls out per bucket by peer: the whole service, background jobs included. */
  callTime: ChartSeries[];
  versionRequests: ChartSeries[];
  versionErrors: ChartSeries[];
  /** ms. */
  versionP95: ChartSeries[];
  topRequests?: ChartSeries[];
  /** ms. */
  topP95?: ChartSeries[];
  topErrors?: ChartSeries[];
}

export interface EndpointDetailResponse {
  /** 'traceql' when the numbers are there; `source` says where they come from. */
  mode: 'traceql' | 'unavailable';
  note?: string;
  endpoint: string;
  kind: EndpointKind;
  summary: {
    requests: number;
    errors: number;
    rate: number;
    errorRate: number;
    p50Ms: number;
    p95Ms: number;
    p99Ms: number;
    untracedRate: number;
  };
  upstreams: EndpointPeer[];
  downstreams: EndpointPeer[];
  versions: EndpointVersion[];
  spansDownstream: EndpointSpanRow[];
  spansUpstream: EndpointSpanRow[];
  errors: EndpointErrorGroup[];
  /** Every endpoint of the service (service overview only). */
  endpoints?: ServiceEndpointRow[];
  /** Sections whose queries Tempo did not answer: their numbers read 0 but are unknown. */
  incomplete?: string[];
  bucketMs: number;
  /** TraceQL metrics over the window, or span metrics (readsSpanMetrics in longRange.ts). */
  source?: 'traceql' | 'spanmetrics';
  /** Span metrics: the bucket width (a minute over an hour, up to a day over a month). */
  metricsStepMs?: number;
  /** Span metrics: the sections still read from the traces, over traceFrom..traceTo only. */
  traceSections?: string[];
  /** Span metrics: the part of the window the traces (and the trace lists) cover; absent when none. */
  traceFrom?: number;
  traceTo?: number;
  /** Set when the versions cover only the window from this time on. */
  versionsFrom?: number;
  /** Span metrics: failed requests by status code, HTTP or gRPC. */
  errorsByStatus?: EndpointStatusErrors[];
  /** Set when errorsByStatus covers only the window from this time on. */
  statusCodesFrom?: number;
  /** Span metrics: the latency histogram's highest bucket; a percentile at it is at least this. */
  latencyCapMs?: number;
  /**
   * Span metrics: each downstream's timeShare is its share of all the service's call time
   * (background jobs included) and perRequest is unknown.
   */
  callShares?: boolean;
  /** Span metrics: the window's latency distribution and its charts. */
  latency?: LatencyDistribution;
  timeline?: SpanMetricsTimeline;
}

export interface ServiceEndpointRow {
  name: string;
  kind: string;
  requests: number;
  rate: number;
  errors: number;
  errorRate: number;
  p50Ms: number;
  p95Ms: number;
  p99Ms: number;
  totalSec: number;
}

export interface EndpointTracePoint {
  t: number;
  d: number;
  e: boolean;
  traceId: string;
  spanId: string;
}

export interface EndpointBreakdownPart {
  label: string;
  type: 'self' | 'database' | 'http' | 'messaging' | 'other';
  ms: number;
}

export interface EndpointTraceRow {
  traceId: string;
  spanId: string;
  /** The request's span name (its endpoint). */
  name?: string;
  startMs: number;
  durationMs: number;
  method?: string;
  statusCode?: string;
  error: boolean;
  message?: string;
  clientIp?: string;
  version?: string;
  calls: number;
  breakdown: EndpointBreakdownPart[];
}

export interface EndpointTracesResponse {
  mode: 'traceql' | 'unavailable';
  note?: string;
  points: EndpointTracePoint[];
  traces: EndpointTraceRow[];
  /** Set when the sample covers only this part of a long window. */
  from?: number;
  to?: number;
  /** Set for a slowest-first list: the duration its last search kept requests above (0: none),
   * and whether that search returned every such request (the rows are then the slowest in the
   * window). */
  slowest?: { overMs: number; complete: boolean };
}

/** Which requests a trace list shows: the newest, or the slowest in the window. With minMs (the
 * window's p99, when the page knows it) the slowest search starts there. */
export interface TraceListOrder {
  order?: 'slowest';
  minMs?: number;
}

function traceOrderParams(o?: TraceListOrder): Record<string, string> {
  if (o?.order !== 'slowest') {
    return {};
  }
  return o.minMs && o.minMs > 0
    ? { order: 'slowest', minMs: String(Math.round(o.minMs * 1000) / 1000) }
    : { order: 'slowest' };
}

function endpointParams(
  name: string,
  kind: EndpointKind,
  from: number,
  to: number,
  tracesUid: string,
  extra?: Record<string, string>
): Record<string, string> {
  return { ...timeParams(from, to), name, kind, tracesUid, ...(extra ?? {}) };
}

export async function getEndpointDetail(
  namespace: string,
  service: string,
  name: string,
  kind: EndpointKind,
  from: number,
  to: number,
  tracesUid: string,
  environment?: string
): Promise<EndpointDetailResponse> {
  return fetchResource<EndpointDetailResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/endpoint`,
    endpointParams(name, kind, from, to, tracesUid, environment ? { environment } : undefined)
  );
}

export async function getEndpointTraces(
  namespace: string,
  service: string,
  name: string,
  kind: EndpointKind,
  from: number,
  to: number,
  tracesUid: string,
  status?: 'error' | 'ok',
  order?: TraceListOrder
): Promise<EndpointTracesResponse> {
  return fetchResource<EndpointTracesResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/endpoint/traces`,
    endpointParams(name, kind, from, to, tracesUid, { ...(status ? { status } : {}), ...traceOrderParams(order) })
  );
}

// ---- Dependency analysis (TraceQL metrics over every call to one dependency) ----

export interface DependencyOperationRow {
  operation: string;
  service: string;
  calls: number;
  rate: number;
  errorRate: number;
  p95Ms: number;
  totalSec: number;
}

export interface DependencyAnalysisResponse {
  mode: 'traceql' | 'unavailable';
  note?: string;
  calls: number;
  errors: number;
  totalSec: number;
  p50Ms: number;
  p95Ms: number;
  p99Ms: number;
  operations: DependencyOperationRow[];
  /** Where is the calling service. */
  errorGroups: EndpointErrorGroup[];
  bucketMs: number;
  selector: string;
  /** Some of Tempo's queries failed; note says which. */
  partial?: boolean;
}

export interface DependencyTraceRow {
  traceId: string;
  spanId: string;
  startMs: number;
  durationMs: number;
  service: string;
  operation: string;
  method?: string;
  statusCode?: string;
  error: boolean;
  message?: string;
}

export interface DependencyTracesResponse {
  mode: 'traceql' | 'unavailable';
  note?: string;
  points: EndpointTracePoint[];
  traces: DependencyTraceRow[];
}

export async function getDependencyAnalysis(
  name: string,
  from: number,
  to: number,
  tracesUid: string
): Promise<DependencyAnalysisResponse> {
  return fetchResource<DependencyAnalysisResponse>(`/dependencies/${encodeURIComponent(name)}/analysis`, {
    ...timeParams(from, to),
    tracesUid,
  });
}

export async function getDependencyTraces(
  name: string,
  from: number,
  to: number,
  tracesUid: string,
  status?: 'error'
): Promise<DependencyTracesResponse> {
  return fetchResource<DependencyTracesResponse>(`/dependencies/${encodeURIComponent(name)}/traces`, {
    ...timeParams(from, to),
    tracesUid,
    ...(status ? { status } : {}),
  });
}

// ---- Service overview (the endpoint page's numbers for every request of a service) ----

export async function getServiceOverview(
  namespace: string,
  service: string,
  from: number,
  to: number,
  tracesUid: string,
  environment?: string
): Promise<EndpointDetailResponse> {
  return fetchResource<EndpointDetailResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/overview`,
    {
      ...timeParams(from, to),
      tracesUid,
      ...(environment ? { environment } : {}),
    }
  );
}

/**
 * A span-metric summary's window a week earlier, bucket for bucket (backend lastweek.go): the
 * dashed "same time last week" lines. `times` are this week's bucket starts; null where span
 * metrics do not cover last week.
 */
export interface LastWeekTimeline {
  times: number[];
  /** Every request (failed ones too) and the failed ones, per second. */
  requests: Array<number | null>;
  errors: Array<number | null>;
  /** p95 in ms. */
  p95: Array<number | null>;
  /** Share (0..1) of the buckets with span metrics a week earlier. */
  coverage: number;
  failed?: boolean;
  note?: string;
}

/**
 * Last week for a span-metric answer: its timeline's window (first bucket start to last bucket
 * end, ms) and step (metricsStepMs), so the buckets line up. With an endpoint, that endpoint's.
 */
export async function getLastWeek(
  namespace: string,
  service: string,
  fromMs: number,
  toMs: number,
  stepMs: number,
  environment?: string,
  endpoint?: { name: string; kind: EndpointKind }
): Promise<LastWeekTimeline> {
  return fetchResource<LastWeekTimeline>(`/services/${nsParam(namespace)}/${encodeURIComponent(service)}/last-week`, {
    ...timeParams(fromMs, toMs),
    step: String(Math.round(stepMs / 1000)),
    ...(environment ? { environment } : {}),
    ...(endpoint ? { name: endpoint.name, kind: endpoint.kind } : {}),
  });
}

export async function getServiceOverviewTraces(
  namespace: string,
  service: string,
  from: number,
  to: number,
  tracesUid: string,
  status?: 'error',
  order?: TraceListOrder
): Promise<EndpointTracesResponse> {
  return fetchResource<EndpointTracesResponse>(
    `/services/${nsParam(namespace)}/${encodeURIComponent(service)}/overview/traces`,
    { ...timeParams(from, to), tracesUid, ...(status ? { status } : {}), ...traceOrderParams(order) }
  );
}
