package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The investigation's runtime_timeline tool: the service's runtime and infrastructure over the
// window as a few lines of text. Peaks come with their times, so the model can line a latency
// or error spike up with a GC pause, a blocked event loop, CPU throttling, a restart or a
// deploy. Same queries as the Backend tab's runtime charts (runtimetimeline.go, deploys.go).

const (
	maxTimelinePeaks    = 3
	maxTimelineRestarts = 12
	maxTimelineDeploys  = 15
	maxTimelineRuns     = 3
)

func runtimeInvestigationTools() []investigationTool {
	return []investigationTool{{
		name: "runtime_timeline",
		description: "The service's runtime and infrastructure over the window, from metrics over every pod (not a " +
			"sample): event loop delay p99 and utilization (Node.js), GC pause time by GC kind, heap used against its " +
			"limit, CPU used against request and limit, CPU throttling, memory working set against limit, restarts and " +
			"OOM kills with their times, replicas against the autoscaler's min and max (and how long at max), and " +
			"deploys (new ReplicaSets) with their versions. Peaks come with their times, to line up with latency or " +
			"error spikes. Defaults to the service under investigation.",
		properties: withTimeProps(map[string]any{
			"service":   map[string]any{"type": "string", "description": "Another service to look at instead (its workload and container name)."},
			"namespace": map[string]any{"type": "string", "description": "That service's namespace. Omitted, it is the investigated service's namespace when service is the investigated service, else any namespace."},
		}),
		run: runRuntimeTimelineTool,
	}}
}

// promClient is a metrics client for the investigation's environment, with the request's auth.
func (inv *investigation) promClient() (*queries.PrometheusClient, error) {
	base := inv.app.proxyURL(inv.app.settings.MetricsDataSource.Resolve(inv.env).UID)
	if base == "" {
		return nil, errors.New("no metrics datasource is configured")
	}
	return queries.NewPrometheusClient(base, inv.token).WithAuthHeaders(inv.headers), nil
}

func runRuntimeTimelineTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args apmServiceArgs
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	ns, svc := inv.serviceArg(args)
	ns, svc = queries.MustSanitizeLabel(ns), queries.MustSanitizeLabel(svc)
	if svc == "" {
		return "", errors.New("service must be a plain name (letters, digits and . _ - / : @)")
	}
	client, err := inv.promClient()
	if err != nil {
		return "", err
	}
	var tl RuntimeTimeline
	var deploys DeploysResponse
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		tl = inv.app.runtimeTimeline(ctx, client, ns, svc, inv.env, start, end)
	}()
	go func() {
		defer wg.Done()
		deploys = inv.app.deployMarkers(ctx, client, ns, svc, start, end)
	}()
	wg.Wait()
	return truncate(inv.app.formatRuntimeTimeline(svc, ns, inv.env, tl, deploys, start, end), maxToolResultChars), nil
}

// formatRuntimeTimeline renders a runtime timeline and the deploys in its window as text.
func (a *App) formatRuntimeTimeline(service, namespace, environment string, tl RuntimeTimeline, deploys DeploysResponse, start, end time.Time) string {
	clock := timelineClock(start, end)
	step := time.Duration(tl.Step) * time.Second
	ts := newTimelineIndex(tl.Series)
	one := ts.one

	var b strings.Builder
	fmt.Fprintf(&b, "Runtime and infrastructure of %q", service)
	if namespace != "" {
		fmt.Fprintf(&b, " in namespace %q", namespace)
	}
	fmt.Fprintf(&b, ", %s to %s UTC. One point per %s; each point is the interval before it, and the worst pod's or interval's value, so short spikes still show.\n",
		start.UTC().Format("2006-01-02 15:04"), end.UTC().Format("2006-01-02 15:04"), step)
	svcFilter := a.otelCfg.RuntimeFilter(service, namespace)
	if environment != "" {
		svcFilter += fmt.Sprintf(`, %s=%s`, a.otelCfg.Labels.DeploymentEnv, promStr(environment))
	}
	fmt.Fprintf(&b, "Selectors: app metrics {%s}; containers {%s}.\n", svcFilter, a.otelCfg.ContainerFilter(service, namespace))
	switch tl.Runtime {
	case "nodejs":
		b.WriteString("Runtime: Node.js.\n")
	case "jvm":
		b.WriteString("Runtime: JVM.\n")
	case "go":
		b.WriteString("Runtime: Go.\n")
	default:
		b.WriteString("Runtime: no JVM, Node.js or Go metrics found.\n")
	}

	formatRuntimeLines(&b, ts, tl.Step, clock)
	formatContainerLines(&b, ts, clock)

	b.WriteString(formatRestarts(one(tsRestarts), one(tsOOMKills), clock, containsString(tl.Incomplete, timelineSectionRestarts)))
	b.WriteString(formatReplicas(one(tsPods), one(tsHPACurrent), one(tsHPAMin), one(tsHPAMax), tl.Step, clock))
	b.WriteString(formatDeploys(deploys, clock))

	if len(tl.Incomplete) > 0 {
		fmt.Fprintf(&b, "Missing: the metrics store did not answer for %s.\n", strings.Join(tl.Incomplete, ", "))
	}
	return b.String()
}

