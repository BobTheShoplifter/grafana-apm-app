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

func TestImageVersion(t *testing.T) {
	cases := map[string]string{
		"registry.example.com/team/checkout:1.4.2":                         "1.4.2",
		"registry.example.com:5000/checkout:sha-abc123":                    "sha-abc123",
		"registry.example.com/checkout@sha256:6511af12dee90f50a9225744ad7": "sha256:6511af12dee9",
		"checkout:2.0@sha256:6511af12dee90f50a9225744ad7":                  "2.0",
		"sha256:2bea797ec3d256b99c6f7e9d1c8c5b5d32ca75acb7cdb4bb":          "sha256:2bea797ec3d2",
		"registry.example.com:5000/checkout":                               "",
		"":                                                                 "",
	}
	for ref, want := range cases {
		if got := imageVersion(ref); got != want {
			t.Errorf("imageVersion(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestBuildDeployMarkers(t *testing.T) {
	from, to := time.Unix(10_000, 0), time.Unix(20_000, 0)
	created := []queries.PromResult{
		{Metric: map[string]string{"replicaset": "checkout-7d9f8"}, Values: []queries.PromValue{queries.NewPromValue(12_000, "15000"), queries.NewPromValue(18_000, "15000")}},
		{Metric: map[string]string{"replicaset": "checkout-5c6b7"}, Values: []queries.PromValue{queries.NewPromValue(12_000, "11000")}},
		// Created before the window: not a deploy in it.
		{Metric: map[string]string{"replicaset": "checkout-1a2b3"}, Values: []queries.PromValue{queries.NewPromValue(12_000, "9000")}},
	}
	images := []queries.PromResult{
		{Metric: map[string]string{"replicaset": "checkout-7d9f8", "image_spec": "reg/checkout:1.4.3", "image": "sha256:ffff"}},
		{Metric: map[string]string{"replicaset": "checkout-7d9f8", "image_spec": "reg/checkout:1.4.3", "image": "sha256:eeee"}},
		{Metric: map[string]string{"replicaset": "checkout-5c6b7", "image": "reg/checkout@sha256:0123456789abcdef"}},
	}
	got := buildDeployMarkers(created, images, from, to)
	want := []DeployMarker{
		{Time: 11_000, ReplicaSet: "checkout-5c6b7", Version: "sha256:0123456789ab"},
		{Time: 15_000, ReplicaSet: "checkout-7d9f8", Version: "1.4.3", Change: deployChangeImage, Previous: "sha256:0123456789ab"},
	}
	if len(got) != len(want) {
		t.Fatalf("deploys = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("deploy %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestDeployQueries(t *testing.T) {
	a := newTimelineApp()
	created, images := a.deployQueries("web.app", "shop", 5*time.Minute)
	for _, want := range []string{
		`kube_replicaset_created{namespace="shop", replicaset=~"web\\.app-[a-z0-9]+"}[300s]`,
		`unless on (replicaset)`,
		`owner_name!="web.app"`,
	} {
		if !strings.Contains(created, want) {
			t.Errorf("created query lacks %q:\n%s", want, created)
		}
	}
	for _, want := range []string{`container="web.app", namespace="shop"`, `pod=~"web\\.app-[a-z0-9]+-[a-z0-9]+"`, `"replicaset", "$1", "pod"`} {
		if !strings.Contains(images, want) {
			t.Errorf("images query lacks %q:\n%s", want, images)
		}
	}
	created, _ = a.deployQueries("web", "", time.Hour)
	if strings.Contains(created, "{, ") || strings.Contains(created, `namespace=""`) {
		t.Errorf("no namespace, no namespace matcher: %s", created)
	}
}

func TestDeployStep(t *testing.T) {
	base := time.Unix(0, 0)
	if got := deployStep(base, base.Add(time.Hour)); got != 5*time.Minute {
		t.Errorf("1h window: step %s, want 5m", got)
	}
	if got := deployStep(base, base.Add(7*24*time.Hour)); got != 168*time.Minute {
		t.Errorf("7d window: step %s, want 168m", got)
	}
}

func TestDeployMarkersQueriesAndPartial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if strings.Contains(q, "kube_pod_container_info") {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "matrix", Result: []queries.PromResult{
			{Metric: map[string]string{"replicaset": "checkout-7d9f8"}, Values: []queries.PromValue{queries.NewPromValue(1_700_001_000, "1700000500")}},
		}}})
	}))
	t.Cleanup(srv.Close)
	a := newTimelineApp()
	from := time.Unix(1_700_000_000, 0)
	resp := a.deployMarkers(context.Background(), queries.NewPrometheusClient(srv.URL, ""), "shop", "checkout", from, from.Add(time.Hour))
	if len(resp.Deploys) != 1 || resp.Deploys[0].Version != "" || resp.Deploys[0].Time != 1_700_000_500 {
		t.Errorf("deploys = %+v", resp.Deploys)
	}
	if len(resp.Incomplete) != 1 || resp.Incomplete[0] != "versions" || !resp.uncacheable() {
		t.Errorf("incomplete = %v", resp.Incomplete)
	}
}
