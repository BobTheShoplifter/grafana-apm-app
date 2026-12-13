package plugin

import (
	"context"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestErrorTypesSplit(t *testing.T) {
	now := time.Date(2026, 12, 9, 23, 3, 27, 0, time.UTC)
	step := 2 * time.Minute
	// A 3h window and the 6h before it: the settled whole hours are kept, the last half hour
	// and the hour it is in are read again.
	from, to := now.Add(-9*time.Hour), now
	histFrom, split, ok := errorTypesSplit(from, to, step, now)
	if !ok || !histFrom.Equal(time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)) || !split.Equal(time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC)) {
		t.Fatalf("3h+6h: got %v %v %v", histFrom, split, ok)
	}
	// Within the settle time of now: the cut moves back to the last settled hour.
	_, split, ok = errorTypesSplit(from, time.Date(2026, 12, 9, 22, 50, 0, 0, time.UTC), step, time.Date(2026, 12, 9, 22, 51, 0, 0, time.UTC))
	if !ok || !split.Equal(time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC)) {
		t.Fatalf("settle cap: got %v %v", split, ok)
	}
	// A step that does not divide an hour would move the buckets: no cut.
	if _, _, ok := errorTypesSplit(from, to, 7*time.Minute, now); ok {
		t.Fatal("7m step was cut")
	}
	// Nothing settled before the window's own hour: no cut.
	if _, _, ok := errorTypesSplit(now.Add(-20*time.Minute), now, time.Minute, now); ok {
		t.Fatal("a 20-minute scan was cut")
	}
}

// The cut scan returns exactly the buckets an uncut scan returns, and a second scan within
// the hour reads only the part after the cut.
func TestErrorTypesRangeMatchesOneScan(t *testing.T) {
	now := time.Now()
	// Fixed offsets from an hour boundary, so a minute later stays in the same hours.
	to := now.Truncate(time.Hour).Add(-2*time.Hour + 25*time.Minute + 13*time.Second)
	from := to.Add(-9*time.Hour - 17*time.Second)
	step := 2 * time.Minute
	// Errors of two types: "A" all along, "B" from 4 hours ago on. Tempo puts buckets on
	// multiples of the step and counts the spans in [start, end).
	count := func(typ string, bucket time.Time) float64 {
		if typ == "B" && bucket.Before(now.Add(-4*time.Hour)) {
			return 0
		}
		return float64(bucket.Unix()/120%7 + 1)
	}
	var calls atomic.Int32
	api, seen := fakeTempo(t, func(q string, start, end time.Time, st time.Duration) []tmSeries {
		calls.Add(1)
		var out []tmSeries
		for _, typ := range []string{"A", "B"} {
			s := tmSeries{Labels: map[string]string{"event.exception.type": typ}}
			for b := start.Truncate(st); b.Before(end); b = b.Add(st) {
				if v := count(typ, b); v > 0 {
					s.Points = append(s.Points, tmPoint{TimeMs: b.UnixMilli(), Value: v})
				}
			}
			out = append(out, s)
		}
		return out
	})
	q := `{status=error} | count_over_time() by (event.exception.type)`
	want, err := api.metricsRange(context.Background(), q, from, to, step)
	if err != nil {
		t.Fatal(err)
	}
	got, err := errorTypesRange(context.Background(), api, q, from, to, step)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cut scan differs from one scan:\n got %v\nwant %v", got, want)
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("first cut scan: %d queries, want 3 (one scan for the comparison, history and recent)", n)
	}
	if _, err := errorTypesRange(context.Background(), api, q, from.Add(time.Minute), to.Add(time.Minute), step); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 4 {
		t.Fatalf("second scan within the hour: %d queries in all, want 4 (the history is kept)", n)
	}
	if !strings.Contains((*seen)[len(*seen)-1], "status=error") {
		t.Fatalf("unexpected last query %q", (*seen)[len(*seen)-1])
	}
}

