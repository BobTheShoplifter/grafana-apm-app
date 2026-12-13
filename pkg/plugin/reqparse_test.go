package plugin

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestEnvMatcher(t *testing.T) {
	tests := []struct {
		label string
		envs  string
		want  string
	}{
		{"deployment_environment", "", ""},
		{"deployment_environment", "prod", `deployment_environment="prod"`},
		{"deployment_environment", "prod,prod-fss", `deployment_environment=~"prod|prod-fss"`},
		{"k8s_cluster_name", "dev,dev-fss,prod", `k8s_cluster_name=~"dev|dev-fss|prod"`},
	}
	for _, tt := range tests {
		t.Run(tt.envs, func(t *testing.T) {
			got := envMatcher(tt.label, tt.envs)
			if got != tt.want {
				t.Errorf("envMatcher(%q, %q) = %q, want %q", tt.label, tt.envs, got, tt.want)
			}
		})
	}
}

// A multi-environment URL (?environment=a,b) must become a regex matcher: `="a,b"` matches no
// series, so every number on the page read 0.
func TestHandlersMatchEveryEnvironmentOfAMultiEnvURL(t *testing.T) {
	now := time.Now()
	tr := "from=" + strconv.FormatInt(now.Add(-time.Hour).Unix(), 10) + "&to=" + strconv.FormatInt(now.Unix(), 10)
	for _, tc := range []struct {
		name string
		path string
		call func(*App, http.ResponseWriter, *http.Request)
	}{
		{"health", "health", (*App).handleHealth},
		{"operations", "operations", (*App).handleOperations},
		{"endpoints", "endpoints", (*App).handleEndpoints},
		{"graphql", "graphql", (*App).handleGraphQLMetrics},
		{"runtime", "runtime", (*App).handleRuntime},
		{"runtime timeline", "runtime/timeline", (*App).handleRuntimeTimeline},
		{"custom metrics", "custom-metrics", (*App).handleCustomMetrics},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, captured := queryCapturingPromServer(t, nil)
			defer srv.Close()
			app := newTestApp(t, srv.URL, defaultCaps())
			req := httptest.NewRequest(http.MethodGet, "/services/team/svc/"+tc.path+"?environment=dev,prod&"+tr, nil)
			req.SetPathValue("namespace", "team")
			req.SetPathValue("service", "svc")
			tc.call(app, httptest.NewRecorder(), req)
			want := app.otelCfg.Labels.DeploymentEnv + `=~"dev|prod"`
			matched := false
			for _, q := range *captured {
				if strings.Contains(q, `"dev,prod"`) {
					t.Errorf("equality matcher on a list of environments: %s", q)
				}
				matched = matched || strings.Contains(q, want)
			}
			if !matched {
				t.Errorf("no query matches %s: %v", want, *captured)
			}
		})
	}
}