// timelineIndex looks a timeline's series up by key.
type timelineIndex struct {
	by map[string][]TimelineSeries
}

func newTimelineIndex(series []TimelineSeries) timelineIndex {
	by := make(map[string][]TimelineSeries)
	for _, s := range series {
		by[s.Metric] = append(by[s.Metric], s)
	}
	return timelineIndex{by: by}
}

// one returns the points of an unsplit series, or nil.
func (ts timelineIndex) one(key string) [][2]float64 {
	if s := ts.by[key]; len(s) > 0 {
		return s[0].Points
	}
	return nil
}

// formatRuntimeLines writes the event loop, GC and heap lines.
func formatRuntimeLines(b *strings.Builder, ts timelineIndex, step int64, clock func(int64) string) {
	one := ts.one
	if p := one(tsEventLoopP99); len(p) > 0 {
		st := pointStats(p)
		fmt.Fprintf(b, "- Event loop delay p99, slowest pod: median %s, peak %s at %s", fmtSec(st.median), fmtSec(st.max), clock(st.maxAt))
		// Other spikes: separate peaks at least twice the median.
		var parts []string
		for _, pk := range topPeaks(p, maxTimelinePeaks+1, 2*step) {
			if int64(pk[0]) != st.maxAt && pk[1] >= 2*st.median {
				parts = append(parts, fmt.Sprintf("%s at %s", fmtSec(pk[1]), clock(int64(pk[0]))))
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(b, "; other peaks %s", strings.Join(parts, ", "))
		}
		b.WriteString(".\n")
	}
	if p := one(tsEventLoopUtil); len(p) > 0 {
		st := pointStats(p)
		fmt.Fprintf(b, "- Event loop utilization: average pod mean %s", fmtShare(st.mean))
		if pm := one(tsEventLoopUtilMax); len(pm) > 0 {
			mx := pointStats(pm)
			fmt.Fprintf(b, "; busiest pod peak %s at %s", fmtShare(mx.max), clock(mx.maxAt))
		}
		b.WriteString(".\n")
	}
	if gc := ts.by[tsGCPause]; len(gc) > 0 {
		total := sumSeries(gc)
		st := pointStats(total)
		fmt.Fprintf(b, "- GC pause, share of time per pod: mean %s, peak %s at %s", fmtShare(st.mean), fmtShare(st.max), clock(st.maxAt))
		if len(gc) > 1 || gc[0].Label != "" {
			parts := []string{}
			for _, s := range gc {
				for _, pt := range s.Points {
					if int64(pt[0]) == st.maxAt && pt[1] > 0 {
						parts = append(parts, fmt.Sprintf("%s %s", orDefault(s.Label, "gc"), fmtShare(pt[1])))
					}
				}
			}
			if len(parts) > 0 {
				fmt.Fprintf(b, " (%s)", strings.Join(parts, ", "))
			}
		}
		b.WriteString(".\n")
	}
	if p := one(tsHeapUsed); len(p) > 0 {
		st := pointStats(p)
		fmt.Fprintf(b, "- Heap used, largest pod: peak %s at %s", fmtBytes(st.max), clock(st.maxAt))
		if lim := lastValue(one(tsHeapLimit)); lim > 0 {
			fmt.Fprintf(b, ", limit %s (peak %s of limit)", fmtBytes(lim), fmtShare(st.max/lim))
		}
		if c := one(tsHeapCommitted); len(c) > 0 {
			fmt.Fprintf(b, "; allocated heap peak %s", fmtBytes(pointStats(c).max))
		}
		b.WriteString(".\n")
	}
}

// formatContainerLines writes the CPU, throttling and memory lines.
func formatContainerLines(b *strings.Builder, ts timelineIndex, clock func(int64) string) {
	one := ts.one
	if p := one(tsCPUUsedMax); len(p) > 0 {
		st := pointStats(p)
		fmt.Fprintf(b, "- CPU: busiest pod peak %s at %s", fmtCores(st.max), clock(st.maxAt))
		if avg := one(tsCPUUsed); len(avg) > 0 {
			fmt.Fprintf(b, ", average pod mean %s", fmtCores(pointStats(avg).mean))
		}
		if req := lastValue(one(tsCPURequest)); req > 0 {
			fmt.Fprintf(b, "; request %s", fmtCores(req))
		}
		if lim := lastValue(one(tsCPULimit)); lim > 0 {
			fmt.Fprintf(b, "; limit %s (peak %s of limit)", fmtCores(lim), fmtShare(st.max/lim))
		} else {
			b.WriteString("; no CPU limit")
		}
		b.WriteString(".\n")
	}
	if p := one(tsCPUThrottled); len(p) > 0 {
		st := pointStats(p)
		fmt.Fprintf(b, "- CPU throttling, share of CFS periods throttled: all pods mean %s, peak %s at %s", fmtShare(st.mean), fmtShare(st.max), clock(st.maxAt))
		if pm := one(tsCPUThrottledMax); len(pm) > 0 {
			mx := pointStats(pm)
			fmt.Fprintf(b, "; most throttled pod peak %s at %s", fmtShare(mx.max), clock(mx.maxAt))
		}
		b.WriteString(".\n")
	}
	if p := one(tsMemoryUsedMax); len(p) > 0 {
		st := pointStats(p)
		fmt.Fprintf(b, "- Memory working set, largest pod: peak %s at %s", fmtBytes(st.max), clock(st.maxAt))
		if lim := lastValue(one(tsMemoryLimit)); lim > 0 {
			fmt.Fprintf(b, ", limit %s (peak %s of limit)", fmtBytes(lim), fmtShare(st.max/lim))
		} else {
			b.WriteString(", no memory limit")
		}
		if req := lastValue(one(tsMemoryRequest)); req > 0 {
			fmt.Fprintf(b, "; request %s", fmtBytes(req))
		}
		b.WriteString(".\n")
	}
}

func formatRestarts(restarts, ooms [][2]float64, clock func(int64) string, missing bool) string {
	if missing {
		return ""
	}
	oomAt := make(map[int64]float64, len(ooms))
	for _, p := range ooms {
		oomAt[int64(p[0])] = p[1]
	}
	var total, totalOOM float64
	var parts []string
	for _, p := range restarts {
		if p[1] <= 0 {
			continue
		}
		total += p[1]
		o := oomAt[int64(p[0])]
		totalOOM += o
		if len(parts) < maxTimelineRestarts {
			s := fmt.Sprintf("%s (%s", clock(int64(p[0])), fmtNum(p[1]))
			if o > 0 {
				s += fmt.Sprintf(", %s OOM", fmtNum(o))
			}
			parts = append(parts, s+")")
		}
	}
	if total == 0 {
		return "- Restarts: none.\n"
	}
	line := fmt.Sprintf("- Restarts: %s, no OOM kills; at %s", fmtNum(total), strings.Join(parts, ", "))
	if totalOOM > 0 {
		line = fmt.Sprintf("- Restarts: %s, %s of them OOM kills; at %s", fmtNum(total), fmtNum(totalOOM), strings.Join(parts, ", "))
	}
	if n := countPositive(restarts); n > maxTimelineRestarts {
		line += fmt.Sprintf(" and %d more intervals", n-maxTimelineRestarts)
	}
	return line + ".\n"
}

func formatReplicas(pods, current, minR, maxR [][2]float64, step int64, clock func(int64) string) string {
	if len(current) == 0 {
		if len(pods) == 0 {
			return ""
		}
		st := pointStats(pods)
		return fmt.Sprintf("- Running pods: %s; no autoscaler found.\n", fmtRange(st.min, st.max))
	}
	st := pointStats(current)
	line := fmt.Sprintf("- Replicas (autoscaler): %s", fmtRange(st.min, st.max))
	lo, hi := lastValue(minR), lastValue(maxR)
	if hi > 0 {
		line += fmt.Sprintf(", min %s, max %s", fmtNum(lo), fmtNum(hi))
		maxAt := make(map[int64]float64, len(maxR))
		for _, p := range maxR {
			maxAt[int64(p[0])] = p[1]
		}
		var runs [][2]int64
		for _, p := range current {
			t := int64(p[0])
			m, ok := maxAt[t]
			if !ok || p[1] < m {
				continue
			}
			if n := len(runs); n > 0 && t-runs[n-1][1] <= step {
				runs[n-1][1] = t
			} else {
				runs = append(runs, [2]int64{t, t})
			}
		}
		if len(runs) == 0 {
			line += "; never at max"
		} else {
			var at time.Duration
			parts := make([]string, 0, len(runs))
			for i, r := range runs {
				// Each point is the interval before it.
				at += time.Duration(r[1]-r[0]+step) * time.Second
				if i < maxTimelineRuns {
					parts = append(parts, fmt.Sprintf("%s to %s", clock(r[0]-step), clock(r[1])))
				}
			}
			line += fmt.Sprintf("; at max for %s (%s", at, strings.Join(parts, ", "))
			if len(runs) > maxTimelineRuns {
				line += fmt.Sprintf(" and %d more", len(runs)-maxTimelineRuns)
			}
			line += ")"
		}
	}
	return line + ".\n"
}

func formatDeploys(d DeploysResponse, clock func(int64) string) string {
	if containsString(d.Incomplete, "deploys") {
		return "- Deploys: unknown, the metrics store did not answer.\n"
	}
	if len(d.Deploys) == 0 {
		return "- Deploys: none (no new ReplicaSet in the window).\n"
	}
	list := d.Deploys
	earlier := 0
	if len(list) > maxTimelineDeploys {
		earlier = len(list) - maxTimelineDeploys
		list = list[earlier:]
	}
	parts := make([]string, 0, len(list))
	for _, dm := range list {
		s := fmt.Sprintf("%s %s", clock(dm.Time), dm.ReplicaSet)
		if dm.Version != "" {
			s += fmt.Sprintf(" (%s)", dm.Version)
		}
		parts = append(parts, s)
	}
	line := fmt.Sprintf("- Deploys (new ReplicaSets): %d", len(d.Deploys))
	if earlier > 0 {
		line += fmt.Sprintf(", the last %d", len(list))
	}
	return line + ": " + strings.Join(parts, ", ") + ".\n"
}

// timelineClock formats a unix time for the window: the time of day for a window within one
// day, else the date too.
func timelineClock(start, end time.Time) func(int64) string {
	layout := "15:04Z"
	if start.UTC().Format("2006-01-02") != end.UTC().Format("2006-01-02") {
		layout = "Jan 2 15:04Z"
	}
	return func(ts int64) string { return time.Unix(ts, 0).UTC().Format(layout) }
}

type timelineStats struct {
	min, max, mean, median float64
	maxAt                  int64
}

// pointStats summarises points; the peak is the first point with the largest value.
func pointStats(points [][2]float64) timelineStats {
	if len(points) == 0 {
		return timelineStats{}
	}
	st := timelineStats{min: points[0][1], max: points[0][1], maxAt: int64(points[0][0])}
	values := make([]float64, 0, len(points))
	var sum float64
	for _, p := range points {
		v := p[1]
		values = append(values, v)
		sum += v
		if v < st.min {
			st.min = v
		}
		if v > st.max {
			st.max, st.maxAt = v, int64(p[0])
		}
	}
	st.mean = sum / float64(len(points))
	sort.Float64s(values)
	st.median = values[len(values)/2]
	return st
}

// topPeaks returns up to n points with the largest values, each at least gap seconds from a
// larger one, largest first.
func topPeaks(points [][2]float64, n int, gap int64) [][2]float64 {
	sorted := append([][2]float64(nil), points...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i][1] > sorted[j][1] })
	var out [][2]float64
	for _, p := range sorted {
		if len(out) == n || p[1] <= 0 {
			break
		}
		near := false
		for _, o := range out {
			if d := int64(p[0]) - int64(o[0]); d < gap && d > -gap {
				near = true
				break
			}
		}
		if !near {
			out = append(out, p)
		}
	}
	return out
}