// Tempo rounds a query's end up to the step and stamps each bucket at its end, the sample at T
// counting (T-step, T]: the window's last partial step is the bucket stamped after to. The cut
// scan keeps it, as one scan does, so an error type thrown only in the last minutes is seen.
func TestErrorTypesRangeKeepsTheLastPartialBucket(t *testing.T) {
	now := time.Now()
	to := now.Truncate(time.Hour).Add(-2*time.Hour + 25*time.Minute + 13*time.Second)
	from := to.Add(-9 * time.Hour)
	step := 2 * time.Minute
	lastStamp := to.Truncate(step).Add(step)
	api, _ := fakeTempo(t, func(_ string, start, end time.Time, st time.Duration) []tmSeries {
		last := end.Truncate(st)
		if last.Before(end) {
			last = last.Add(st)
		}
		a := tmSeries{Labels: map[string]string{"event.exception.type": "A"}}
		b := tmSeries{Labels: map[string]string{"event.exception.type": "B"}}
		for ts := start.Truncate(st); !ts.After(last); ts = ts.Add(st) {
			a.Points = append(a.Points, tmPoint{TimeMs: ts.UnixMilli(), Value: 1})
			if ts.Equal(lastStamp) {
				b.Points = append(b.Points, tmPoint{TimeMs: ts.UnixMilli(), Value: changeNewErrorMinCount})
			}
		}
		return []tmSeries{a, b}
	})
	q := `{status=error} | count_over_time() by (event.exception.type)`
	want, err := api.metricsRange(context.Background(), q, from, to, step)
	if err != nil {
		t.Fatal(err)
	}
	got, err := errorTypesRange(context.Background(), api, q, from, to, step)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cut scan differs from one scan:\n got %v\nwant %v", got, want)
	}
	if types := newErrorTypes(got, to.Add(-time.Hour)); len(types) != 1 || types[0].Type != "B" {
		t.Errorf("new error types = %+v, want B from the last minutes", types)
	}
}

func TestCachedDeployTimeKeepsSettledAnswers(t *testing.T) {
	// Off the coarse step's boundary, whatever the clock says (a deploy on it is below).
	deploy := time.Now().Add(-5 * time.Hour).Truncate(time.Hour).Add(7 * time.Minute)
	var calls atomic.Int32
	api, _ := fakeTempo(t, func(q string, start, end time.Time, step time.Duration) []tmSeries {
		calls.Add(1)
		var s tmSeries
		for b := start.Truncate(step); b.Before(end); b = b.Add(step) {
			if !b.Before(deploy) {
				s.Points = append(s.Points, tmPoint{TimeMs: b.UnixMilli(), Value: 3})
			}
		}
		return []tmSeries{s}
	})
	sel := endpointSelectors{ep: `resource.service.name="svc"`}
	at := deploy.Truncate(30 * time.Minute)
	got := cachedDeployTime(context.Background(), api, sel, "v2", at, 30*time.Minute)
	if !got.Equal(deploy) {
		t.Fatalf("refined to %v, want %v", got, deploy)
	}
	// Another page's coarser bucket around the same deploy: the kept minute, no query.
	again := cachedDeployTime(context.Background(), api, sel, "v2", deploy.Truncate(time.Hour), time.Hour)
	if !again.Equal(deploy) || calls.Load() != 1 {
		t.Fatalf("second call: %v after %d queries, want %v after 1", again, calls.Load(), deploy)
	}
	// A deploy exactly on the coarse bucket's start is found and kept too.
	onBoundary := time.Now().Add(-8 * time.Hour).Truncate(time.Hour)
	deploy = onBoundary
	if got := cachedDeployTime(context.Background(), api, sel, "v4", onBoundary, 30*time.Minute); !got.Equal(onBoundary) {
		t.Fatalf("deploy on the boundary refined to %v, want %v", got, onBoundary)
	}
	cachedDeployTime(context.Background(), api, sel, "v4", onBoundary, 30*time.Minute)
	if calls.Load() != 2 {
		t.Fatalf("deploy on the boundary: %d queries in all, want 2 (kept)", calls.Load())
	}
	// A recent deploy (its search window not settled) is not kept.
	recent := time.Now().Add(-10 * time.Minute).Truncate(time.Minute)
	deploy = recent
	cachedDeployTime(context.Background(), api, sel, "v3", recent.Truncate(time.Hour), time.Hour)
	cachedDeployTime(context.Background(), api, sel, "v3", recent.Truncate(time.Hour), time.Hour)
	if calls.Load() != 4 {
		t.Fatalf("recent deploy: %d queries in all, want 4 (not kept)", calls.Load())
	}
}

func TestAppendMissing(t *testing.T) {
	got := appendMissing([]string{"deploys"}, "requests", "latency", "requests", "deploys")
	if !reflect.DeepEqual(got, []string{"deploys", "requests", "latency"}) {
		t.Fatalf("got %v", got)
	}
}
