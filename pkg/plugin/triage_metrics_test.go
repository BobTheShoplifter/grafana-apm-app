package plugin

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestFoldResolvedGroups(t *testing.T) {
	ann := func(ms int64, app, fp, action string) grafanaAnnotation {
		return grafanaAnnotation{Time: ms, Text: `{"schema":1,"action":"` + action + `","actor":"a"}`,
			Tags: []string{triageTag, "app:" + app, "fp:" + strings.ReplaceAll(fp, ":", "-")}}
	}
	// Newest first, as the annotations API answers.
	got := foldResolvedGroups([]grafanaAnnotation{
		ann(500, "shop/api", "v1:aaa", "assign"),
		ann(400, "shop/api", "v1:aaa", "resolve"),
		ann(300, "shop/api", "v1:aaa", "unresolve"),
		ann(350, "shop/api", "v1:bbb", "unresolve"),
		ann(200, "shop/api", "v1:bbb", "resolve"),
		ann(100, "shop/web", "v1:aaa", "resolve"),
		ann(90, "shop/web", "v1:ccc", "ignore"),
		{Time: 80, Text: `{"action":"resolve"}`, Tags: []string{"nais-apm:deploy", "app:shop/web", "fp:v1-ddd"}},
	})
	want := []resolvedGroup{
		{namespace: "shop", service: "api", fingerprint: "v1:aaa", at: 400},
		{namespace: "shop", service: "web", fingerprint: "v1:aaa", at: 100},
	}
	if len(got) != len(want) {
		t.Fatalf("groups = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("group %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestResolvedGroupsMetric(t *testing.T) {
	s, mock := triageTestStore(t)
	record(t, s, "v1:aaa", TriageEvent{Action: "resolve", Actor: "hans"})
	record(t, s, "v1:bbb", TriageEvent{Action: "ignore", Actor: "hans"})
	_ = mock

	app := &App{grafanaURL: s.grafanaURL, serviceToken: "tok", healthClient: &http.Client{Timeout: 5 * time.Second}}
	c := &triageCollector{}
	c.use(app)
	if n := testutil.CollectAndCount(c, "apm_error_group_resolved"); n != 1 {
		t.Fatalf("series = %d, want the one resolved group", n)
	}
	if len(c.groups) != 1 || c.groups[0].namespace != "team" || c.groups[0].service != "app" || c.groups[0].fingerprint != "v1:aaa" {
		t.Errorf("groups = %+v", c.groups)
	}

	// The answer is kept for a minute: a later resolve shows after that.
	record(t, s, "v1:bbb", TriageEvent{Action: "resolve", Actor: "kari"})
	if n := testutil.CollectAndCount(c); n != 1 {
		t.Errorf("series = %d within the minute, want the kept answer", n)
	}
	c.fetched = time.Now().Add(-2 * time.Minute)
	if n := testutil.CollectAndCount(c); n != 2 {
		t.Errorf("series = %d after the minute, want both resolved groups", n)
	}
	if _, err := app.fetchAllTriageEvents(context.Background()); err != nil {
		t.Errorf("fetch: %v", err)
	}

	// The label names are a contract with the alert rules that join on them (and the reason the
	// path is scraped with honor_labels): renaming one breaks every rule silently.
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	families, err := reg.Gather()
	if err != nil || len(families) != 1 {
		t.Fatalf("gather: %v %v", families, err)
	}
	var names []string
	for _, l := range families[0].GetMetric()[0].GetLabel() {
		names = append(names, l.GetName())
	}
	if strings.Join(names, ",") != "fingerprint,namespace,service" {
		t.Errorf("labels = %v, want fingerprint, namespace, service", names)
	}
}
