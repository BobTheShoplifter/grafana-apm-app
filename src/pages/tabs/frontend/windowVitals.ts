import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import { VITAL_DEFS } from './constants';
import { histogramVitalInstant } from './queries/histogram-builders';

/**
 * Each Core Web Vital's p75 over the picked window [fromMs, toMs], for the bullet charts, from
 * the Alloy histograms. `filter` is the histograms' label matcher (histogramFilter). A vital
 * with no measurement in the window is left out, so an empty result means none at all.
 *
 * The /frontend probe answers whether the app is instrumented, over a fixed 6h; the numbers on
 * the tab follow the time picker.
 */
export async function getWindowVitals(
  metricsUid: string,
  filter: string,
  fromMs: number,
  toMs: number
): Promise<Record<string, number>> {
  const window = `${Math.max(60, Math.round((toMs - fromMs) / 1000))}s`;
  const res = await lastValueFrom(
    getBackendSrv().fetch<any>({
      url: '/api/ds/query',
      method: 'POST',
      data: {
        from: String(fromMs),
        to: String(toMs),
        queries: VITAL_DEFS.map((def) => ({
          refId: def.key,
          datasource: { uid: metricsUid },
          expr: histogramVitalInstant(def.key, filter, window),
          instant: true,
          range: false,
        })),
      },
    })
  );
  const results = res.data?.results ?? {};
  const vitals: Record<string, number> = {};
  for (const def of VITAL_DEFS) {
    const result = results[def.key];
    if (result?.error) {
      throw new Error(result.error);
    }
    // An instant query's frame: [times, values]. No data or NaN (no observation) comes back
    // empty or null.
    const value = result?.frames?.[0]?.data?.values?.[1]?.[0];
    if (typeof value === 'number' && Number.isFinite(value)) {
      vitals[def.key] = Math.round(value * 100) / 100;
    }
  }
  return vitals;
}
