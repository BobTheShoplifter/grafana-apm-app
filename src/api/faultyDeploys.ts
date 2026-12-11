import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

// Faulty deploys (pkg/plugin/faultydeploys.go): service versions that started serving within the
// last hour and fail far more of their requests than the service's other versions (normally the
// previous one) did in the last hour.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

export interface FaultyDeploy {
  service: string;
  namespace: string;
  environment?: string;
  version: string;
  /** Percent of the version's requests that failed in the last 10 minutes. */
  errorRate: number;
  /** Percent the service's other versions failed in the last hour. */
  beforeRate: number;
  /** The version's requests in the last 10 minutes. */
  requests: number;
  /** Those other versions, the most requests first. */
  previousVersions?: string[];
}

export interface FaultyDeploysResponse {
  deploys: FaultyDeploy[];
  at: number;
}

/** One answer for the whole page, kept for a minute (the service list and header both ask). */
const kept = new Map<string, { at: number; answer: Promise<FaultyDeploysResponse> }>();

export function getFaultyDeploys(environment?: string): Promise<FaultyDeploysResponse> {
  const key = environment ?? '';
  const hit = kept.get(key);
  if (hit && Date.now() - hit.at < 60_000) {
    return hit.answer;
  }
  const params = new URLSearchParams(environment ? { environment } : {});
  const answer = lastValueFrom(
    getBackendSrv().fetch<FaultyDeploysResponse>({
      url: `${BASE_URL}/faulty-deploys?${params.toString()}`,
      method: 'GET',
    })
  ).then((r) => r.data);
  kept.set(key, { at: Date.now(), answer });
  answer.catch(() => kept.delete(key));
  return answer;
}

/** Test hook. */
export function resetFaultyDeploysCache(): void {
  kept.clear();
}

/** The faulty deploy of a service, if it has one. */
export function faultyDeployOf(
  deploys: FaultyDeploy[] | undefined,
  service: string,
  namespace?: string
): FaultyDeploy | undefined {
  return deploys?.find((d) => d.service === service && (!namespace || !d.namespace || d.namespace === namespace));
}

/**
 * Which of a service's deploys rolled out its faulty version: the newest deploy of that version,
 * else the newest new-image deploy in the hour before now (span metrics and image tags can name
 * versions differently). The same pick as the What changed list (backend markFaultyDeploy).
 * Returns its index, or -1. Pure.
 */
export function faultyDeployIndex(
  deploys: Array<{ time: number; version?: string; change?: string }>,
  faulty: FaultyDeploy | undefined,
  nowSec: number
): number {
  if (!faulty) {
    return -1;
  }
  let pick = -1;
  let pickTime = -Infinity;
  let fallback = -1;
  let fallbackTime = -Infinity;
  deploys.forEach((d, i) => {
    if (d.change === 'config') {
      return;
    }
    if (d.version === faulty.version && d.time > pickTime) {
      pick = i;
      pickTime = d.time;
    } else if (d.time >= nowSec - 3600 && d.time > fallbackTime) {
      fallback = i;
      fallbackTime = d.time;
    }
  });
  return pick >= 0 ? pick : fallback;
}

/** What a faulty version was compared with: "1.6.1", "1.6.1 and 1.6.0", "1.6.1 and 2 other versions". */
export function previousVersionsText(versions: string[] | undefined): string {
  const vs = versions ?? [];
  if (vs.length === 0) {
    return 'the previous version';
  }
  if (vs.length <= 2) {
    return vs.join(' and ');
  }
  return `${vs[0]} and ${vs.length - 1} other versions`;
}

/** The numbers behind a faulty mark, in one sentence. */
export function faultyText(f: FaultyDeploy): string {
  return (
    `Faulty: ${f.version} fails ${f.errorRate.toFixed(1)}% of its requests in the last 10 minutes ` +
    `(${Math.round(f.requests)} requests), against ${f.beforeRate.toFixed(1)}% for ` +
    `${previousVersionsText(f.previousVersions)} in the last hour.`
  );
}
