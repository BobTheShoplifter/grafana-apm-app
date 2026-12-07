package plugin

import (
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// versionSeries builds one by-version series with a value in each listed minute.
func versionSeries(version string, base time.Time, minutes []int, value float64) tmSeries {
	s := tmSeries{Labels: map[string]string{"resource.service.version": version}}
	for _, m := range minutes {
		s.Points = append(s.Points, tmPoint{TimeMs: base.Add(time.Duration(m) * time.Minute).UnixMilli(), Value: value})
	}
	return s
}

func minutes(from, to int) []int {
	var out []int
	for m := from; m < to; m++ {
		out = append(out, m)
	}
	return out
}

func TestDeploysFromPresences(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	series := []tmSeries{
		// Running when the traces begin: not a deploy.
		versionSeries("1.0.0", base, minutes(0, 30), 10),
		// Deployed at minute 30, replaced at minute 90.
		versionSeries("1.1.0", base, minutes(30, 90), 10),
		versionSeries("1.2.0", base, minutes(89, 120), 10),
		// Requests without a version never make a deploy.
		versionSeries("", base, minutes(100, 110), 1),
		// A version with only empty buckets does not exist.
		versionSeries("ghost", base, minutes(10, 20), 0),
	}
	ps := versionPresences(series)
	if len(ps) != 4 {
		t.Fatalf("presences = %+v", ps)
	}
	if !hasVersions(ps) || tracesCoverageStart(ps) != base.UnixMilli() {
		t.Errorf("coverage = %d", tracesCoverageStart(ps))
	}
	deploys := deploysFromPresences(ps, time.Minute)
	if len(deploys) != 2 {
		t.Fatalf("deploys = %+v", deploys)
	}
	if d := deploys[0]; d.Version != "1.1.0" || d.Previous != "1.0.0" || d.At != base.Add(30*time.Minute).UnixMilli() || d.Source != "version" {
		t.Errorf("first deploy = %+v", d)
	}
	if d := deploys[1]; d.Version != "1.2.0" || d.Previous != "1.1.0" {
		t.Errorf("latest deploy = %+v", d)
	}
	if hasVersions(versionPresences([]tmSeries{versionSeries("", base, minutes(0, 5), 1)})) {
		t.Error("spans without a version have no versions")
	}

	p := ps[1] // 1.1.0
	if n := p.requestsBetween(base.Add(30*time.Minute).UnixMilli(), base.Add(40*time.Minute).UnixMilli()); n != 100 {
		t.Errorf("requestsBetween = %v", n)
	}
	share := versionShare(ps, "1.2.0", base.Add(89*time.Minute).UnixMilli(), base.Add(90*time.Minute).UnixMilli())
	if share != 0.5 {
		t.Errorf("versionShare = %v, want 0.5 (one minute of overlap)", share)
	}
}

func TestChangeStep(t *testing.T) {
	cases := map[time.Duration]time.Duration{
		time.Hour:          time.Minute,
		25 * time.Hour:     6 * time.Minute,
		7 * 24 * time.Hour: 35 * time.Minute,
	}
	for d, want := range cases {
		if got := changeStep(d, 288); got != want {
			t.Errorf("changeStep(%s) = %s, want %s", d, got, want)
		}
	}
}

func TestReplicaSetDeploys(t *testing.T) {
	app := &App{otelCfg: otelconfig.Default()}
	since := time.Unix(1_700_000_000, 0)
	q := app.replicaSetDeploysQuery("shop", "check.out", since)
	for _, want := range []string{`kube_replicaset_created{namespace="shop"`, `replicaset=~"check\\.out-[a-z0-9]{5,10}"`, `> 1700000000`} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q lacks %q", q, want)
		}
	}
	res := []queries.PromResult{
		promResult(1_700_000_600, "replicaset", "checkout-5f8b9c7d6x"),
		promResult(1_700_000_100, "replicaset", "checkout-6c9d7b8f5w"),
		promResult(1_600_000_000, "replicaset", "checkout-old"),
	}
	events := replicaSetEvents(res, since, since.Add(time.Hour))
	if len(events) != 2 || events[0].At != 1_700_000_100_000 || events[1].Source != "replicaset" || events[1].Version != "" {
		t.Errorf("events = %+v", events)
	}
	if got, _ := app.replicaSetDeploys(t.Context(), nil, "", "checkout", since, since); got != nil {
		t.Error("no namespace, no ReplicaSet lookup")
	}
}

func TestShortVersionLabel(t *testing.T) {
	cases := map[string]string{
		"1.42.0":            "1.42.0",
		"sha-a1b2c3d4e5f6a": "sha-a1b2c3d4e5f6",
		"sha256:0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0": "sha256:0f1e2d3c4b5a",
		"0123456789abcdef0123": "0123456789ab",
		"sha-short":            "sha-short",
	}
	for in, want := range cases {
		if got := shortVersionLabel(in); got != want {
			t.Errorf("shortVersionLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
