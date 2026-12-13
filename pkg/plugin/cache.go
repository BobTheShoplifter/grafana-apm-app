package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// responseCache is a simple in-memory cache for expensive API responses.
// Keys are hashed from the handler name + query parameters, values are
// pre-serialized JSON bytes with a TTL.
type responseCache struct {
	mu      sync.RWMutex
	entries map[string]*cacheEntry
	ttl     time.Duration
	maxSize int
	group   singleflight.Group
}

type cacheEntry struct {
	data      []byte
	createdAt time.Time
}

func newResponseCache() *responseCache {
	const ttl = 30 * time.Second
	const maxSize = 200
	return &responseCache{
		entries: make(map[string]*cacheEntry, maxSize),
		ttl:     ttl,
		maxSize: maxSize,
	}
}

// roundedUnix rounds a timestamp down to a 30s bucket for cache keys, so
// near-simultaneous requests with slightly different ranges share entries.
func roundedUnix(t time.Time) string {
	return fmt.Sprintf("%d", t.Unix()/30*30)
}

// cacheKey builds a deterministic cache key from handler name and params.
func cacheKey(handler string, params ...string) string {
	h := sha256.New()
	h.Write([]byte(handler))
	for _, p := range params {
		h.Write([]byte("|"))
		h.Write([]byte(p))
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

// get returns cached JSON bytes if the entry exists and hasn't expired.
func (c *responseCache) get(key string) ([]byte, bool) {
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()

	if !ok {
		return nil, false
	}
	if time.Since(entry.createdAt) > c.ttl {
		// Lazy cleanup of expired entry
		c.mu.Lock()
		if e, exists := c.entries[key]; exists && time.Since(e.createdAt) > c.ttl {
			delete(c.entries, key)
		}
		c.mu.Unlock()
		return nil, false
	}
	return entry.data, true
}

// set stores pre-serialized JSON bytes in the cache.
func (c *responseCache) set(key string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Evict expired entries if at capacity
	if len(c.entries) >= c.maxSize {
		now := time.Now()
		for k, e := range c.entries {
			if now.Sub(e.createdAt) > c.ttl {
				delete(c.entries, k)
			}
		}
	}

	// Hard limit: drop the write if still at capacity after eviction
	if len(c.entries) >= c.maxSize {
		return
	}

	c.entries[key] = &cacheEntry{data: data, createdAt: time.Now()}
}

// setJSON marshals the value and stores it.
func (c *responseCache) setJSON(key string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	c.set(key, data)
}

// sharedWorkTimeout bounds work that every caller asking for the same answer waits on (the
// response cache's computations, the memos'). Such work runs detached from the request that
// started it (detachedContext), so this is what stops it.
const sharedWorkTimeout = 5 * time.Minute

// detachedContext keeps ctx's values (the auth-forwarding clients, the headers) and its
// deadline, at most sharedWorkTimeout away, but not its cancellation. Work shared between
// callers runs on it: when the caller that started it goes away (a reload), the callers still
// waiting must not get its cancellation, nor a cut-short answer kept for everyone.
func detachedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(sharedWorkTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	return context.WithDeadline(context.WithoutCancel(ctx), deadline)
}

// getOrCompute returns cached JSON bytes on hit; on miss it runs compute,
// coalescing concurrent callers for the same key into a single execution
// (stampede protection — wallboards polling in lockstep would otherwise all
// re-run the expensive query fan-out when an entry expires). compute gets a
// detached context (detachedContext): its answer is every waiting caller's, so
// the request that happened to start it must not cancel it.
func (c *responseCache) getOrCompute(ctx context.Context, key string, compute func(ctx context.Context) (any, error)) ([]byte, error) {
	if data, ok := c.get(key); ok {
		return data, nil
	}
	v, err, _ := c.group.Do(key, func() (any, error) {
		// Re-check: another caller may have populated the cache while we
		// waited for the flight slot.
		if data, ok := c.get(key); ok {
			return data, nil
		}
		sctx, cancel := detachedContext(ctx)
		defer cancel()
		val, err := compute(sctx)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(val)
		if err != nil {
			return nil, fmt.Errorf("marshaling response: %w", err)
		}
		// A partial answer (some upstream queries failed, or the work ran out of time) is
		// served but not kept.
		u, ok := val.(interface{ uncacheable() bool })
		if sctx.Err() == nil && (!ok || !u.uncacheable()) {
			c.set(key, data)
		}
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]byte), nil
}

// writeCached serves the response for key from the cache (with an X-Cache: HIT
// header), or computes, caches, and writes it. Concurrent misses for the same
// key are coalesced by getOrCompute, which runs compute on a context detached
// from ctx's cancellation. errMsg is written on compute failure.
func (a *App) writeCached(ctx context.Context, w http.ResponseWriter, key, errMsg string, compute func(ctx context.Context) (any, error)) {
	if cached, ok := a.respCache.get(key); ok {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Cache", "HIT")
		_, _ = w.Write(cached)
		return
	}
	data, err := a.respCache.getOrCompute(ctx, key, compute)
	if err != nil {
		http.Error(w, errMsg, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}
