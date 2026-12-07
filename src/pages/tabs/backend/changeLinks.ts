import { dateTimeFormat } from '@grafana/data';
import { DeployEvent } from '../../../api/changes';
import { shortVersion } from '../../endpoint/format';

/** URL param that opens the deployment comparison drawer on a version (docs/url-contract.md). */
export const DEPLOY_COMPARE_PARAM = 'deploy';

/** DOM ids of the service summary's sections, so a change flag can scroll to its evidence. */
export const backendSectionId = {
  summary: 'apm-backend-summary',
  endpoints: 'apm-backend-endpoints',
  deployments: 'apm-backend-deployments',
  errors: 'apm-backend-errors',
} as const;

export type BackendSection = keyof typeof backendSectionId;

export function scrollToBackendSection(section: BackendSection): void {
  document.getElementById(backendSectionId[section])?.scrollIntoView({ behavior: 'smooth', block: 'start' });
}

/** "14:05" today, "Dec 6, 14:05" on another day, in the user's time zone. */
export function deployTime(ms: number, now = Date.now()): string {
  const sameDay = dateTimeFormat(ms, { format: 'YYYY-MM-DD' }) === dateTimeFormat(now, { format: 'YYYY-MM-DD' });
  return dateTimeFormat(ms, { format: sameDay ? 'HH:mm' : 'MMM D, HH:mm' });
}

/** A version short enough to read: commit SHAs and image digests cut to 12 characters. */
export function shortDeployVersion(v: string): string {
  const digest = v.match(/^sha256:([0-9a-f]{13,})$/i);
  return digest ? `sha256:${digest[1].slice(0, 12)}` : shortVersion(v);
}

/** A deploy as the user knows it: its version, or "the last rollout" when spans carry none. */
export function deployName(d: Pick<DeployEvent, 'version'>): string {
  return d.version ? shortDeployVersion(d.version) : 'the last rollout';
}
