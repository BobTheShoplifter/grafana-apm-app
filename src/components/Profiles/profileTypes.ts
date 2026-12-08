import { useCallback, useEffect, useRef, useState } from 'react';
import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';
import { sanitizeLabelValue } from '../../utils/sanitize';
import { getPyroscope, useCapabilities } from '../../utils/capabilities';

export const PYROSCOPE_DS_TYPE = 'grafana-pyroscope-datasource';

/** Pyroscope's labels for a service's profiles (OTel resource attributes, dots as underscores). */
export const PYROSCOPE_LABELS = {
  service: 'service_name',
  namespace: 'service_namespace',
  version: 'service_version',
  pod: 'pod',
} as const;

export interface ProfileTypeOption {
  label: string;
  value: string;
}

// LAST-RESORT fallback only. `value` is Pyroscope's fully-qualified profileTypeId in
// `name:sampleType:sampleUnit:periodType:periodUnit` form - the exact shape the
// grafana-pyroscope-datasource query model expects.
//
// These are the GO spellings, and a hardcoded list is why the Profiling tab rendered empty for
// every service that is not Go. Node's Pyroscope SDK pushes `wall`, not `process_cpu`, and
// spells its memory type differently too. Measured on one Node service:
//     asked for   process_cpu:cpu:nanoseconds:cpu:nanoseconds
//     exists      wall:cpu:nanoseconds:wall:nanoseconds
//     asked for   memory:inuse_space:bytes:space:bytes
//     exists      memory:inuse_space:bytes:inuse_space:bytes
// The real list is asked FOR THE SERVICE (useProfileTypes); this array survives only for the
// case where that call fails.
export const FALLBACK_PROFILE_TYPES: ProfileTypeOption[] = [
  { label: 'CPU', value: 'process_cpu:cpu:nanoseconds:cpu:nanoseconds' },
  { label: 'Memory — in-use space', value: 'memory:inuse_space:bytes:space:bytes' },
  { label: 'Memory — allocated space', value: 'memory:alloc_space:bytes:space:bytes' },
  { label: 'Memory — allocated objects', value: 'memory:alloc_objects:count:space:bytes' },
  { label: 'Goroutines', value: 'goroutine:goroutines:count:goroutine:count' },
];

/**
 * Human label for a profileTypeId: "wall:cpu:nanoseconds:wall:nanoseconds" -> "wall - cpu".
 * The first two segments are the profile name and the sample type, which is what distinguishes
 * one entry from another in the picker; the period half is noise to a reader.
 */
export function profileTypeLabel(id: string): string {
  const [name, sampleType] = id.split(':');
  return sampleType ? `${name} - ${sampleType}` : id;
}

/**
 * Pick the entry to open on: CPU time, whatever the runtime calls it. The runtime's own profiler
 * comes first (`wall:cpu` on Node, `cpu` on JVM SDKs) because it names the code. `process_cpu` is
 * Go's SDK profile but also what an eBPF profiler writes for every process; on a Node service
 * that is the native-only view (GC, thread pool, kernel), offered by the native-work hint rather
 * than opened by default. Anything else falls back to the first available.
 */
export function preferredProfileType(ids: string[]): string {
  const order = [/^wall:cpu:/, /^cpu:/, /^process_cpu:cpu:/, /^(process_cpu|cpu|wall):/];
  for (const re of order) {
    const hit = ids.find((id) => re.test(id));
    if (hit) {
      return hit;
    }
  }
  return ids[0];
}

/**
 * Frames in which a runtime's own profile lumps native work together: Node's wall profile puts
 * all native-thread CPU in ":Non JS threads activity", and GC in "(garbage collector)".
 */
const NATIVE_WORK_FRAMES = /Non JS threads activity|\(garbage collector\)/i;

/** The eBPF CPU profile, which breaks native work down (GC, thread-pool work, kernel). */
export const PROCESS_CPU_PREFIX = 'process_cpu:';

/**
 * The process_cpu profile type to suggest: when the shown profile is not it, the service has
 * it, and (with frames given) the shown profile has a native-work frame. Null otherwise. Pure.
 */
export function nativeWorkHint(
  profileTypes: string[],
  current: string,
  frames?: Array<{ name: string }>
): string | null {
  if (current.startsWith(PROCESS_CPU_PREFIX)) {
    return null;
  }
  const processCpu = profileTypes.find((id) => id.startsWith(PROCESS_CPU_PREFIX));
  if (!processCpu) {
    return null;
  }
  if (frames && !frames.some((f) => NATIVE_WORK_FRAMES.test(f.name))) {
    return null;
  }
  return processCpu;
}

