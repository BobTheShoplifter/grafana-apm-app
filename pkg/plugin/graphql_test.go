package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The "_" namespace is a wildcard: GraphQL detection must not ask for namespace="", which
// matches only series without the label.
func TestGraphQLDetectionWithTheWildcardNamespace(t *testing.T) {
	srv, captured := queryCapturingPromServer(t, nil)
	defer srv.Close()
	app := newTestApp(t, srv.URL, defaultCaps())
	req := httptest.NewRequest(http.MethodGet, "/services/_/svc/graphql", nil)
	req.SetPathValue("namespace", "_")
	req.SetPathValue("service", "svc")
	app.handleGraphQLMetrics(httptest.NewRecorder(), req)
	if len(*captured) == 0 {
		t.Fatal("no discovery query")
	}
	for _, q := range *captured {
		if strings.Contains(q, `namespace=""`) {
			t.Errorf("wildcard namespace became namespace=\"\": %s", q)
		}
		if !strings.Contains(q, `app="svc"`) {
			t.Errorf("query without the service: %s", q)
		}
	}
}

// The latency of a per-query metric named "countries…" divides its _sum by its _count: only
// the suffix may be replaced.
func TestPDLOperationsLatencyReadsTheSumMetric(t *testing.T) {
	count := "graphql_countries_seconds_count"
	srv, captured := queryCapturingPromServer(t, map[string][]queries.PromResult{
		"sum(rate(" + count: {{Metric: map[string]string{}, Value: queries.NewPromValue(1, "2")}},
	})
	defer srv.Close()
	client := queries.NewPrometheusClient(srv.URL, "")
	queryPDLOperations(context.Background(), client, `app="svc"`, map[string]bool{count: true}, time.Now(), log.DefaultLogger)
	found := false
	for _, q := range *captured {
		if strings.Contains(q, "graphql_sumries") {
			t.Errorf("wrong sum metric: %s", q)
		}
		found = found || strings.Contains(q, "graphql_countries_seconds_sum")
	}
	if !found {
		t.Errorf("no query reads graphql_countries_seconds_sum: %v", *captured)
	}
}
