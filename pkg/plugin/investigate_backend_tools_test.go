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

func TestFormatNPlusOne(t *testing.T) {
	r := NPlusOneResponse{
		Mode: "traceql", Requests: 1200, AffectedRequests: 40, Unattributed: 2, Threshold: 10, From: 0, To: 3_600_000,
		Patterns: []NPlusOnePattern{{
			Endpoint: "GET /v1/items", EndpointKind: "server", DBSystem: "redis", Statement: "GET",
			Requests: 40, EndpointRequests: 300, MedianRepeats: 15, MaxRepeats: 18, MedianTimeMs: 80, MedianShare: 0.6, TotalTimeMs: 3200,
			Where:       &NPlusOneWhere{Function: "ItemsService.list", Calls: "ItemsService.fetchOne", Iterations: 12, Repeats: 12, Of: 15},
			Examples:    []NPlusOneExample{{TraceID: "0000000000000000000000000000abcd"}},
			Remediation: "Use MGET.",
		}},
	}
	out := formatNPlusOne("api", r, 0)
	for _, want := range []string{
		"1200 requests", "40 requests ran one statement at least 10 times", "2 repeat groups ran outside any request",
		"1. GET /v1/items (server): [redis] GET, 15 times per request (median, max 18) in 40 of 300 requests",
		"(60% of it)", "Loop: ItemsService.list calls ItemsService.fetchOne 12 times (12 of the 15 calls)",
		"Traces: 0000000000000000000000000000abcd",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	r.Patterns[0].Where = &NPlusOneWhere{Spread: []NPlusOneSite{{Function: "A.run", Count: 6}, {Function: "B.run", Count: 5}}}
	if out := formatNPlusOne("api", r, 0); !strings.Contains(out, "No single loop: the calls come from A.run (6), B.run (5)") {
		t.Errorf("spread:\n%s", out)
	}
	if out := formatNPlusOne("api", NPlusOneResponse{Mode: "unavailable", Note: "busy"}, 0); !strings.Contains(out, "unavailable (busy)") {
		t.Errorf("unavailable: %s", out)
	}
}

func TestFormatDatabaseServers(t *testing.T) {
	r := DatabaseServersResponse{
		Mode: "ok", DigestTextLimit: 120, AmbiguousStatements: 2, UnmatchedStatements: 1,
		Servers: []DatabaseServer{{
			Host: DatabaseHost{System: "mysql", Address: "db.example.net", Calls: 1000, P95Ms: 6}, Target: "mysql-exporter 10.0.0.1:9104", Up: true,
			MatchedBy: "The server ran 3 of this service's statements.",
			Stats:     []ServerStat{{Label: "Slow queries", Value: 2, Unit: "count", Status: "warn"}, {Label: "Replication", Unit: "text", Text: "running"}},
		}},
		Unmatched: []DatabaseHost{{System: "redis", Address: "cache.example.net", Calls: 500, Reason: "No exporter carries the address."}},
		Statements: []MySQLStatementStats{{Statement: "SELECT * FROM orders WHERE id = ?", Calls: 900, AvgLatencyMs: 2, RowsExaminedPerCall: 5000,
			RowsSentPerCall: 1, NoIndexShare: 1, Flags: []StatementFlag{{Kind: "full_scan", Text: "Full scan / no index"}}}},
	}
	out := formatDatabaseServers("api", r, 0)
	for _, want := range []string{
		"[mysql] db.example.net: the app made 1000 calls", "Tied: The server ran 3", "Slow queries 2 [warn]", "Replication running",
		"[redis] cache.example.net: the app made 500 calls; no server shown: No exporter carries the address.",
		"1 matched to one digest; 2 matched several and 1 none", "cut at 120 characters",
		"rows examined 5000.0 and sent 1.0 per call, no index 100%", "FLAGS: Full scan / no index",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}
