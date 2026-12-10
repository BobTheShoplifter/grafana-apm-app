import { useEffect, useMemo, useState } from 'react';
import { getCodeVersions, MAX_CODE_VERSIONS } from '../api/code';
import { CodeVersion } from './sourceLinks';

/**
 * Each version's code (repository and commit), asked only when `enabled` (a caller has frames
 * that could link) and kept for the page's life: a version's commit never changes, so every
 * view that shows the same version asks once. A failed request is forgotten, so the next view
 * asks again.
 */
const known = new Map<string, Promise<CodeVersion | undefined>>();

function key(namespace: string, service: string, version: string): string {
  return `${namespace}\u0000${service}\u0000${version}`;
}

/** Test hook: forget what was asked. */
export function resetCodeVersionCache() {
  known.clear();
}

export function useCodeVersions(
  namespace: string,
  service: string,
  versions: Array<string | undefined>,
  opts: { enabled: boolean; fromMs: number; toMs: number; tracesUid?: string }
): Map<string, CodeVersion> {
  // A new array each render with the same versions must not ask again: key on the text.
  const joined = Array.from(new Set(versions.filter((v): v is string => Boolean(v && v.trim()))))
    .slice(0, MAX_CODE_VERSIONS)
    .join('\u0000');
  const wanted = useMemo(() => (joined ? joined.split('\u0000') : []), [joined]);
  const [found, setFound] = useState<Map<string, CodeVersion>>(new Map());
  const { enabled, fromMs, toMs, tracesUid } = opts;

  useEffect(() => {
    if (!enabled || wanted.length === 0 || !service) {
      return;
    }
    let cancelled = false;
    const missing = wanted.filter((v) => !known.has(key(namespace, service, v)));
    if (missing.length > 0) {
      const request = getCodeVersions(namespace, service, missing, fromMs, toMs, tracesUid);
      for (const v of missing) {
        const k = key(namespace, service, v);
        known.set(
          k,
          request.then(
            (list) => list.find((c) => c.version === v),
            () => {
              known.delete(k);
              return undefined;
            }
          )
        );
      }
    }
    Promise.all(wanted.map((v) => known.get(key(namespace, service, v)))).then((list) => {
      if (cancelled) {
        return;
      }
      const next = new Map<string, CodeVersion>();
      list.forEach((c) => c && next.set(c.version, c));
      setFound(next);
    });
    return () => {
      cancelled = true;
    };
    // The window only says where to look the first time; a new window does not ask again.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, namespace, service, wanted, tracesUid]);

  return found;
}
