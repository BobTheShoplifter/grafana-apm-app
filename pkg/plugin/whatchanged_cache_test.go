package plugin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The settled hours of a change query are kept and handed to later calls, so reading an answer
// must not edit it: a second call over the same window returns the same series and points.
func TestChangeQueryKeptHoursSurviveASecondCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.ParseFloat(r.FormValue("start"), 64)
		end, _ := strconv.ParseFloat(r.FormValue("end"), 64)
		st, err := time.ParseDuration(r.FormValue("step"))
		if err != nil || st <= 0 {
			t.Errorf("step %q", r.FormValue("step"))
			return
		}
		step := st.Seconds()
		var pts []string
		for ts := start; ts <= end; ts += step {
			pts = append(pts, fmt.Sprintf(`[%d,"3"]`, int64(ts)))
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"%s":"replicas","workload":"orders"},"values":[%s]}]}}`,
			timelineSeriesLabel, strings.Join(pts, ","))
	}))
	t.Cleanup(srv.Close)

	step := time.Minute
	end := time.Now().Truncate(step)
	start := end.Add(-3 * time.Hour)
	q := changeQuery{prom: queries.NewPrometheusClient(srv.URL, ""), start: start, end: end, step: step, from: start, to: end}
	legs := []timelineLeg{{key: "replicas", expr: `max by (workload) (kube_deployment_spec_replicas)`, by: "workload"}}

	first, err := q.run(context.Background(), legs)
	if err != nil {
		t.Fatal(err)
	}
	second, err := q.run(context.Background(), legs)
	if err != nil {
		t.Fatal(err)
	}
	count := func(s changeSeries) int {
		n := 0
		for _, r := range s["replicas"] {
			if _, ok := r.Metric[timelineSeriesLabel]; ok {
				t.Errorf("series label left on %v", r.Metric)
			}
			n += len(r.Values)
		}
		return n
	}
	a, b := count(first), count(second)
	if a < 170 || a != b {
		t.Fatalf("points: first call %d, second call %d; want about 180 both times", a, b)
	}
}

// A datasource's proxy URL names it by uid, and a uid is only unique within one org: the change
// memos keep one answer per org, and a second load in the same org reads the kept one.
func TestChangeMemosAreKeptPerOrg(t *testing.T) {
	a := newTimelineApp()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
	}))
	t.Cleanup(srv.Close)
	prom := queries.NewPrometheusClient(srv.URL, "")
	inOrg := func(org string) context.Context {
		return context.WithValue(context.Background(), httpHeadersCtxKey{}, http.Header{"X-Grafana-Org-Id": {org}})
	}
	a.detectChangeSources(inOrg("1"), prom)
	a.detectChangeSources(inOrg("2"), prom)
	a.detectChangeSources(inOrg("1"), prom)
	if n := calls.Load(); n != 2 {
		t.Errorf("probes = %d, want one per org", n)
	}
	l1 := &lokiSource{base: srv.URL, headers: http.Header{"X-Grafana-Org-Id": {"1"}}}
	l2 := &lokiSource{base: srv.URL, headers: http.Header{"X-Grafana-Org-Id": {"2"}}}
	if lokiIdentity(l1) == lokiIdentity(l2) {
		t.Errorf("logs datasource of two orgs share the key %q", lokiIdentity(l1))
	}
}
