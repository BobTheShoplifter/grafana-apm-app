package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func TestHandleEndpointsUsesSelectedRange(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	promSrv, captured := queryCapturingPromServer(t, map[string][]queries.PromResult{
		`span_kind="SPAN_KIND_SERVER"`: {
			{
				Metric: map[string]string{"span_name": "GET /api/testusers/managed/{id}"},
				Value:  queries.NewPromValue(float64(now.Unix()), "0.01"),
			},
		},
	})
	defer promSrv.Close()

	app := newTestApp(t, promSrv.URL, defaultCaps())
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf(
		"/services/traktor/ida/endpoints?from=%d&to=%d&environment=prod",
		now.Add(-time.Hour).Unix(), now.Unix(),
	), nil)
	req.SetPathValue("namespace", "traktor")
	req.SetPathValue("service", "ida")
	w := httptest.NewRecorder()
	app.handleEndpoints(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var groups queries.EndpointGroups
	if err := json.Unmarshal(w.Body.Bytes(), &groups); err != nil {
		t.Fatal(err)
	}
	if len(groups.HTTP) != 1 || groups.HTTP[0].HTTPRoute != "/api/testusers/managed/{id}" {
		t.Fatalf("expected historical HTTP endpoint, got %+v", groups.HTTP)
	}

	found := false
	for _, query := range *captured {
		if strings.Contains(query, `span_kind="SPAN_KIND_SERVER"`) &&
			strings.Contains(query, `service_name="ida"`) &&
			strings.Contains(query, `service_namespace="traktor"`) &&
			strings.Contains(query, `k8s_cluster_name="prod"`) &&
			strings.Contains(query, "rate(traces_spanmetrics_calls_total") &&
			strings.Contains(query, "[1h]") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected endpoint rate query spanning selected hour; queries: %v", *captured)
	}
}

// The inbound endpoints say which are gRPC methods (their spans carry the gRPC service, the gRPC
// group's rule) and which HTTP routes, so a gRPC service's methods do not read as HTTP. The gRPC
// group holds the methods the service calls, not the ones it serves.
func TestHandleEndpointsTellsGRPCFromHTTP(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	value := queries.NewPromValue(float64(now.Unix()), "0.5")
	result := func(kv ...string) queries.PromResult {
		return queries.PromResult{Metric: fakeLabels(kv...), Value: value}
	}
	// First match wins: the gRPC marker query is a server query too.
	rules := []struct {
		match   string
		results []queries.PromResult
	}{
		{`span_kind="SPAN_KIND_SERVER", rpc_service!=""`, []queries.PromResult{result("span_name", "grpc.shop.PaymentService/Charge")}},
		{`span_kind="SPAN_KIND_SERVER"`, []queries.PromResult{
			result("span_name", "grpc.shop.PaymentService/Charge"),
			result("span_name", "GET /health"),
			result("span_name", "ingress"),
		}},
		{`rpc_service!="", span_kind="SPAN_KIND_CLIENT"`, []queries.PromResult{result("rpc_service", "flagd.Service", "rpc_method", "Resolve")}},
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.FormValue("query")
		mu.Lock()
		seen = append(seen, query)
		mu.Unlock()
		results := []queries.PromResult{}
		for _, rule := range rules {
			if strings.Contains(query, rule.match) {
				results = rule.results
				break
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: results}})
	}))
	defer srv.Close()

	app := newTestApp(t, srv.URL, defaultCaps())
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/services/shop/payment/endpoints?from=%d&to=%d", now.Add(-time.Hour).Unix(), now.Unix()), nil)
	req.SetPathValue("namespace", "shop")
	req.SetPathValue("service", "payment")
	w := httptest.NewRecorder()
	app.handleEndpoints(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var groups queries.EndpointGroups
	if err := json.Unmarshal(w.Body.Bytes(), &groups); err != nil {
		t.Fatal(err)
	}
	protocols := map[string]string{}
	for _, ep := range groups.HTTP {
		protocols[ep.SpanName] = ep.Protocol
	}
	want := map[string]string{"grpc.shop.PaymentService/Charge": "grpc", "GET /health": "http", "ingress": ""}
	if len(protocols) != len(want) {
		t.Fatalf("inbound endpoints = %+v", groups.HTTP)
	}
	for name, p := range want {
		if got, ok := protocols[name]; !ok || got != p {
			t.Errorf("%s: protocol %q, want %q", name, got, p)
		}
	}
	if len(groups.GRPC) != 1 || groups.GRPC[0].SpanName != "flagd.Service/Resolve" {
		t.Errorf("gRPC calls = %+v", groups.GRPC)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, q := range seen {
		if strings.Contains(q, `rpc_service!=""`) && !strings.Contains(q, "SPAN_KIND_SERVER") && !strings.Contains(q, "SPAN_KIND_CLIENT") {
			t.Errorf("gRPC query not limited to client spans: %s", q)
		}
	}
}

func TestHandleEndpointsCacheKeyIncludesQueryWindow(t *testing.T) {
	promSrv := mockPromServer(t, nil)
	defer promSrv.Close()
	app := newTestApp(t, promSrv.URL, defaultCaps())

	base := time.Now().Add(-time.Hour).Unix() / 30 * 30
	request := func(from, to int64) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf(
			"/services/traktor/ida/endpoints?from=%d&to=%d", from, to,
		), nil)
		req.SetPathValue("namespace", "traktor")
		req.SetPathValue("service", "ida")
		w := httptest.NewRecorder()
		app.handleEndpoints(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		return w
	}

	// Both timestamp pairs round to the same 30-second cache buckets, but
	// their PromQL lookbacks round to 30m and 31m respectively.
	if got := request(base+29, base+1830).Header().Get("X-Cache"); got == "HIT" {
		t.Fatal("first 30m request should miss the cache")
	}
	if got := request(base+29, base+1830).Header().Get("X-Cache"); got != "HIT" {
		t.Fatal("repeated 30m request should hit the cache")
	}
	if got := request(base, base+1859).Header().Get("X-Cache"); got == "HIT" {
		t.Fatal("31m request should not reuse the 30m response")
	}
	if got := request(base, base+1859).Header().Get("X-Cache"); got != "HIT" {
		t.Fatal("repeated 31m request should hit the cache")
	}
}