/** The sample unit of a profile type: "nanoseconds", "bytes" or "count". */
export function profileUnit(id: string): string {
  return id.split(':')[2] ?? '';
}

export interface ProfileSelectorTarget {
  service: string;
  namespace?: string;
  version?: string;
  pod?: string;
}

/** A Pyroscope label selector for a service, optionally narrowed to a namespace, version or pod. */
export function pyroscopeSelector(t: ProfileSelectorTarget, serviceLabel: string = PYROSCOPE_LABELS.service): string {
  const parts = [`${serviceLabel}="${sanitizeLabelValue(t.service)}"`];
  if (t.namespace) {
    parts.push(`${PYROSCOPE_LABELS.namespace}="${sanitizeLabelValue(t.namespace)}"`);
  }
  if (t.version) {
    parts.push(`${PYROSCOPE_LABELS.version}="${sanitizeLabelValue(t.version)}"`);
  }
  if (t.pod) {
    parts.push(`${PYROSCOPE_LABELS.pod}="${sanitizeLabelValue(t.pod)}"`);
  }
  return `{${parts.join(', ')}}`;
}

/** The detected Pyroscope datasource's UID, or '' when there is none (or it is still loading). */
export function usePyroscopeUid(): string {
  const { caps } = useCapabilities();
  const p = getPyroscope(caps);
  return p?.available === true && p.uid ? p.uid : '';
}

/**
 * The profile types the selector really has in the window, asked from the datasource's own
 * labelValues resource (`__profile_type__` carries the fully-qualified ids), and the one to
 * show: the caller's pick while it is among them, else the CPU-ish one.
 *
 * Deliberately NOT the /resources/profileTypes route: that returns every type in the tenant,
 * including ones other services emit, which render empty.
 */
export function useProfileTypes(
  pyroscopeUid: string,
  selector: string,
  fromMs: number,
  toMs: number
): {
  options: ProfileTypeOption[];
  value: string;
  setValue: (v: string) => void;
  /** True once the datasource answered with at least one type. */
  discovered: boolean;
} {
  const [options, setOptions] = useState(FALLBACK_PROFILE_TYPES);
  const [value, setValue] = useState<string>(FALLBACK_PROFILE_TYPES[0].value);
  const [discovered, setDiscovered] = useState(false);
  // Only a type the user chose survives discovery; the initial value is just the fallback.
  const picked = useRef(false);
  const pick = useCallback((v: string) => {
    picked.current = true;
    setValue(v);
  }, []);

  useEffect(() => {
    if (!pyroscopeUid) {
      return;
    }
    let cancelled = false;
    lastValueFrom(
      getBackendSrv().fetch<string[]>({
        url: `/api/datasources/uid/${encodeURIComponent(pyroscopeUid)}/resources/labelValues`,
        params: {
          label: '__profile_type__',
          query: selector,
          // Pyroscope's label API takes epoch MILLISECONDS. A mismatch returns an empty list
          // rather than an error, which would look exactly like "service has no profiles".
          start: String(Math.floor(fromMs)),
          end: String(Math.floor(toMs)),
        },
        method: 'GET',
        showErrorAlert: false,
      })
    )
      .then((res) => {
        if (cancelled) {
          return;
        }
        const ids = (res.data ?? []).filter((id) => typeof id === 'string' && id.includes(':'));
        if (ids.length === 0) {
          return; // keep the fallback; the panels show their own empty state
        }
        setOptions(ids.map((id) => ({ label: profileTypeLabel(id), value: id })));
        setDiscovered(true);
        // A deliberate pick survives a time-range change that re-runs this. The fallback's first
        // entry (process_cpu) does not: an eBPF profiler gives every service a process_cpu
        // profile, and keeping it would open a Node service on its native-only view.
        setValue((current) => (picked.current && ids.includes(current) ? current : preferredProfileType(ids)));
      })
      .catch(() => {
        // Keep the fallback list: a discovery failure should not empty the picker.
      });
    return () => {
      cancelled = true;
    };
  }, [pyroscopeUid, selector, fromMs, toMs]);

  return { options, value, setValue: pick, discovered };
}
