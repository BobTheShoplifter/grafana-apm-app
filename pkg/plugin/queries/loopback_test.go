package queries

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost":         true,
		"127.0.0.1":         true,
		"127.1.2.3":         true,
		"::1":               true,
		"grafana.example":   false,
		"10.0.0.1":          false,
		"localhost.example": false,
		"":                  false,
	} {
		if got := IsLoopbackHost(host); got != want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// A self-signed HTTPS server on loopback (Grafana with protocol h2) answers through the
// redirect-blocking client; the default transport would refuse its certificate.
func TestRedirectBlockingTransportTrustsLoopbackTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	url := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)

	client := &http.Client{Timeout: 5 * time.Second, Transport: RedirectBlockingTransport(nil)}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("loopback https request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}

	plain := &http.Client{Timeout: 5 * time.Second}
	if resp, err := plain.Get(url); err == nil {
		_ = resp.Body.Close()
		t.Fatal("the default transport accepted a self-signed certificate; the test proves nothing")
	}
}

// Non-loopback HTTPS keeps the base transport, and with it certificate verification.
func TestLoopbackAwareKeepsBaseForOtherHosts(t *testing.T) {
	var used string
	base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used = r.URL.Host
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	})
	rt := LoopbackAware(base)
	for _, u := range []string{"https://grafana.example/api/health", "http://localhost:3000/api/health"} {
		used = ""
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		_ = resp.Body.Close()
		if used == "" {
			t.Errorf("%s did not go through the base transport", u)
		}
	}
}

func TestServesTLS(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsSrv.Close()
	plainSrv := httptest.NewServer(http.NotFoundHandler())
	defer plainSrv.Close()

	if !ServesTLS(strings.TrimPrefix(tlsSrv.URL, "https://"), time.Second) {
		t.Error("TLS server not detected")
	}
	if ServesTLS(strings.TrimPrefix(plainSrv.URL, "http://"), time.Second) {
		t.Error("plain HTTP server detected as TLS")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
