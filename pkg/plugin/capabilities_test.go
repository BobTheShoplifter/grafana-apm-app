package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// fakeDatasourcesServer returns a test server that serves the given datasource
// list from GET /api/datasources, mimicking Grafana's internal API. When
// status is non-2xx it returns that status with no body.
func fakeDatasourcesServer(t *testing.T, datasources []map[string]string, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/datasources" {
			http.NotFound(w, r)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(datasources)
	}))
}

func pyroscopeTestApp(baseURL string) *App {
	return &App{
		grafanaURL:   baseURL,
		healthClient: &http.Client{Timeout: 5 * time.Second},
	}
}

func TestDetectPyroscope(t *testing.T) {
	tests := []struct {
		name          string
		datasources   []map[string]string
		wantAvailable bool
		wantUID       string
	}{
		{
			name: "current pyroscope datasource type detected",
			datasources: []map[string]string{
				{"uid": "prom-uid", "type": "prometheus"},
				{"uid": "pyro-uid", "type": "grafana-pyroscope-datasource"},
			},
			wantAvailable: true,
			wantUID:       "pyro-uid",
		},
		{
			name: "legacy phlare datasource type detected",
			datasources: []map[string]string{
				{"uid": "phlare-uid", "type": "phlare"},
			},
			wantAvailable: true,
			wantUID:       "phlare-uid",
		},
		{
			name: "no profiling datasource — unavailable (the production reality)",
			datasources: []map[string]string{
				{"uid": "prom-uid", "type": "prometheus"},
				{"uid": "tempo-uid", "type": "tempo"},
				{"uid": "loki-uid", "type": "loki"},
			},
			wantAvailable: false,
		},
		{
			name:          "empty datasource list — unavailable",
			datasources:   []map[string]string{},
			wantAvailable: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakeDatasourcesServer(t, tc.datasources, http.StatusOK)
			defer srv.Close()

			app := pyroscopeTestApp(srv.URL)
			got := app.detectPyroscope(context.Background(), http.Header{}, "")

			if got.Available != tc.wantAvailable {
				t.Errorf("Available = %v, want %v", got.Available, tc.wantAvailable)
			}
			if got.UID != tc.wantUID {
				t.Errorf("UID = %q, want %q", got.UID, tc.wantUID)
			}
		})
	}
}

func TestDetectPyroscopeDegradesToUnavailable(t *testing.T) {
	t.Run("no grafana URL configured", func(t *testing.T) {
		app := pyroscopeTestApp("")
		got := app.detectPyroscope(context.Background(), http.Header{}, "")
		if got.Available {
			t.Errorf("expected unavailable when grafanaURL empty, got %+v", got)
		}
	})

	t.Run("non-2xx from datasources API", func(t *testing.T) {
		srv := fakeDatasourcesServer(t, nil, http.StatusForbidden)
		defer srv.Close()

		app := pyroscopeTestApp(srv.URL)
		got := app.detectPyroscope(context.Background(), http.Header{}, "")
		if got.Available {
			t.Errorf("expected unavailable on HTTP 403, got %+v", got)
		}
	})

	t.Run("transport error (dead server)", func(t *testing.T) {
		srv := fakeDatasourcesServer(t, nil, http.StatusOK)
		url := srv.URL
		srv.Close() // close immediately so the request fails to connect

		app := pyroscopeTestApp(url)
		got := app.detectPyroscope(context.Background(), http.Header{}, "")
		if got.Available {
			t.Errorf("expected unavailable on transport error, got %+v", got)
		}
	})
}

func TestDetectPyroscopeForwardsServiceToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]string{
			{"uid": "pyro-uid", "type": "grafana-pyroscope-datasource"},
		})
	}))
	defer srv.Close()

	app := pyroscopeTestApp(srv.URL)
	got := app.detectPyroscope(context.Background(), http.Header{}, "svc-token-123")

	if !got.Available || got.UID != "pyro-uid" {
		t.Fatalf("expected available pyro-uid, got %+v", got)
	}
	if gotAuth != "Bearer svc-token-123" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer svc-token-123")
	}
}

