package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func TestFaultyQueries(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	a.otelCfg.Labels.DeploymentEnv = "deployment_environment"
	check, before, versions := a.faultyQueries("traces_span_metrics_calls_total", "production")
	by := "service_name, service_namespace, deployment_environment, service_version"
	for _, want := range []string{
		`sum by (` + by + `) (rate(traces_span_metrics_calls_total{span_kind="SPAN_KIND_SERVER", deployment_environment="production", status_code="STATUS_CODE_ERROR"}[600s]))`,
		"> 0.05 and on (" + by + ")",
		">= 10)",
		"> on (" + by + ") (3 * (",
		") + 0.01) unless on (" + by + ")",
		`[1h] offset 1h)) > 0`,
	} {
		if !strings.Contains(check, want) {
			t.Errorf("check lacks %q:\n%s", want, check)
		}
	}
	// The other versions: the service's last hour less each version's own, errors counted as zero
	// where a version has none, and at least 10 requests to compare with.
	all1h := `increase(traces_span_metrics_calls_total{span_kind="SPAN_KIND_SERVER", deployment_environment="production"}[1h])`
	for _, want := range []string{
		"(sum by (service_name, service_namespace, deployment_environment) (increase(",
		" - on (service_name, service_namespace, deployment_environment) group_right () (sum by (" + by + ") (increase(",
		" or sum by (" + by + ") (" + all1h + ") * 0)) / ((sum by (service_name, service_namespace, deployment_environment) (" + all1h + ")",
		") >= 10)",
	} {
		if !strings.Contains(before, want) {
			t.Errorf("before lacks %q:\n%s", want, before)
		}
	}
	if strings.Contains(before, "offset") || !strings.Contains(check, before) {
		t.Errorf("before is the last hour, inside the check: %s", before)
	}
	if versions != "sum by ("+by+") ("+all1h+")" {
		t.Errorf("versions = %s", versions)
	}
}

func TestFaultyDeploys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		res := []queries.PromResult{}
		v := func(version, value string) queries.PromResult {
			return queries.PromResult{Metric: map[string]string{"service_name": "payment", "service_namespace": "shop",
				"service_version": version}, Value: queries.NewPromValue(0, value)}
		}
		switch {
		case strings.Contains(q, "unless on"):
			res = append(res, v("1.7.0", "0.183"))
		case strings.Contains(q, "group_right"):
			res = append(res, v("1.7.0", "0.002"), v("1.6.1", "0.09"))
		case strings.Contains(q, "[1h]"):
			res = append(res, v("1.6.0", "120"), v("1.7.0", "300"), v("1.6.1", "2400"), v("1.5.0", "0"))
		default:
			res = append(res, v("1.7.0", "412"))
		}
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: res}})
	}))
	defer srv.Close()
	a := &App{otelCfg: otelconfig.Default()}
	resp, err := a.faultyDeploys(context.Background(), queries.NewPrometheusClient(srv.URL, ""), "calls_total", "", time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Deploys) != 1 {
		t.Fatalf("deploys = %+v", resp.Deploys)
	}
	d := resp.Deploys[0]
	if d.Service != "payment" || d.Namespace != "shop" || d.Version != "1.7.0" || d.ErrorRate != 18.3 || d.BeforeRate != 0.2 || d.Requests != 412 {
		t.Errorf("deploy = %+v", d)
	}
	// Compared with the other versions that served in the hour, the most requests first.
	if strings.Join(d.PreviousVersions, ",") != "1.6.1,1.6.0" {
		t.Errorf("previous versions = %v", d.PreviousVersions)
	}
	if r, _ := a.faultyDeploys(context.Background(), queries.NewPrometheusClient(srv.URL, ""), "", "", time.Now()); len(r.Deploys) != 0 {
		t.Error("no span metrics: nothing to check")
	}
}

func TestMarkFaultyDeploy(t *testing.T) {
	at := time.Unix(10_000, 0)
	found := []FaultyDeploy{{Service: "payment", Namespace: "shop", Version: "1.7.0", ErrorRate: 55, BeforeRate: 0.4, Requests: 90,
		PreviousVersions: []string{"1.6.1"}}}
	changes := func() []ChangeEvent {
		return []ChangeEvent{
			{Time: 6_000, Kind: changeKindDeploy, Scope: changeScopeService, Title: "Deploy 1.6.1", Version: "1.6.1", Severity: changeSeverityInfo},
			{Time: 9_000, Kind: changeKindDeploy, Scope: changeScopeService, Title: "Deploy 1.7.0", Version: "1.7.0", Severity: changeSeverityInfo},
			{Time: 9_500, Kind: changeKindRestart, Scope: changeScopeService, Title: "Restart"},
		}
	}
	cs := changes()
	markFaultyDeploy(cs, found, changeTarget{namespace: "shop", service: "payment"}, at)
	if cs[1].Faulty == nil || cs[1].Severity != changeSeverityCritical || cs[1].Title != "Deploy 1.7.0" ||
		!strings.Contains(cs[1].Detail, "fails 55.0% of its requests") || !strings.Contains(cs[1].Detail, "against 0.4% for 1.6.1 in the last hour") {
		t.Errorf("the 1.7.0 deploy = %+v", cs[1])
	}
	if cs[0].Faulty != nil || cs[2].Faulty != nil {
		t.Error("only the faulty version's deploy is marked")
	}

	// Image tags that name versions differently: the newest deploy in the hour before.
	cs = changes()
	cs[1].Version = "sha-abc"
	markFaultyDeploy(cs, found, changeTarget{namespace: "shop", service: "payment"}, at)
	if cs[1].Faulty == nil || cs[0].Faulty != nil {
		t.Errorf("fallback: %+v", cs)
	}

	// Another service, or no deploy in the hour: nothing.
	cs = changes()
	markFaultyDeploy(cs, found, changeTarget{namespace: "shop", service: "cart"}, at)
	cs2 := changes()[:1]
	cs2[0].Version = "x"
	markFaultyDeploy(cs2, found, changeTarget{namespace: "shop", service: "payment"}, at)
	for _, c := range append(cs, cs2...) {
		if c.Faulty != nil {
			t.Errorf("marked %+v", c)
		}
	}
}

func TestPreviousVersionsText(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{nil, "the previous version"},
		{[]string{"1.6.1"}, "1.6.1"},
		{[]string{"1.6.1", "1.6.0"}, "1.6.1 and 1.6.0"},
		{[]string{"1.6.1", "1.6.0", "1.5.0"}, "1.6.1 and 2 other versions"},
	} {
		if got := previousVersionsText(c.in); got != c.want {
			t.Errorf("previousVersionsText(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}
