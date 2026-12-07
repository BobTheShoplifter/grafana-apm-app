package plugin

import (
	"strings"
	"testing"
	"time"
)

func pts(start, step int64, values ...float64) [][2]float64 {
	out := make([][2]float64, len(values))
	for i, v := range values {
		out[i] = [2]float64{float64(start + int64(i)*step), v}
	}
	return out
}

func TestFormatRuntimeTimeline(t *testing.T) {
	a := newTimelineApp()
	start := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	s := start.Unix()
	const step = 600 // 10 minute points: 10:00 .. 11:00
	tl := RuntimeTimeline{
		From: s, To: end.Unix(), Step: step, Runtime: "nodejs",
		Series: []TimelineSeries{
			{Metric: tsEventLoopP99, Points: pts(s, step, 0.015, 0.012, 0.3, 0.014, 1.2, 0.02, 0.016)},
			{Metric: tsEventLoopUtil, Points: pts(s, step, 0.2, 0.2, 0.3, 0.2, 0.5, 0.2, 0.2)},
			{Metric: tsEventLoopUtilMax, Points: pts(s, step, 0.3, 0.3, 0.4, 0.3, 0.91, 0.3, 0.3)},
			{Metric: tsGCPause, Label: "major", Points: pts(s, step, 0, 0, 0, 0, 0.032, 0, 0)},
			{Metric: tsGCPause, Label: "minor", Points: pts(s, step, 0.001, 0.001, 0.001, 0.001, 0.009, 0.001, 0.001)},
			{Metric: tsHeapUsed, Points: pts(s, step, 500<<20, 600<<20, 700<<20, 800<<20, 1<<30, 900<<20, 900<<20)},
			{Metric: tsHeapLimit, Points: pts(s, step, 2<<30, 2<<30)},
			{Metric: tsCPUUsedMax, Points: pts(s, step, 0.4, 0.5, 0.6, 0.5, 1.9, 0.5, 0.5)},
			{Metric: tsCPUUsed, Points: pts(s, step, 0.4, 0.4, 0.4, 0.4, 0.4, 0.4, 0.4)},
			{Metric: tsCPULimit, Points: pts(s, step, 2)},
			{Metric: tsCPURequest, Points: pts(s, step, 0.5)},
			{Metric: tsCPUThrottled, Points: pts(s, step, 0.01, 0.01, 0.01, 0.01, 0.35, 0.01, 0.01)},
			{Metric: tsMemoryUsedMax, Points: pts(s, step, 512<<20, 900<<20)},
			{Metric: tsRestarts, Points: pts(s, step, 0, 0, 0, 0, 1, 2, 0)},
			{Metric: tsOOMKills, Points: pts(s, step, 0, 0, 0, 0, 1, 0, 0)},
			{Metric: tsHPACurrent, Points: pts(s, step, 2, 2, 4, 6, 6, 6, 3)},
			{Metric: tsHPAMin, Points: pts(s, step, 2, 2, 2, 2, 2, 2, 2)},
			{Metric: tsHPAMax, Points: pts(s, step, 6, 6, 6, 6, 6, 6, 6)},
		},
	}
	deploys := DeploysResponse{Deploys: []DeployMarker{{Time: s + 1500, ReplicaSet: "checkout-7d9f8", Version: "1.4.3"}}}
	out := a.formatRuntimeTimeline("checkout", "shop", "", tl, deploys, start, end)
	for _, want := range []string{
		`Runtime and infrastructure of "checkout" in namespace "shop", 2026-01-05 10:00 to 2026-01-05 11:00 UTC`,
		`Selectors: app metrics {app="checkout", namespace="shop"}; containers {container="checkout", namespace="shop"}`,
		"Runtime: Node.js.",
		"Event loop delay p99, slowest pod: median 16.0ms, peak 1.20s at 10:40Z; other peaks 300.0ms at 10:20Z",
		"busiest pod peak 91.0% at 10:40Z",
		"GC pause, share of time per pod: mean 0.67%, peak 4.1% at 10:40Z (major 3.2%, minor 0.9%)",
		"Heap used, largest pod: peak 1.00 GiB at 10:40Z, limit 2.00 GiB (peak 50.0% of limit)",
		"CPU: busiest pod peak 1.9 cores at 10:40Z, average pod mean 0.4 cores; request 0.5 cores; limit 2 cores (peak 95.0% of limit)",
		"CPU throttling, share of CFS periods throttled: all pods mean 5.9%, peak 35.0% at 10:40Z",
		"Memory working set, largest pod: peak 900.00 MiB at 10:10Z, no memory limit",
		"Restarts: 3, 1 of them OOM kills; at 10:40Z (1, 1 OOM), 10:50Z (2).",
		"Replicas (autoscaler): 2 to 6, min 2, max 6; at max for 30m0s (10:20Z to 10:50Z).",
		"Deploys (new ReplicaSets): 1: 10:25Z checkout-7d9f8 (1.4.3).",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestFormatRuntimeTimelineEmpty(t *testing.T) {
	a := newTimelineApp()
	start := time.Date(2026, 1, 5, 22, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Hour) // crosses midnight: times carry the date
	tl := RuntimeTimeline{Step: 120, Series: []TimelineSeries{
		{Metric: tsPods, Points: pts(start.Unix(), 7200, 2, 3)},
	}, Incomplete: []string{timelineSectionRestarts}}
	out := a.formatRuntimeTimeline("worker", "", "prod", tl, DeploysResponse{Incomplete: []string{"deploys"}}, start, end)
	for _, want := range []string{
		"Runtime: no JVM, Node.js or Go metrics found.",
		`app="worker", ` + a.otelCfg.Labels.DeploymentEnv + `="prod"`,
		"Running pods: 2 to 3; no autoscaler found.",
		"Deploys: unknown, the metrics store did not answer.",
		"Missing: the metrics store did not answer for restarts.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Restarts:") {
		t.Errorf("restarts unknown, not none:\n%s", out)
	}
	if fmtRange(2, 2) != "2" || fmtRange(2, 6) != "2 to 6" {
		t.Error("fmtRange")
	}
	if clock := timelineClock(start, end); clock(end.Unix()) != "Jan 6 02:00Z" {
		t.Errorf("clock across days = %q", clock(end.Unix()))
	}
}

func TestFormatRestartsAndDeploysCap(t *testing.T) {
	clock := timelineClock(time.Unix(0, 0), time.Unix(60, 0))
	if got := formatRestarts(pts(0, 60, 0, 0), nil, clock, false); got != "- Restarts: none.\n" {
		t.Errorf("no restarts = %q", got)
	}
	many := make([]float64, maxTimelineRestarts+3)
	for i := range many {
		many[i] = 1
	}
	if got := formatRestarts(pts(0, 60, many...), nil, clock, false); !strings.Contains(got, "no OOM kills") || !strings.Contains(got, "and 3 more intervals") {
		t.Errorf("restarts beyond the cap: %q", got)
	}
	var list []DeployMarker
	for i := 0; i < maxTimelineDeploys+2; i++ {
		list = append(list, DeployMarker{Time: int64(i * 60), ReplicaSet: "web-abc"})
	}
	if got := formatDeploys(DeploysResponse{Deploys: list}, clock); !strings.Contains(got, "17, the last 15:") {
		t.Errorf("deploys beyond the cap: %q", got)
	}
}

func TestTopPeaksKeepsDistinctPeaks(t *testing.T) {
	p := pts(0, 30, 1, 9, 8, 1, 1, 1, 7, 1)
	got := topPeaks(p, 3, 90)
	if len(got) != 2 || got[0][1] != 9 || got[1][1] != 7 {
		t.Errorf("peaks = %v, want 9 then 7 (8 is next to 9)", got)
	}
}

func TestRuntimeToolRegistered(t *testing.T) {
	tool, ok := investigationTools()["runtime_timeline"]
	if !ok || tool.run == nil || !strings.Contains(tool.description, "OOM kills") {
		t.Fatalf("runtime_timeline tool = %+v", tool)
	}
	if _, ok := tool.properties["start"]; !ok {
		t.Error("the tool takes the usual time arguments")
	}
}
