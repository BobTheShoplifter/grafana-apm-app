package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// statusPromServer answers every query with one series of value v, except those containing a
// key of failing, which get that HTTP status.
func statusPromServer(t *testing.T, v string, failing map[string]int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		for k, status := range failing {
			if strings.Contains(q, k) {
				http.Error(w, `{"status":"error","error":"too many outstanding requests"}`, status)
				return
			}
		}
		res := []queries.PromResult{{Metric: map[string]string{"span_name": "GET /x"}, Value: queries.NewPromValue(1, v)}}
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: res}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunInstantQueriesCheckedNamesTheFailedJobs(t *testing.T) {
	srv := statusPromServer(t, "1", map[string]int{"broken": http.StatusTooManyRequests})
	app := newTestApp(t, srv.URL, defaultCaps())
	res, failed := app.runInstantQueriesChecked(context.Background(), time.Now(), []QueryJob{
		{"ok", "sum(up)"}, {"b", "sum(broken)"}, {"a", "sum(broken_too)"},
	}, log.DefaultLogger)
	if len(res["ok"]) != 1 {
		t.Errorf("ok = %v", res["ok"])
	}
	if strings.Join(failed, ",") != "a,b" {
		t.Errorf("failed = %v, want [a b]", failed)
	}
}

// A 429 on the error query read as 0% errors and was cached for 30s.
func TestEndpointsWithAFailedQueryAreNotCached(t *testing.T) {
	srv := statusPromServer(t, "10", map[string]int{"STATUS_CODE_ERROR": http.StatusTooManyRequests})
	app := newTestApp(t, srv.URL, defaultCaps())
	to := time.Now()
	req := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/services/ns/svc/endpoints?from="+unixStr(to.Add(-time.Hour))+"&to="+unixStr(to), nil)
		r.SetPathValue("namespace", "ns")
		r.SetPathValue("service", "svc")
		return r
	}
	w := httptest.NewRecorder()
	app.handleEndpoints(w, req())
	var g queries.EndpointGroups
	if err := json.Unmarshal(w.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	if !containsString(g.Incomplete, "http") {
		t.Errorf("incomplete = %v, want the http group named", g.Incomplete)
	}
	w2 := httptest.NewRecorder()
	app.handleEndpoints(w2, req())
	if w2.Header().Get("X-Cache") == "HIT" {
		t.Error("an answer with a failed query was cached")
	}
}

func TestConnectedServicesWithAFailedQueryAreNotCached(t *testing.T) {
	srv := statusPromServer(t, "10", map[string]int{"request_failed_total": http.StatusTooManyRequests})
	app := newTestApp(t, srv.URL, defaultCaps())
	to := time.Now()
	req := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/services/ns/svc/connected?from="+unixStr(to.Add(-time.Hour))+"&to="+unixStr(to), nil)
		r.SetPathValue("namespace", "ns")
		r.SetPathValue("service", "svc")
		return r
	}
	w := httptest.NewRecorder()
	app.handleConnectedServices(w, req())
	var resp ConnectedServicesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if strings.Join(resp.Incomplete, ",") != "inErr,outErr" {
		t.Errorf("incomplete = %v, want [inErr outErr]", resp.Incomplete)
	}
	w2 := httptest.NewRecorder()
	app.handleConnectedServices(w2, req())
	if w2.Header().Get("X-Cache") == "HIT" {
		t.Error("an answer with a failed query was cached")
	}
}

func unixStr(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }
