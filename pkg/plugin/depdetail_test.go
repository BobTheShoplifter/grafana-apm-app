package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// A dependency's page reads the window, not the five minutes before its end, and its header
// p95 is the dependency's own over every caller, not the slowest caller's.
func TestDependencyDetailReadsTheWindow(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		mu.Lock()
		seen = append(seen, q)
		mu.Unlock()
		res := []queries.PromResult{}
		val := func(v string, kv ...string) queries.PromResult {
			return queries.PromResult{Metric: labelsOf(kv...), Value: queries.NewPromValue(float64(time.Now().Unix()), v)}
		}
		switch {
		case strings.Contains(q, "sum by (le) (rate(traces_service_graph_request_server_seconds_bucket"):
			res = append(res, val("0.1"))
		case strings.Contains(q, "sum by (client, le)"):
			res = append(res, val("0.4", "client", "checkout"), val("0.05", "client", "billing"))
		case strings.Contains(q, "traces_service_graph_request_total"):
			res = append(res, val("1", "client", "checkout", "server", "orders-db"), val("9", "client", "billing", "server", "orders-db"))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: res}})
	}))
	defer srv.Close()
	app := newTestApp(t, srv.URL, defaultCaps())
	from := time.Now().Add(-3 * time.Hour)
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/dependencies/orders-db?from=%d&to=%d", from.Unix(), from.Add(3*time.Hour).Unix()), nil)
	req.SetPathValue("name", "orders-db")
	w := httptest.NewRecorder()
	app.handleDependencyDetail(w, req)
	var resp DependencyDetailResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if resp.Dependency.P95Duration != 100 || resp.Dependency.Rate != 10 {
		t.Errorf("header: p95 %vms (want the dependency's own 100), rate %v", resp.Dependency.P95Duration, resp.Dependency.Rate)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("no queries")
	}
	for _, q := range seen {
		if strings.Contains(q, "[5m]") || !strings.Contains(q, "[3h]") {
			t.Errorf("query not over the 3h window: %s", q)
		}
	}
}

// A dependency list whose error query failed reads 0% errors: it is marked incomplete and is
// not kept in the response cache.
func TestDependenciesFailedQueryIsNotCached(t *testing.T) {
	var mu sync.Mutex
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		if strings.Contains(q, "request_failed_total") {
			mu.Lock()
			asked++
			mu.Unlock()
			http.Error(w, "too many outstanding requests", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer srv.Close()
	app := newTestApp(t, srv.URL, defaultCaps())
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		app.handleGlobalDependencies(w, httptest.NewRequest(http.MethodGet, "/dependencies?from=1767607200&to=1767610800", nil))
		var resp DependenciesResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Header().Get("X-Cache") == "HIT" {
			t.Fatalf("request %d: %s (cache %q)", i, w.Body.String(), w.Header().Get("X-Cache"))
		}
		if strings.Join(resp.Incomplete, ",") != "error" {
			t.Errorf("request %d: incomplete %v", i, resp.Incomplete)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if asked < 2 {
		t.Errorf("the failed answer was served from the cache (error query asked %d times)", asked)
	}
}
