package plugin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The newest list's two searches run at once: each search the fake answers waits until the
// other has arrived, so run one after the other they would time out instead.
func TestRecentTracesSearchesAtOnce(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	reqs := fakeRequests(60, to)

	var mu sync.Mutex
	arrived := 0
	both := make(chan struct{})
	var waited []bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		arrived++
		if arrived == 2 {
			close(both)
		}
		mu.Unlock()
		met := true
		select {
		case <-both:
		case <-time.After(2 * time.Second):
			met = false
		}
		mu.Lock()
		waited = append(waited, met)
		mu.Unlock()
		limit, _ := strconv.Atoi(q.Get("limit"))
		_, _ = fmt.Fprint(w, fakeSearchJSON(reqs, q.Get("q"), limit))
	}))
	t.Cleanup(srv.Close)
	api := &tempoAPI{base: srv.URL, client: srv.Client()}

	rows, err := recentEndpointTraces(context.Background(), api, slowSel, slowSel.ep, to.Add(-time.Hour), to)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(waited) != "[true true]" {
		t.Errorf("each search saw the other start: %v, want [true true]", waited)
	}
	// The rows are still the newest, with the calls the second search found.
	if len(rows) != endpointTraceRows {
		t.Fatalf("%d rows", len(rows))
	}
	for i, r := range rows {
		if i > 0 && r.StartMs > rows[i-1].StartMs {
			t.Errorf("row %d is newer than the one above it", i)
		}
		n, _ := strconv.ParseInt(r.TraceID, 16, 64)
		if want := map[bool]int{true: 1, false: 0}[(n-1)%3 == 0]; r.Calls != want {
			t.Errorf("row %s: %d calls, want %d", r.TraceID, r.Calls, want)
		}
	}
}

// A failed calls search leaves the rows without a breakdown; a failed request search fails
// the list.
func TestRecentTracesSearchFailures(t *testing.T) {
	to := time.Unix(1_700_000_000, 0)
	reqs := fakeRequests(30, to)
	var failCalls atomic.Bool
	failCalls.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if strings.Contains(q.Get("q"), "&>>") == failCalls.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		_, _ = fmt.Fprint(w, fakeSearchJSON(reqs, q.Get("q"), limit))
	}))
	t.Cleanup(srv.Close)
	api := &tempoAPI{base: srv.URL, client: srv.Client()}

	rows, err := recentEndpointTraces(context.Background(), api, slowSel, slowSel.ep, to.Add(-time.Hour), to)
	if err != nil || len(rows) != endpointTraceRows {
		t.Fatalf("calls search failed: %d rows, %v", len(rows), err)
	}
	for _, r := range rows {
		if r.Calls != 0 {
			t.Errorf("row %s has %d calls without the calls search", r.TraceID, r.Calls)
		}
	}

	failCalls.Store(false)
	if rows, err := recentEndpointTraces(context.Background(), api, slowSel, slowSel.ep, to.Add(-time.Hour), to); err == nil {
		t.Errorf("request search failed: %d rows and no error", len(rows))
	}
}
