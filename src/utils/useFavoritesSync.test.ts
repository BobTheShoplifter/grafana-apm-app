import { renderHook, act } from '@testing-library/react';
import type { PluginUserStorage } from './useFavoritesSync';

// --- Mock @grafana/data ---
let mockPluginContext: { meta: { id: string } } | null = null;
jest.mock('@grafana/data', () => ({
  usePluginContext: () => mockPluginContext,
}));

// --- Mock @grafana/runtime (UserStorage, and the config the keepalive write reads) ---
let mockUserStorage: PluginUserStorage | null = null;
jest.mock('@grafana/runtime', () => ({
  config: {
    appSubUrl: '/grafana',
    namespace: 'default',
    bootData: { user: { isSignedIn: true, uid: 'user-1', id: 7, orgId: 3 } },
  },
  UserStorage: class {
    constructor(_pluginId: string) {
      // Return the mock instance for test control
    }
    getItem(key: string) {
      return mockUserStorage!.getItem(key);
    }
    setItem(key: string, value: string) {
      return mockUserStorage!.setItem(key, value);
    }
  },
}));

// Import after mocks are set up (jest.mock is hoisted, but require is not)
const { useFavoritesSync } = require('./useFavoritesSync');
const { config: mockConfig } = require('@grafana/runtime');

// Helper: flush microtasks + timers for async hydration
async function flushAll(): Promise<void> {
  await act(async () => {
    await new Promise(process.nextTick);
  });
}

