package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Error rates divide by the unrounded rate: at 0.0016 req/s with every request failing, the
// rate rounded to 3 decimals (0.002) read 80%, and below 0.0005 req/s it read 0%.
var lowRates = []string{"0.0016", "0.0004", "0.0014"}

// allFailingPromServer answers rate and error-rate queries with the same value (every request
// fails) and quantiles with nothing.
func allFailingPromServer(t *testing.T, rate string, metric map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		res := []queries.PromResult{}
		if !strings.Contains(q, "histogram_quantile") && !strings.Contains(q, "offset") {
			res = append(res, queries.PromResult{Metric: metric, Value: queries.NewPromValue(1, rate)})
		}
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: res}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestEndpointErrorRateUsesTheUnroundedRate(t *testing.T) {
	for _, rate := range lowRates {
		srv := allFailingPromServer(t, rate, map[string]string{"span_name": "GET /x", "span_kind": "SPAN_KIND_SERVER"})
		app := newTestApp(t, srv.URL, defaultCaps())
		to := time.Now()
		g := app.queryEndpoints(context.Background(), defaultCaps(), "ns", "svc", "", to.Add(-time.Hour), to)
		if len(g.HTTP) != 1 || g.HTTP[0].ErrorRate != 100 {
			t.Errorf("rate %s, every request failing: http = %+v, want errorRate 100", rate, g.HTTP)
		}
	}
}

func TestOperationErrorRateUsesTheUnroundedRate(t *testing.T) {
	for _, rate := range lowRates {
		srv := allFailingPromServer(t, rate, map[string]string{"span_name": "GET /x", "span_kind": "SPAN_KIND_SERVER"})
		app := newTestApp(t, srv.URL, defaultCaps())
		to := time.Now()
		ops := app.queryOperations(context.Background(), defaultCaps(), "ns", "svc", "", to.Add(-time.Hour), to)
		if len(ops) != 1 || ops[0].ErrorRate != 100 {
			t.Errorf("rate %s, every request failing: ops = %+v, want errorRate 100", rate, ops)
		}
	}
}

func TestHealthErrorRateUsesTheUnroundedRate(t *testing.T) {
	caps := defaultCaps()
	caps.ServiceGraph.Detected = false
	for _, rate := range lowRates {
		srv := allFailingPromServer(t, rate, map[string]string{})
		app := newTestApp(t, srv.URL, caps)
		to := time.Now()
		h := app.queryHealth(context.Background(), caps, "ns", "svc", "", to.Add(-time.Hour), to, false)
		if h.ErrorRate != 100 {
			t.Errorf("rate %s, every request failing: errorRate = %v, want 100", rate, h.ErrorRate)
		}
	}
}

func TestServiceListErrorRateUsesTheUnroundedRate(t *testing.T) {
	a := testApp()
	l := a.otelCfg.Labels
	m := map[string]string{l.ServiceName: "svc", l.ServiceNamespace: "ns", l.DeploymentEnv: "dev"}
	for _, c := range []struct {
		rate, errs string
		want       float64
	}{{"0.0004", "0.0004", 100}, {"0.0016", "0.0016", 100}, {"0.0026", "0.0013", 50}} {
		for _, prefix := range []string{"", "fallback"} {
			rateKey, errKey := "rate", "error"
			if prefix != "" {
				rateKey, errKey = "fallbackRate", "fallbackError"
			}
			rm := map[string][]queries.PromResult{
				rateKey: {{Metric: m, Value: queries.NewPromValue(1, c.rate)}},
				errKey:  {{Metric: m, Value: queries.NewPromValue(1, c.errs)}},
			}
			out := a.aggregateServiceResults(rm, false, "ms", l.DeploymentEnv, "container", nil)
			if len(out) != 1 || out[0].ErrorRate != c.want {
				t.Errorf("%s rate=%s errors=%s: %+v, want errorRate %v", rateKey, c.rate, c.errs, out, c.want)
			}
		}
	}
}

func TestTraceBreakdownFallbackErrorRateUsesTheUnroundedRate(t *testing.T) {
	for _, rate := range lowRates {
		srv := allFailingPromServer(t, rate, map[string]string{"span_name": "GET /x"})
		app := newTestApp(t, srv.URL, defaultCaps())
		_, rows, _ := app.spanMetricsBreakdown(context.Background(), defaultCaps(), "ns", "svc", "name", time.Now())
		if len(rows) != 1 || rows[0].ErrorRate != 100 {
			t.Errorf("rate %s, every request failing: rows = %+v, want errorRate 100", rate, rows)
		}
	}
}

func TestDependencyOperationErrorRateUsesTheUnroundedRate(t *testing.T) {
	for _, rate := range lowRates {
		srv := allFailingPromServer(t, rate, map[string]string{"span_name": "SELECT orders", "service_name": "checkout"})
		app := newTestApp(t, srv.URL, defaultCaps())
		ops := app.queryDependencyOperations(context.Background(), defaultCaps(), "[1h]", time.Now(), "orders-db", "")
		if len(ops) != 1 || ops[0].ErrorRate != 100 {
			t.Errorf("rate %s, every request failing: ops = %+v, want errorRate 100", rate, ops)
		}
	}
}
