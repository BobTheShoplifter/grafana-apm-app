import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

// Code hotspots from continuous profiles (pkg/plugin/profiles.go). The fetch/param helpers
// mirror client.ts (module-private there), as jobs.ts and analytics.ts do.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

/** One function's share of a merged profile, in the profile's sample unit. */
export interface ProfileFunction {
  /** The frame as the profiler wrote it. */
  name: string;
  function: string;
  /** "file:line" for file:function:line frames (Node), node_modules paths shortened. */
  file?: string;
  /** In the function's own code. */
  self: number;
  /** Including what it calls. */
  total: number;
}

export interface ProfileHotspotsResponse {
  /** False when there is no Pyroscope datasource. */
  available: boolean;
  note?: string;
  profileType?: string;
  profileTypes: string[];
  /** Sample unit: nanoseconds, bytes or count. */
  unit?: string;
  selector?: string;
  total: number;
  /** The runtime's idle pseudo-frame, left out of the lists. */
  idle: number;
  /** Small frames folded into "other". */
  truncated: number;
  versions: string[];
  /** Top functions by self time. */
  functions: ProfileFunction[];
  /** Top functions by total time. */
  byTotal: ProfileFunction[];
  /** Set when the profiles cover only this part of a long window (ms). */
  from?: number;
  to?: number;
}

export interface ProfileHotspotsOptions {
  profileType?: string;
  version?: string;
  pod?: string;
  limit?: number;
}

export async function getProfileHotspots(
  namespace: string,
  service: string,
  fromMs: number,
  toMs: number,
  opts: ProfileHotspotsOptions = {}
): Promise<ProfileHotspotsResponse> {
  const params: Record<string, string> = {
    from: String(Math.floor(fromMs / 1000)),
    to: String(Math.floor(toMs / 1000)),
  };
  if (opts.profileType) {
    params.profileType = opts.profileType;
  }
  if (opts.version) {
    params.version = opts.version;
  }
  if (opts.pod) {
    params.pod = opts.pod;
  }
  if (opts.limit) {
    params.limit = String(opts.limit);
  }
  const path = `/services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}/profiles/hotspots`;
  const res = await lastValueFrom(
    getBackendSrv().fetch<ProfileHotspotsResponse>({
      url: `${BASE_URL}${path}?${new URLSearchParams(params).toString()}`,
      method: 'GET',
      showErrorAlert: false,
    })
  );
  return res.data;
}
