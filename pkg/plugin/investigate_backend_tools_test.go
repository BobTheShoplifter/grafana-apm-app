package plugin

import (
	"strings"
	"testing"
	"time"
)

func TestBackendToolsRegistered(t *testing.T) {
	tools := investigationTools()
	for _, name := range []string{"database_queries", "error_groups"} {
		tool, ok := tools[name]
		if !ok || tool.run == nil || tool.description == "" {
			t.Errorf("tool %s missing or incomplete", name)
		}
	}
}

func TestFormatTopQueries(t *testing.T) {
	start, end := time.Unix(0, 0), time.Unix(3600, 0)
	r := TopQueriesResponse{
		Mode: "traceql", Spans: 1200, TotalTimeMs: 9000, Statements: 3,
		Queries: []TopQuery{
			{Statement: "SELECT * FROM orders WHERE id = ?", DBSystem: "postgresql", Count: 1000, Errors: 5, TotalTimeMs: 6000, AvgTimeMs: 6, P95Ms: 20, TimeShare: 0.667, TraceQL: `{x}`},
			{Statement: "GET", DBSystem: "redis", Count: 150, TotalTimeMs: 2000, AvgTimeMs: 13, P95Ms: 30, TimeShare: 0.222},
			{Statement: "", DBSystem: "mysql", Count: 50, TotalTimeMs: 1000, AvgTimeMs: 20, P95Ms: 40, TimeShare: 0.111},
		},
	}
	out := formatTopQueries("api", r, 2, start, end)
	for _, want := range []string{
		"1200 calls", "3 distinct statements",
		"1. [postgresql] SELECT * FROM orders WHERE id = ?", "1000 calls, 5 errors (0.50%), total 6.00s (66.7% of database time), avg 6.0ms, p95 20.0ms",
		"spans: {x}", "2. [redis] GET", "… 1 more",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if !strings.Contains(formatTopQueries("api", TopQueriesResponse{Mode: "traceql", Incomplete: []string{"query p95"}}, 0, start, end), "INCOMPLETE") {
		t.Error("a partial answer must say so")
	}
	if !strings.Contains(formatTopQueries("api", TopQueriesResponse{Mode: "unavailable", Note: "down"}, 0, start, end), "no trace metrics") {
		t.Error("unavailable must say so")
	}
}

func TestFormatErrorGroups(t *testing.T) {
	start, end := time.Unix(0, 0), time.Unix(3600, 0)
	r := ErrorTrackingResponse{
		Mode: "traceql", Errors: 40, LookbackFrom: 1000,
		Deploy: &ErrorDeploy{Version: "v2", At: 1_800_000, Previous: "v1"},
		Groups: []ErrorTrackingGroup{
			{Kind: "exception", Type: "OrderNotFoundError", Message: "No order <num>", Where: "OrderService.get", Count: 30,
				FirstSeen: 1_900_000, LastSeen: 3_000_000, New: true, Versions: []string{"v2"},
				Frames:    []string{"OrderService.get (/app/order.service.js)", "OrderController.get (/app/order.controller.js)"},
				Endpoints: []string{"GET /orders/:id"}, StatusCode: "404", TraceID: "abc"},
			{Kind: "status", Type: "HTTP 503", SpanKind: "client", Where: "POST", Peer: "pay.example.com", Count: 10,
				FirstSeen: 1000, FirstSeenBeyond: true, LastSeen: 2_000_000},
		},
	}
	out := formatErrorGroups("api", r, start, end)
	for _, want := range []string{
		"40 errors in 2 groups", "Latest version v2 started serving at 1970-01-01T00:30:00Z (previous v1)",
		`NEW since v2: OrderNotFoundError recorded on "OrderService.get", message "No order <num>": 30 times`,
		"frames OrderService.get (/app/order.service.js) < OrderController.get", "in GET /orders/:id (HTTP 404)", "trace abc",
		`failed client span "POST" (HTTP 503) to pay.example.com`, "or earlier",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	r.Deploy = &ErrorDeploy{Version: "v2"}
	if !strings.Contains(formatErrorGroups("api", r, start, end), "no group is marked new") {
		t.Error("a deploy before the lookback must say why nothing is new")
	}
}