func TestParseHTTPSpanName(t *testing.T) {
	tests := []struct {
		input      string
		wantMethod string
		wantRoute  string
	}{
		{"GET /api/users", "GET", "/api/users"},
		{"POST /login", "POST", "/login"},
		{"DELETE /api/items/123", "DELETE", "/api/items/123"},
		{"GET", "GET", ""},
		{"/api/users", "", "/api/users"},
		{"myCustomSpan", "", "myCustomSpan"},
		{"PATCH /items/{id}", "PATCH", "/items/{id}"},
		{"OPTIONS /", "OPTIONS", "/"},
		{"INVALID_LONG_TOKEN /path", "", "INVALID_LONG_TOKEN /path"},
		{"", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			method, route := parseHTTPSpanName(tc.input)
			if method != tc.wantMethod {
				t.Errorf("parseHTTPSpanName(%q) method = %q, want %q", tc.input, method, tc.wantMethod)
			}
			if route != tc.wantRoute {
				t.Errorf("parseHTTPSpanName(%q) route = %q, want %q", tc.input, route, tc.wantRoute)
			}
		})
	}
}

func TestFilterNoisyEndpoints(t *testing.T) {
	makeEps := func(spanNames ...string) []queries.EndpointSummary {
		var eps []queries.EndpointSummary
		for _, name := range spanNames {
			method, route := parseHTTPSpanName(name)
			eps = append(eps, queries.EndpointSummary{
				SpanName:   name,
				HTTPMethod: method,
				HTTPRoute:  route,
			})
		}
		return eps
	}

	names := func(eps []queries.EndpointSummary) []string {
		var out []string
		for _, ep := range eps {
			out = append(out, ep.SpanName)
		}
		return out
	}

	tests := []struct {
		name     string
		input    []string
		expected []string
	}{
		{
			name:     "keeps normal API routes",
			input:    []string{"GET /api/users", "POST /login", "GET /health"},
			expected: []string{"GET /api/users", "POST /login", "GET /health"},
		},
		{
			name:     "filters _next at root",
			input:    []string{"GET /_next/data/abc/page.json", "GET /api/real"},
			expected: []string{"GET /api/real"},
		},
		{
			name:     "filters _next nested under base path",
			input:    []string{"GET /syk/sykepengesoknad/_next/data/abc123/page.json", "GET /api/real"},
			expected: []string{"GET /api/real"},
		},
		{
			name:     "filters static file extensions",
			input:    []string{"GET /bundle.js", "GET /style.css", "GET /logo.png", "GET /api/data"},
			expected: []string{"GET /api/data"},
		},
		{
			name:     "filters exact noisy paths",
			input:    []string{"GET /manifest.json", "GET /robots.txt", "GET /favicon.ico", "GET /api/ok"},
			expected: []string{"GET /api/ok"},
		},
		{
			name:     "filters static directories",
			input:    []string{"GET /static/js/main.js", "GET /assets/logo.svg", "GET /api/items"},
			expected: []string{"GET /api/items"},
		},
		{
			name:     "filters webpack and vite dev routes",
			input:    []string{"GET /__webpack_hmr", "GET /@vite/client", "GET /api/ok"},
			expected: []string{"GET /api/ok"},
		},
		{
			name:     "empty input",
			input:    []string{},
			expected: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := filterNoisyEndpoints(makeEps(tc.input...))
			got := names(result)

			if len(got) != len(tc.expected) {
				t.Fatalf("got %d endpoints %v, want %d %v", len(got), got, len(tc.expected), tc.expected)
			}
			for i, want := range tc.expected {
				if got[i] != want {
					t.Errorf("[%d] = %q, want %q", i, got[i], want)
				}
			}
		})
	}
}