// sumSeries adds series point by point.
func sumSeries(series []TimelineSeries) [][2]float64 {
	sums := make(map[int64]float64)
	for _, s := range series {
		for _, p := range s.Points {
			sums[int64(p[0])] += p[1]
		}
	}
	out := make([][2]float64, 0, len(sums))
	for t, v := range sums {
		out = append(out, [2]float64{float64(t), v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

func lastValue(points [][2]float64) float64 {
	if len(points) == 0 {
		return 0
	}
	return points[len(points)-1][1]
}

func countPositive(points [][2]float64) int {
	n := 0
	for _, p := range points {
		if p[1] > 0 {
			n++
		}
	}
	return n
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func fmtSec(s float64) string { return fmtMs(s * 1000) }

func fmtShare(r float64) string {
	pct := r * 100
	if pct != 0 && math.Abs(pct) < 1 {
		return fmt.Sprintf("%.2g%%", pct)
	}
	return fmt.Sprintf("%.1f%%", pct)
}

func fmtCores(c float64) string { return fmt.Sprintf("%.3g cores", c) }

// fmtRange renders "2 to 6", or "2" when both ends are the same.
func fmtRange(lo, hi float64) string {
	if lo == hi {
		return fmtNum(lo)
	}
	return fmtNum(lo) + " to " + fmtNum(hi)
}

func fmtBytes(v float64) string {
	const unit = 1024.0
	if v < unit {
		return fmt.Sprintf("%.0f B", v)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	i := -1
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.2f %s", v, units[i])
}
