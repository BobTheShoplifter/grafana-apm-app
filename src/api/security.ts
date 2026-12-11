import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

// Security (pkg/plugin/security*.go): the vulnerabilities in the images a service runs (Trivy
// Operator) and the runtime threats Falco saw in its containers. Both sources are optional.
// The fetch/param helpers mirror client.ts (module-private there), as handlers.ts does.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

async function fetchResource<T>(path: string, params?: Record<string, string>): Promise<T> {
  const url = params ? `${BASE_URL}${path}?${new URLSearchParams(params).toString()}` : `${BASE_URL}${path}`;
  const response = await lastValueFrom(getBackendSrv().fetch<T>({ url, method: 'GET' }));
  return response.data;
}

function timeParams(from: number, to: number): Record<string, string> {
  return { from: String(Math.floor(from / 1000)), to: String(Math.floor(to / 1000)) };
}

/** Which security sources exist (also on the capabilities answer, as `security`). */
export interface SecuritySources {
  /** Trivy Operator's per-image counts. */
  vulnerabilities: boolean;
  /** Trivy's per-CVE series (the operator's metricsVulnIdEnabled). */
  cveDetail: boolean;
  /** Falco events in Loki. */
  runtimeEvents: boolean;
}

export interface SeverityCounts {
  critical: number;
  high: number;
  medium: number;
  low: number;
  unknown: number;
}

export interface SecurityImage {
  /** repository:tag, or the pod spec's image without a Trivy report. */
  image: string;
  digest: string;
  /** Pods ran it at the window's end. */
  running: boolean;
  pods?: number;
  /** Trivy has a report for it; without one the counts are unknown, not zero. */
  scanned: boolean;
  counts: SeverityCounts;
  exposedSecrets?: number;
  /** Critical and High CVEs with a fixed version (with the per-CVE series). */
  fixable?: number;
}

export interface SecurityCVE {
  id: string;
  severity: string;
  package: string;
  packageType?: string;
  installed: string;
  fixed?: string;
  title?: string;
  score?: number;
  published?: string;
  url?: string;
  /** The running images that have it. */
  images: string[];
  /** Whether the service's processes load this package version; missing without their reports. */
  loaded?: boolean;
}

/** What the service's processes reported loading (observe's loaded_packages log lines). */
export interface LoadedPackages {
  /** Distinct name@version entries. */
  count: number;
  /** Processes that reported. */
  pods: number;
  /** Newest report, unix ms. */
  at: number;
}

export interface SecurityTrendPoint {
  t: number;
  critical: number;
  high: number;
}

export interface RuntimeRule {
  rule: string;
  priority: string;
  count: number;
  /** Newest event read (ms); missing when the read list was cut before it. */
  lastSeen?: number;
  pods?: string[];
  tags?: string[];
}

export interface RuntimeEvent {
  /** Unix ms. */
  time: number;
  rule: string;
  priority: string;
  namespace?: string;
  pod?: string;
  message: string;
  fields?: Record<string, string>;
}

export interface RuntimeSecurity {
  rules: RuntimeRule[];
  /** Newest first. */
  events: RuntimeEvent[];
  total: number;
  truncated?: boolean;
}

export interface ServiceSecurityResponse {
  sources: SecuritySources;
  /** Images the service ran in the window, running ones first. */
  images: SecurityImage[];
  /** The image most of its pods run at the window's end. */
  current?: SecurityImage;
  cves: SecurityCVE[];
  cvesTruncated?: boolean;
  trend: SecurityTrendPoint[];
  trendStep: number;
  runtime?: RuntimeSecurity;
  /** The processes' loaded-packages reports; missing when none came in. */
  loaded?: LoadedPackages;
  incomplete?: string[];
}

export function getServiceSecurity(
  namespace: string,
  service: string,
  from: number,
  to: number,
  environment?: string
): Promise<ServiceSecurityResponse> {
  const params = timeParams(from, to);
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<ServiceSecurityResponse>(
    `/services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}/security`,
    params
  );
}

export interface SecurityWorkload {
  cluster?: string;
  namespace: string;
  container: string;
  images: string[];
  pods: number;
  scanned: boolean;
  counts: SeverityCounts;
  exposedSecrets?: number;
  fixable?: number;
  runtimeEvents: number;
  /** Events of warning priority and above. */
  runtimeUrgent: number;
  /** False for a container with events but no pod at the window's end. */
  running: boolean;
}

export interface SecurityFleetResponse {
  sources: SecuritySources;
  workloads: SecurityWorkload[];
  /** The distinct running images, each counted once. */
  totals: SeverityCounts;
  images: number;
  truncated?: boolean;
  incomplete?: string[];
}

export function getSecurityFleet(from: number, to: number, environment?: string): Promise<SecurityFleetResponse> {
  const params = timeParams(from, to);
  if (environment) {
    params.environment = environment;
  }
  return fetchResource<SecurityFleetResponse>('/security', params);
}

/** Falco priorities, most urgent first. */
const PRIORITIES = ['emergency', 'alert', 'critical', 'error', 'warning', 'notice', 'informational', 'info', 'debug'];

/** A Falco priority's rank: 0 is the most urgent; unknown ones rank last. */
export function priorityRank(p: string): number {
  const i = PRIORITIES.indexOf(p.toLowerCase());
  return i < 0 ? PRIORITIES.length : i;
}

/** Warning and above: what pages someone. */
export function isUrgentPriority(p: string): boolean {
  return priorityRank(p) <= PRIORITIES.indexOf('warning');
}

/** The MITRE ATT&CK tags of a rule (tactics as "mitre_*", techniques as "T1234"). */
export function mitreTags(tags: string[] | undefined): string[] {
  return (tags ?? []).filter((t) => t.startsWith('mitre_') || /^T\d{4}(\.\d{3})?$/.test(t));
}
