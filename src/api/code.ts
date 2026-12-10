import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import pluginJson from '../plugin.json';
import { CodeVersion } from '../utils/sourceLinks';

// Where a deployed version's code is (pkg/plugin/sourcecode.go). The fetch helpers mirror
// client.ts (module-private there), as analytics.ts and profiles.ts do.

const BASE_URL = `/api/plugins/${pluginJson.id}/resources`;

/** At most this many versions per request (the backend's limit). */
export const MAX_CODE_VERSIONS = 10;

export async function getCodeVersions(
  namespace: string,
  service: string,
  versions: string[],
  fromMs: number,
  toMs: number,
  tracesUid?: string
): Promise<CodeVersion[]> {
  const params = new URLSearchParams({
    from: String(Math.floor(fromMs / 1000)),
    to: String(Math.floor(toMs / 1000)),
  });
  for (const v of versions.slice(0, MAX_CODE_VERSIONS)) {
    params.append('version', v);
  }
  if (tracesUid) {
    params.set('tracesUid', tracesUid);
  }
  const path = `/services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}/code`;
  const res = await lastValueFrom(
    getBackendSrv().fetch<{ versions: CodeVersion[] }>({
      url: `${BASE_URL}${path}?${params.toString()}`,
      method: 'GET',
      showErrorAlert: false,
    })
  );
  return res.data.versions ?? [];
}
