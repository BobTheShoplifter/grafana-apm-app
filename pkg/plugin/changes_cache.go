package plugin

import (
	"context"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// The change flags read the same settled past on every page load: the hours of error spans
// before the window (to tell a new error type) and the minute a version first served (to pin
// a deploy). Both are kept here, so a load reads only what can still change. Nothing is
// approximated: a kept answer is the answer Tempo gave for traces old enough not to change.

const (
	// changeSettled: traces older than this no longer change (late spans and block flushes
	// land well within it), so an answer about them may be kept.
	changeSettled = 30 * time.Minute
	// errorHistoryKeep is how long the error types before a window are kept: they are read
	// in whole hours, so a page reloaded within the hour reads the same history.
	errorHistoryKeep = 70 * time.Minute
	// deployTimeKeep is how long a version's refined deploy minute is kept.
	deployTimeKeep = 6 * time.Hour
	changeMemoSize = 512
)

// changeMemo keeps answers for a while and shares an answer being fetched with every caller
// asking for it meanwhile. A failed fetch is not kept. The fetch runs detached from the request
// that started it (detachedContext), so its cancellation reaches no other caller.
type changeMemo[T any] struct {
	mu      sync.Mutex
	entries map[string]*changeMemoEntry[T]
}

type changeMemoEntry[T any] struct {
	done    chan struct{}
	val     T
	err     error
	expires time.Time
}

func newChangeMemo[T any]() *changeMemo[T] {
	return &changeMemo[T]{entries: map[string]*changeMemoEntry[T]{}}
}

// do returns key's kept answer, or runs fetch and keeps its answer for ttl.
func (m *changeMemo[T]) do(ctx context.Context, key string, ttl time.Duration, fetch func(ctx context.Context) (T, error)) (T, error) {
	now := time.Now()
	m.mu.Lock()
	if e, ok := m.entries[key]; ok && now.Before(e.expires) {
		m.mu.Unlock()
		select {
		case <-e.done:
			return e.val, e.err
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
	if len(m.entries) >= changeMemoSize {
		for k, e := range m.entries {
			if !now.Before(e.expires) {
				delete(m.entries, k)
			}
		}
	}
	e := &changeMemoEntry[T]{done: make(chan struct{}), expires: now.Add(ttl)}
	if len(m.entries) < changeMemoSize {
		m.entries[key] = e
	}
	m.mu.Unlock()
	fctx, cancel := detachedContext(ctx)
	e.val, e.err = fetch(fctx)
	cancel()
	close(e.done)
	if e.err != nil {
		m.mu.Lock()
		if m.entries[key] == e {
			delete(m.entries, key)
		}
		m.mu.Unlock()
	}
	return e.val, e.err
}

// get returns key's kept and finished answer, if any.
func (m *changeMemo[T]) get(key string) (T, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	var zero T
	if !ok || !time.Now().Before(e.expires) {
		return zero, false
	}
	select {
	case <-e.done:
		return e.val, e.err == nil
	default:
		return zero, false
	}
}

// set keeps val under key for ttl.
func (m *changeMemo[T]) set(key string, val T, ttl time.Duration) {
	e := &changeMemoEntry[T]{done: make(chan struct{}), val: val, expires: time.Now().Add(ttl)}
	close(e.done)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.entries[key]; ok || len(m.entries) < changeMemoSize {
		m.entries[key] = e
	}
}

var (
	errorHistoryAnswers = newChangeMemo[[]tmSeries]()
	deployTimeAnswers   = newChangeMemo[time.Time]()
)

// tempoMemoKey names the Tempo datasource and org an answer belongs to.
func tempoMemoKey(api *tempoAPI, parts ...string) string {
	org := ""
	if api.headers != nil {
		org = api.headers.Get("X-Grafana-Org-Id")
	}
	return api.base + "|" + org + "|" + strings.Join(parts, "|")
}

// errorTypesSplit is where the error-type scan over [from, to] in buckets of step is cut: the
// whole hours before split are settled and kept (read from histFrom, the hour at or before
// from), the rest is read on every load. ok is false when the scan cannot be cut without
// changing its buckets: a step that does not divide an hour, or no settled whole hour.
func errorTypesSplit(from, to time.Time, step time.Duration, now time.Time) (histFrom, split time.Time, ok bool) {
	if step <= 0 || time.Hour%step != 0 {
		return time.Time{}, time.Time{}, false
	}
	split = to.Truncate(time.Hour)
	if settled := now.Add(-changeSettled); split.After(settled) {
		split = settled.Truncate(time.Hour)
	}
	histFrom = from.Truncate(time.Hour)
	if !split.After(histFrom) || !split.After(from) {
		return time.Time{}, time.Time{}, false
	}
	return histFrom, split, true
}

// mergeTMSeries joins series by label set, each part's points kept within [fromMs, toMs).
// Pure.
func mergeTMSeries(parts ...tmPart) []tmSeries {
	index := map[string]int{}
	var out []tmSeries
	for _, p := range parts {
		for _, s := range p.series {
			k := labelsKey(s.Labels)
			i, ok := index[k]
			if !ok {
				i = len(out)
				index[k] = i
				out = append(out, tmSeries{Labels: s.Labels})
			}
			for _, pt := range s.Points {
				if pt.TimeMs >= p.fromMs && pt.TimeMs < p.toMs {
					out[i].Points = append(out[i].Points, pt)
				}
			}
		}
	}
	for i := range out {
		pts := out[i].Points
		sort.Slice(pts, func(a, b int) bool { return pts[a].TimeMs < pts[b].TimeMs })
	}
	return out
}

// tmPart is one query's series and the bucket starts it answers for, [fromMs, toMs).
type tmPart struct {
	series       []tmSeries
	fromMs, toMs int64
}

// errorTypesRange is the error-type scan over [from, to] in buckets of step. Tempo puts its
// buckets on multiples of the step, so the scan cut at a whole hour (errorTypesSplit) returns
// the same buckets: the settled hours before the cut are kept (errorHistoryAnswers), and only
// the rest is read again. The first bucket starts where an uncut scan's does (the step at or
// before from), so the kept hours read before it are dropped. The recent part is kept whole:
// Tempo rounds its end up to the step and stamps a bucket at its end, so the bucket holding
// the window's last partial step is stamped after to.
func errorTypesRange(ctx context.Context, api *tempoAPI, query string, from, to time.Time, step time.Duration) ([]tmSeries, error) {
	histFrom, split, ok := errorTypesSplit(from, to, step, time.Now())
	if !ok {
		return api.metricsRange(ctx, query, from, to, step)
	}
	key := tempoMemoKey(api, "errtypes", query, histFrom.Format(time.RFC3339), split.Format(time.RFC3339), step.String())
	var hist, recent []tmSeries
	var histErr, recentErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		hist, histErr = errorHistoryAnswers.do(ctx, key, errorHistoryKeep, func(ctx context.Context) ([]tmSeries, error) {
			return api.metricsRange(ctx, query, histFrom, split, step)
		})
	}()
	go func() {
		defer wg.Done()
		recent, recentErr = api.metricsRange(ctx, query, split, to, step)
	}()
	wg.Wait()
	if histErr != nil {
		return nil, histErr
	}
	if recentErr != nil {
		return nil, recentErr
	}
	first := from.Truncate(step).UnixMilli()
	return mergeTMSeries(
		tmPart{series: hist, fromMs: first, toMs: split.UnixMilli()},
		tmPart{series: recent, fromMs: split.UnixMilli(), toMs: math.MaxInt64},
	), nil
}

// cachedDeployTime is findDeployMinute, keeping each version's answer once the minutes it
// searched have settled: a version's first minute never changes. A kept minute is used when it
// falls in the search window of a later call (the coarse bucket around the same deploy).
func cachedDeployTime(ctx context.Context, api *tempoAPI, sel endpointSelectors, version string, at time.Time, step time.Duration) time.Time {
	key := tempoMemoKey(api, "deploytime", sel.ep, version)
	if t, ok := deployTimeAnswers.get(key); ok && !t.Before(at.Add(-step)) && !t.After(at.Add(step)) {
		return t
	}
	t, found := findDeployMinute(ctx, api, sel, version, at, step)
	if found && at.Add(step).Before(time.Now().Add(-changeSettled)) {
		deployTimeAnswers.set(key, t, deployTimeKeep)
	}
	return t
}
