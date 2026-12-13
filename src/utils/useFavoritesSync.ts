import { useEffect, useMemo, useRef } from 'react';
import { usePluginContext } from '@grafana/data';
import { config } from '@grafana/runtime';
import { favoritesStore } from './favoritesStorage';

const REMOTE_KEY = 'favorites';

export interface PluginUserStorage {
  getItem(key: string): Promise<string | null>;
  setItem(key: string, value: string): Promise<void>;
}

/**
 * Get the user storage instance directly — avoids the hook that throws
 * when PluginContext is missing (e.g., in tests).
 */
function createUserStorage(pluginId: string): PluginUserStorage | null {
  try {
    const runtime = require('@grafana/runtime') as { UserStorage?: new (id: string) => PluginUserStorage };
    const { UserStorage } = runtime;
    if (UserStorage) {
      return new UserStorage(pluginId);
    }
  } catch {
    // Not available (e.g., test environment)
  }
  return null;
}

/**
 * Write `value` under `key` with a request the browser finishes after the page is gone: the
 * merge patch UserStorage.setItem sends to the plugin's per-user storage, with fetch's
 * keepalive (an ordinary request still in flight when the tab closes is dropped). A patch only
 * updates a storage that exists. Returns false, sending nothing, when there is no signed-in user
 * (UserStorage then keeps the value in localStorage, which the ordinary write does at once).
 */
function patchWithKeepalive(pluginId: string, key: string, value: string): boolean {
  const user = config.bootData?.user;
  if (!user?.isSignedIn || !config.namespace) {
    return false;
  }
  // The resource name and URL UserStorage uses, under Grafana's sub-path (getBackendSrv adds it).
  const userUid = user.uid === '' ? String(user.id) : user.uid;
  const url =
    `${config.appSubUrl ?? ''}/apis/userstorage.grafana.app/v0alpha1/namespaces/${config.namespace}` +
    `/user-storage/${pluginId}:${userUid}`;
  fetch(url, {
    method: 'PATCH',
    keepalive: true,
    credentials: 'same-origin',
    headers: {
      'Content-Type': 'application/merge-patch+json',
      Accept: 'application/json, text/plain, */*',
      'X-Grafana-Org-Id': String(user.orgId),
    },
    body: JSON.stringify({ spec: { data: { [key]: value } } }),
  }).catch(() => {
    // The page is going away; localStorage has the data.
  });
  return true;
}

/** Parse and validate a remote favorites JSON string into a Set. */
function parseRemoteFavorites(raw: string): Set<string> | null {
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) {
      return null;
    }
    return new Set(parsed.filter((s): s is string => typeof s === 'string' && s.includes('/')));
  } catch {
    return null;
  }
}

/**
 * Syncs the local FavoritesStore with Grafana's per-user backend storage.
 *
 * Model: **remote-authoritative**
 * - localStorage is a fast cache for instant rendering (no loading flash)
 * - On mount: remote state replaces local state (deletions propagate across devices)
 * - If remote is empty and local has data, local is seeded to remote (one-time migration)
 * - On user toggle: optimistic local update + debounced write-through to remote; a write still
 *   waiting when the app unmounts is sent at once, and when the page is hidden it is sent with
 *   keepalive so it outlives the tab
 *
 * Call this hook once at the app root level.
 */
export function useFavoritesSync(): void {
  const context = usePluginContext();
  const pluginId = context?.meta.id ?? null;

  // Stable storage instance for the lifetime of the plugin
  const storage = useMemo(() => (pluginId ? createUserStorage(pluginId) : null), [pluginId]);

  // Write-through is only enabled after initial hydration completes
  const hydrated = useRef(false);
  // The remote storage is known to exist (read from, or written to), so a patch can update it.
  const remoteExists = useRef(false);

  // Hydrate: load remote state → replace local
  useEffect(() => {
    if (!storage) {
      return;
    }
    let cancelled = false;

    async function hydrate() {
      try {
        const raw = await storage!.getItem(REMOTE_KEY);
        if (cancelled) {
          return;
        }

        if (raw) {
          // Remote has data — it is authoritative, replace local
          remoteExists.current = true;
          const remote = parseRemoteFavorites(raw);
          if (remote) {
            favoritesStore.replaceAll(remote);
          }
        } else {
          // Remote is empty — seed from local (one-time migration)
          const local = [...favoritesStore.getSnapshot()];
          if (local.length > 0) {
            await storage!.setItem(REMOTE_KEY, JSON.stringify(local));
            remoteExists.current = true;
          }
        }
      } catch {
        // Remote unavailable — localStorage continues working as standalone fallback
      }

      if (!cancelled) {
        hydrated.current = true;
      }
    }

    hydrate();
    return () => {
      cancelled = true;
    };
  }, [storage]);

  // Write-through: debounced sync of local changes to remote
  useEffect(() => {
    if (!storage || !pluginId) {
      return;
    }
    let timeoutId: ReturnType<typeof setTimeout> | null = null;
    // A write went out with keepalive as the page was hidden (see onPageShow).
    let sentOnHide = false;

    const write = () => {
      timeoutId = null;
      const current = [...favoritesStore.getSnapshot()];
      storage!.setItem(REMOTE_KEY, JSON.stringify(current)).then(
        () => {
          remoteExists.current = true;
        },
        () => {
          // Silently ignore — localStorage has the data, next toggle retries
        }
      );
    };

    // A write still waiting for its debounce is sent now, not dropped: the remote copy is
    // authoritative, so a toggle that never reaches it is reverted on the next visit.
    const flush = () => {
      if (timeoutId) {
        clearTimeout(timeoutId);
        write();
      }
    };

    // Closing or reloading the tab fires only pagehide, and the browser drops ordinary requests
    // still in flight as the page goes: the pending write goes out with keepalive instead. That
    // can only update an existing storage; before one is known, it is written as usual.
    const flushOnHide = () => {
      if (!timeoutId) {
        return;
      }
      clearTimeout(timeoutId);
      timeoutId = null;
      const value = JSON.stringify([...favoritesStore.getSnapshot()]);
      if (remoteExists.current && patchWithKeepalive(pluginId, REMOTE_KEY, value)) {
        sentOnHide = true;
      } else {
        write();
      }
    };

    // A page kept in the back/forward cache comes back with UserStorage's cached copy older than
    // what went out on hide, and the next read in this page would bring the old favourites back.
    // Writing once more as usual brings that copy up to date.
    const onPageShow = (e: PageTransitionEvent) => {
      if (e.persisted && sentOnHide) {
        sentOnHide = false;
        write();
      }
    };

    const unsubscribe = favoritesStore.subscribe(() => {
      // Suppress write-through until hydration is complete to avoid
      // writing stale local state back to remote
      if (!hydrated.current) {
        return;
      }

      if (timeoutId) {
        clearTimeout(timeoutId);
      }
      timeoutId = setTimeout(write, 1000); // 1s debounce to batch rapid toggles
    });

    // Leaving the app unmounts this hook (UserStorage writes it then); leaving the page does not.
    window.addEventListener('pagehide', flushOnHide);
    window.addEventListener('pageshow', onPageShow);

    return () => {
      unsubscribe();
      window.removeEventListener('pagehide', flushOnHide);
      window.removeEventListener('pageshow', onPageShow);
      flush();
    };
  }, [storage, pluginId]);
}
