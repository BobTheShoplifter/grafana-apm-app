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

/** One function's time before and after a deploy, in the profile's unit. */
export interface ProfileFunctionChange {
  name: string;
  function: string;
  file?: string;
  selfBefore: number;
  selfAfter: number;
  totalBefore: number;
  totalAfter: number;
}

/** One side of a profile comparison. */
export interface ProfileDiffSide {
  /** Unix ms. */
  from: number;
  to: number;
  /** The version the side is narrowed to; empty when it is every process in the window. */
  version?: string;
  total: number;
  idle: number;
  /** Total without the idle frame: what the shares are of. */
  busy: number;
}

/** The merged call tree depth first: values/self before, valuesRight/selfRight after. */
export interface ProfileDiffTree {
  names: string[];
  labels: number[];
  levels: number[];
  values: number[];
  self: number[];
  valuesRight: number[];
  selfRight: number[];
}

export interface ProfileDiffResponse {
  available: boolean;
  note?: string;
  profileType?: string;
  profileTypes: string[];
  unit?: string;
  before: ProfileDiffSide;
  after: ProfileDiffSide;
  /** Functions whose share of the busy time grew, most first. */
  slower: ProfileFunctionChange[];
  /** And shrank. */
  faster: ProfileFunctionChange[];
  tree?: ProfileDiffTree;
}

/** What changed in the code with a deploy: the profile after it against before it. */
export async function getProfileDiff(
  namespace: string,
  service: string,
  opts: { version: string; previous?: string; deployedAtMs: number; windowSec: number; profileType?: string }
): Promise<ProfileDiffResponse> {
  const params: Record<string, string> = {
    version: opts.version,
    deployedAt: String(Math.floor(opts.deployedAtMs / 1000)),
    window: String(Math.floor(opts.windowSec)),
  };
  if (opts.previous) {
    params.previous = opts.previous;
  }
  if (opts.profileType) {
    params.profileType = opts.profileType;
  }
  const path = `/services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}/profiles/diff`;
  const res = await lastValueFrom(
    getBackendSrv().fetch<ProfileDiffResponse>({
      url: `${BASE_URL}${path}?${new URLSearchParams(params).toString()}`,
      method: 'GET',
      showErrorAlert: false,
    })
  );
  return res.data;
}
