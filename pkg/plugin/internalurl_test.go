package plugin

import (
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

func TestResolveInternalGrafanaURLFollowsGrafanaScheme(t *testing.T) {
	orig := grafanaServesTLS
	t.Cleanup(func() { grafanaServesTLS = orig })
	t.Setenv("GF_PLUGIN_INTERNAL_GRAFANA_URL", "")
	t.Setenv("GF_SERVER_HTTP_PORT", "")
	t.Setenv("GF_APP_URL", "https://grafana.example/sub/")

	var probed string
	grafanaServesTLS = func(addr string) bool { probed = addr; return true }
	if got := resolveInternalGrafanaURL(log.DefaultLogger); got != "https://localhost:3000/sub" {
		t.Errorf("TLS Grafana: got %q", got)
	}
	if probed != "localhost:3000" {
		t.Errorf("probed %q", probed)
	}

	grafanaServesTLS = func(string) bool { return false }
	if got := resolveInternalGrafanaURL(log.DefaultLogger); got != "http://localhost:3000/sub" {
		t.Errorf("plain Grafana: got %q", got)
	}

	t.Setenv("GF_PLUGIN_INTERNAL_GRAFANA_URL", "https://127.0.0.1:3443/")
	grafanaServesTLS = func(string) bool { t.Error("probed despite the override"); return false }
	if got := resolveInternalGrafanaURL(log.DefaultLogger); got != "https://127.0.0.1:3443" {
		t.Errorf("override: got %q", got)
	}
}