// promProbeServer answers `count(<metric>)` probes: the metrics in has exist, those in failing
// get status, everything else is absent.
func promProbeServer(t *testing.T, has map[string]bool, failing map[string]int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		for m, status := range failing {
			if strings.Contains(q, m) {
				http.Error(w, `{"status":"error","error":"busy"}`, status)
				return
			}
		}
		res := []queries.PromResult{}
		for m := range has {
			if q == "count("+m+")" {
				res = append(res, queries.PromResult{Metric: map[string]string{}, Value: queries.NewPromValue(1, "5")})
			}
		}
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: res}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A reload while capabilities are probed must not leave "no span metrics" for every handler.
func TestCapabilitiesDetectionIgnoresACancelledCaller(t *testing.T) {
	srv := promProbeServer(t, map[string]bool{"traces_span_metrics_calls_total": true, "traces_span_metrics_duration_milliseconds_bucket": true}, nil)
	app := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache(), promClient: queries.NewPrometheusClient(srv.URL, "")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	caps := app.cachedOrDetectCapabilities(ctx)
	if !caps.SpanMetrics.Detected || caps.SpanMetrics.DurationMetric == "" {
		t.Errorf("detection saw the caller's cancellation: %+v", caps.SpanMetrics)
	}
	if kept, ok := app.freshCapabilities(); !ok || !kept.SpanMetrics.Detected {
		t.Errorf("the detected capabilities are not kept: %v %+v", ok, kept.SpanMetrics)
	}
}

// A metrics-store probe that errors (a full queue, a series limit) did not tell: its answer is
// kept for the negative TTL only, or the duration metric would be missing for five minutes. It is
// kept that long, though: a probe that keeps failing must not run a full detection in front of
// every request.
func TestCapabilitiesWithAFailedProbeAreKeptBriefly(t *testing.T) {
	var probes atomic.Int32
	inner := promProbeServer(t,
		map[string]bool{"traces_span_metrics_calls_total": true},
		map[string]int{"traces_span_metrics_duration_milliseconds_bucket": http.StatusTooManyRequests})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	app := &App{otelCfg: otelconfig.Default(), respCache: newResponseCache(), promClient: queries.NewPrometheusClient(srv.URL, "")}
	caps := app.cachedOrDetectCapabilities(context.Background())
	if !caps.SpanMetrics.Detected {
		t.Fatalf("span metrics not detected: %+v", caps.SpanMetrics)
	}
	ran := probes.Load()
	app.cachedOrDetectCapabilities(context.Background())
	if probes.Load() != ran {
		t.Errorf("a second request ran the detection again (%d probes, %d before)", probes.Load(), ran)
	}
	app.capMu.Lock()
	app.capCache.fetchedAt = time.Now().Add(-capabilitiesNegativeTTL - time.Second)
	app.capMu.Unlock()
	if _, ok := app.freshCapabilities(); ok {
		t.Error("capabilities with a failed probe were kept past the negative TTL")
	}
}

// A detection that ran out of time (or was cancelled) is never kept: its probes were cut short.
func TestCapabilitiesOfATimedOutDetectionAreNotKept(t *testing.T) {
	app := &App{otelCfg: otelconfig.Default()}
	ctx, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	app.storeCapabilities(ctx, queries.Capabilities{SpanMetrics: queries.SpanMetricsCapability{Detected: true}}, false)
	if _, ok := app.freshCapabilities(); ok {
		t.Error("a timed-out detection was kept")
	}
}

func TestDetectAnchoredTellsRefusalFromFailure(t *testing.T) {
	for _, tc := range []struct {
		status  int
		want    bool
		wantErr bool
	}{
		{http.StatusOK, true, false},
		{http.StatusBadRequest, false, false},
		{http.StatusUnprocessableEntity, false, false},
		{http.StatusTooManyRequests, false, true},
		{http.StatusServiceUnavailable, false, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.status != http.StatusOK {
				http.Error(w, `{"status":"error"}`, tc.status)
				return
			}
			_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector"}})
		}))
		app := &App{otelCfg: otelconfig.Default(), promClient: queries.NewPrometheusClient(srv.URL, "")}
		got, err := app.detectAnchored(context.Background(), "calls_total")
		srv.Close()
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("HTTP %d: detectAnchored = %v, %v; want %v, error %v", tc.status, got, err, tc.want, tc.wantErr)
		}
	}
}
