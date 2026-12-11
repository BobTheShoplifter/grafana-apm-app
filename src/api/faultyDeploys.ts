import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';

// Faulty deploys (pkg/plugin/faultydeploys.go): service versions that started serving within the
// last hour and fail far more of their requests than the service did before them.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

export interface FaultyDeploy {
  service: string;
  namespace: string;
  environment?: string;
  version: string;
  /** Percent of the version's requests that failed in the last 10 minutes. */
  errorRate: number;
  /** Percent the service failed in the hour before the version. */
  beforeRate: number;
  /** The version's requests in the last 10 minutes. */
  requests: number;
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