func TestSafeFloat(t *testing.T) {
	tests := []struct {
		name     string
		input    float64
		expected float64
	}{
		{"normal value", 42.5, 42.5},
		{"zero", 0, 0},
		{"negative", -1.5, -1.5},
		{"NaN", math.NaN(), 0},
		{"positive infinity", math.Inf(1), 0},
		{"negative infinity", math.Inf(-1), 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := safeFloat(tc.input)
			if got != tc.expected {
				t.Errorf("safeFloat(%v) = %v, want %v", tc.input, got, tc.expected)
			}
		})
	}
}

// A group is named in Incomplete only when something on screen is unknown: its rows, when the
// rate query that defines them failed, or columns of the rows it has. An HTTP-only service
// whose gRPC p99 got a 429 (common: the Backend tab sends ~30 instant queries at once) has no
// gRPC calls, not unknown ones, and showed an empty gRPC section with "?".
func TestEndpointGroupsAreIncompleteOnlyWhenSomethingIsUnknown(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	const (
		grpcCalls = `rpc_service!="", span_kind="SPAN_KIND_CLIENT"`
		inbound   = `span_kind="SPAN_KIND_SERVER"`
	)
	isP99 := func(q string) bool { return strings.HasPrefix(q, "histogram_quantile(0.99") }
	isRate := func(q string) bool {
		return strings.HasPrefix(q, "sum by") && !strings.Contains(q, "STATUS_CODE_ERROR")
	}
	cases := []struct {
		name string
		fail func(q string) bool
		want string
	}{
		{"an empty group's p99 failed", func(q string) bool { return strings.Contains(q, grpcCalls) && isP99(q) }, ""},
		{"an empty group's rate failed", func(q string) bool { return strings.Contains(q, grpcCalls) && isRate(q) }, "grpc"},
		{"a group with rows lost its p99", func(q string) bool { return strings.Contains(q, inbound) && isP99(q) }, "http"},
		{"a group with rows lost its gRPC marker", func(q string) bool {
			return strings.Contains(q, inbound+`, rpc_service!=""`)
		}, "http"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// One inbound HTTP endpoint; every other group, and the gRPC marker, has no rows.
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.FormValue("query")
				if tc.fail(q) {
					http.Error(w, `{"status":"error","error":"too many outstanding requests"}`, http.StatusTooManyRequests)
					return
				}
				results := []queries.PromResult{}
				if strings.Contains(q, inbound) && !strings.Contains(q, `rpc_service!=""`) {
					results = append(results, queries.PromResult{Metric: fakeLabels("span_name", "GET /a"), Value: queries.NewPromValue(float64(now.Unix()), "0.5")})
				}
				_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: results}})
			}))
			defer srv.Close()

			app := newTestApp(t, srv.URL, defaultCaps())
			req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/services/shop/checkout/endpoints?from=%d&to=%d", now.Add(-time.Hour).Unix(), now.Unix()), nil)
			req.SetPathValue("namespace", "shop")
			req.SetPathValue("service", "checkout")
			w := httptest.NewRecorder()
			app.handleEndpoints(w, req)
			var groups queries.EndpointGroups
			if err := json.Unmarshal(w.Body.Bytes(), &groups); err != nil {
				t.Fatal(err)
			}
			if len(groups.HTTP) != 1 || len(groups.GRPC) != 0 {
				t.Fatalf("http = %+v, grpc = %+v", groups.HTTP, groups.GRPC)
			}
			if got := strings.Join(groups.Incomplete, ","); got != tc.want {
				t.Errorf("incomplete = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEndpointGroupIncomplete(t *testing.T) {
	cases := []struct {
		failed []string
		rows   int
		want   bool
	}{
		{nil, 3, false},
		{[]string{"rate"}, 0, true},
		{[]string{"p50", "rate"}, 2, true},
		{[]string{"error", "p95", "p99"}, 0, false},
		{[]string{"grpc"}, 0, false},
		{[]string{"p99"}, 1, true},
		{[]string{"grpc"}, 4, true},
	}
	for _, tc := range cases {
		if got := endpointGroupIncomplete(tc.failed, tc.rows); got != tc.want {
			t.Errorf("endpointGroupIncomplete(%v, %d) = %v, want %v", tc.failed, tc.rows, got, tc.want)
		}
	}
}