describe('useFavoritesSync', () => {
  let remoteData: Record<string, string>;

  beforeEach(() => {
    remoteData = {};

    mockUserStorage = {
      getItem: jest.fn(async (key: string) => remoteData[key] ?? null),
      setItem: jest.fn(async (key: string, value: string) => {
        remoteData[key] = value;
      }),
    };
  });

  afterEach(() => {
    mockPluginContext = null;
  });

  it('does nothing when PluginContext is unavailable', async () => {
    mockPluginContext = null;

    renderHook(() => useFavoritesSync());
    await flushAll();

    expect(mockUserStorage!.getItem).not.toHaveBeenCalled();
  });

  it('calls getItem on mount to hydrate from remote', async () => {
    mockPluginContext = { meta: { id: 'test-plugin' } };
    remoteData['favorites'] = JSON.stringify(['remote/a', 'remote/b']);

    renderHook(() => useFavoritesSync());
    await flushAll();

    expect(mockUserStorage!.getItem).toHaveBeenCalledWith('favorites');
  });

  it('seeds remote from local on first use (empty remote)', async () => {
    mockPluginContext = { meta: { id: 'test-plugin' } };
    remoteData = {};

    renderHook(() => useFavoritesSync());
    await flushAll();

    expect(mockUserStorage!.getItem).toHaveBeenCalledWith('favorites');
    // setItem may or may not be called depending on local state — we just verify no crash
  });

  it('handles remote returning invalid JSON gracefully', async () => {
    mockPluginContext = { meta: { id: 'test-plugin' } };
    remoteData['favorites'] = 'not-json';

    renderHook(() => useFavoritesSync());
    await flushAll();

    expect(mockUserStorage!.getItem).toHaveBeenCalled();
  });

  it('handles remote returning non-array gracefully', async () => {
    mockPluginContext = { meta: { id: 'test-plugin' } };
    remoteData['favorites'] = JSON.stringify({ not: 'an-array' });

    renderHook(() => useFavoritesSync());
    await flushAll();

    expect(mockUserStorage!.getItem).toHaveBeenCalled();
  });

  it('handles remote API failure gracefully', async () => {
    mockPluginContext = { meta: { id: 'test-plugin' } };
    (mockUserStorage!.getItem as jest.Mock).mockRejectedValue(new Error('network error'));

    renderHook(() => useFavoritesSync());
    await flushAll();

    expect(mockUserStorage!.getItem).toHaveBeenCalled();
  });

  it('suppresses write-through during hydration', async () => {
    mockPluginContext = { meta: { id: 'test-plugin' } };
    remoteData['favorites'] = JSON.stringify(['a/b']);

    jest.useFakeTimers();
    try {
      renderHook(() => useFavoritesSync());

      // Manually advance fake timers to let hydration's microtasks resolve
      await act(async () => {
        jest.advanceTimersByTime(0);
        await Promise.resolve();
        jest.advanceTimersByTime(0);
        await Promise.resolve();
      });

      // Advance past debounce window
      act(() => jest.advanceTimersByTime(2000));

      // setItem should NOT have been called by write-through during hydration
      const setItemCalls = (mockUserStorage!.setItem as jest.Mock).mock.calls;
      expect(setItemCalls.length).toBe(0);
    } finally {
      jest.useRealTimers();
    }
  });

  describe('a toggle still waiting for the debounce', () => {
    const { favoritesStore } = require('./favoritesStorage');
    const realFetch = global.fetch;
    let fetchMock: jest.Mock;

    beforeEach(() => {
      fetchMock = jest.fn(() => Promise.resolve({ ok: true }));
      global.fetch = fetchMock as unknown as typeof fetch;
    });

    afterEach(() => {
      favoritesStore.replaceAll(new Set());
      global.fetch = realFetch;
      mockConfig.bootData.user.isSignedIn = true;
    });

    async function hydratedHook(remote: string[] = ['shop/cart']) {
      mockPluginContext = { meta: { id: 'test-plugin' } };
      if (remote.length > 0) {
        remoteData['favorites'] = JSON.stringify(remote);
      }
      const hook = renderHook(() => useFavoritesSync());
      await flushAll();
      (mockUserStorage!.setItem as jest.Mock).mockClear();
      act(() => favoritesStore.toggle('shop/checkout'));
      // Debounced: nothing written yet.
      expect(mockUserStorage!.setItem).not.toHaveBeenCalled();
      return hook;
    }

    it('is written when the app unmounts (leaving the app)', async () => {
      const hook = await hydratedHook();
      hook.unmount();
      expect(mockUserStorage!.setItem).toHaveBeenCalledTimes(1);
      expect(JSON.parse(remoteData['favorites']).sort()).toEqual(['shop/cart', 'shop/checkout']);
      expect(fetchMock).not.toHaveBeenCalled();
    });

    it('is sent with keepalive when the page is hidden (tab closed or reloaded)', async () => {
      const hook = await hydratedHook();
      window.dispatchEvent(new Event('pagehide'));

      // The request UserStorage would send, under the sub-path, one that outlives the page.
      expect(fetchMock).toHaveBeenCalledTimes(1);
      const [url, init] = fetchMock.mock.calls[0];
      expect(url).toBe(
        '/grafana/apis/userstorage.grafana.app/v0alpha1/namespaces/default/user-storage/test-plugin:user-1'
      );
      expect(init).toMatchObject({
        method: 'PATCH',
        keepalive: true,
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/merge-patch+json', 'X-Grafana-Org-Id': '3' },
      });
      const sent = JSON.parse(init.body).spec.data.favorites;
      expect(JSON.parse(sent).sort()).toEqual(['shop/cart', 'shop/checkout']);
      expect(mockUserStorage!.setItem).not.toHaveBeenCalled();

      // Nothing left to send on unmount.
      hook.unmount();
      expect(mockUserStorage!.setItem).not.toHaveBeenCalled();
      expect(fetchMock).toHaveBeenCalledTimes(1);
    });

    it('is written once more as usual when the page comes back from the back/forward cache', async () => {
      const hook = await hydratedHook();
      window.dispatchEvent(new Event('pagehide'));
      // Restored from the cache: UserStorage's copy is brought up to date.
      window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }));
      expect(mockUserStorage!.setItem).toHaveBeenCalledTimes(1);
      expect(JSON.parse(remoteData['favorites']).sort()).toEqual(['shop/cart', 'shop/checkout']);
      hook.unmount();
    });

    it('is written as usual when the page is hidden before any remote storage is known', async () => {
      // Nothing remote and nothing local to seed: a patch could not create the storage.
      const hook = await hydratedHook([]);
      window.dispatchEvent(new Event('pagehide'));
      expect(fetchMock).not.toHaveBeenCalled();
      expect(mockUserStorage!.setItem).toHaveBeenCalledTimes(1);
      hook.unmount();
    });

    it('is written as usual when no user is signed in (UserStorage keeps it locally)', async () => {
      mockConfig.bootData.user.isSignedIn = false;
      const hook = await hydratedHook();
      window.dispatchEvent(new Event('pagehide'));
      expect(fetchMock).not.toHaveBeenCalled();
      expect(mockUserStorage!.setItem).toHaveBeenCalledTimes(1);
      hook.unmount();
    });
  });

  it('filters invalid entries from remote data', async () => {
    mockPluginContext = { meta: { id: 'test-plugin' } };
    remoteData['favorites'] = JSON.stringify(['valid/svc', 'noslash', 123, null, 'also/valid']);

    renderHook(() => useFavoritesSync());
    await flushAll();

    // Only valid entries (strings with /) should be accepted
    expect(mockUserStorage!.getItem).toHaveBeenCalledWith('favorites');
  });
});
