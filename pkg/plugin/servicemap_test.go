package plugin

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func TestExtractTopologyNodeName(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"empty", "", ""},
		{"simple name", "myapp", "myapp"},
		{"name with port", "mydb:5432", "mydb"},
		{"kubernetes FQDN", "myapp.myns.svc.cluster.local", "myapp"},
		{"kubernetes FQDN with port", "myapp.myns.svc.cluster.local:8080", "myapp"},
		{"short svc form", "myapp.myns.svc", "myapp"},
		{"IP address", "10.0.1.5", "10.0.1.5"},
		{"IP with port", "10.0.1.5:3306", "10.0.1.5:3306"},
		{"IP with standard port", "10.0.1.5:443", "10.0.1.5"},
		{"external host", "api.example.com", "api.example.com"},
		{"external host with port", "api.example.com:8443", "api.example.com:8443"},
		{"external host standard port", "api.example.com:443", "api.example.com"},
		{"trailing dot", "myapp.myns.svc.cluster.local.", "myapp"},
		{"uppercase", "MyApp.myns.svc.cluster.local", "myapp"},
		{"name:standard port", "myapp:80", "myapp"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := extractTopologyNodeName(tc.input)
			if got != tc.expected {
				t.Errorf("extractTopologyNodeName(%q) = %q, want %q", tc.input, got, tc.expected)
			}
		})
	}
}

func TestComputeRangeStr(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name     string
		from     time.Time
		to       time.Time
		expected string
	}{
		{"3m window → floor at 5m", now.Add(-3 * time.Minute), now, "[5m]"},
		{"5m window → 5m", now.Add(-5 * time.Minute), now, "[5m]"},
		{"10m window → 10m", now.Add(-10 * time.Minute), now, "[10m]"},
		{"15m window → 15m", now.Add(-15 * time.Minute), now, "[15m]"},
		{"30m window → 30m", now.Add(-30 * time.Minute), now, "[30m]"},
		{"45m window → 45m", now.Add(-45 * time.Minute), now, "[45m]"},
		{"90m window → 90m", now.Add(-90 * time.Minute), now, "[90m]"},
		{"1h window → 1h", now.Add(-1 * time.Hour), now, "[1h]"},
		{"2h window → 2h", now.Add(-2 * time.Hour), now, "[2h]"},
		{"6h window → 6h", now.Add(-6 * time.Hour), now, "[6h]"},
		{"24h window → 24h", now.Add(-24 * time.Hour), now, "[24h]"},
		{"7d window → 24h cap", now.Add(-7 * 24 * time.Hour), now, "[24h]"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := computeRangeStr(tc.from, tc.to)
			if got != tc.expected {
				t.Errorf("computeRangeStr(%v, %v) = %q, want %q", tc.from, tc.to, got, tc.expected)
			}
		})
	}
}

// An edge has a rate series per connection type: A→B over HTTP and RabbitMQ carries both, and B
// is a service, not infrastructure. The rate kept only the last series'.
func TestServiceGraphEdgeSumsItsConnectionTypes(t *testing.T) {
	cfg := otelconfig.Default()
	l := cfg.Labels
	v := func(s string) queries.PromValue { return queries.NewPromValue(1, s) }
	series := func(ct string, val string) queries.PromResult {
		return queries.PromResult{Metric: map[string]string{l.Client: "a", l.Server: "b", l.ConnectionType: ct}, Value: v(val)}
	}
	edges := parseSGEdgeResults(map[string][]queries.PromResult{
		"outRate": {series("", "10"), series("messaging_system", "3")},
		"outErr":  {series("", "1"), series("messaging_system", "0.5")},
		// The same edge from the inbound query (b in scope too): counted once.
		"inRate": {series("", "10"), series("messaging_system", "3")},
		"inErr":  {series("", "1")},
	}, cfg)
	e := edges[sgEdgeKey{"a", "b"}]
	if e == nil || e.rate != 13 || e.errorRate != 1.5 {
		t.Fatalf("edge = %+v, want rate 13 and error rate 1.5", e)
	}
	if e.connType != "" {
		t.Errorf("connType = %q: a server answering plain requests was taken for infrastructure", e.connType)
	}

	srv := mockPromServer(t, map[string][]queries.PromResult{
		"request_total":        {series("messaging_system", "3"), series("", "10")},
		"request_failed_total": {series("messaging_system", "0.5"), series("", "1")},
	})
	defer srv.Close()
	app := newTestApp(t, srv.URL, defaultCaps())
	ctx := withAuthContext(context.Background(), queries.NewPrometheusClient(srv.URL, ""))
	to := time.Now()
	for name, edges := range map[string]map[sgEdgeKey]*sgEdgeData{
		"unscoped": app.queryServiceGraphEdges(ctx, to.Add(-time.Hour), to, "", ""),
		"scoped":   app.queryServiceGraphEdges(ctx, to.Add(-time.Hour), to, "", "a"),
	} {
		e := edges[sgEdgeKey{"a", "b"}]
		if e == nil || e.rate != 13 || e.connType != "" {
			t.Errorf("%s: edge = %+v, want rate 13 over a plain connection", name, e)
		}
	}
}

// The namespace map is read over the edges' range: an instant lookup at `to` knew only the
// services still sending then, so the edges of a service that stopped earlier in the window lost
// their namespace.
func TestServiceNamespaceMapCoversTheWindow(t *testing.T) {
	srv, captured := queryCapturingPromServer(t, nil)
	defer srv.Close()
	app := newTestApp(t, srv.URL, defaultCaps())
	ctx := withAuthContext(context.Background(), queries.NewPrometheusClient(srv.URL, ""))
	to := time.Now()
	app.buildServiceNamespaceMap(ctx, to.Add(-6*time.Hour), to, "")
	if len(*captured) != 1 || !strings.Contains((*captured)[0], "last_over_time(") || !strings.Contains((*captured)[0], "[6h])") {
		t.Errorf("namespace map query = %v, want a lookup over the 6h window", *captured)
	}
}
