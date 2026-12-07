package plugin

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The runtime and infrastructure of a service over time: the charts in the Backend tab's
// "Runtime and infrastructure" section and the AI investigation's runtime_timeline tool.
// A few range queries answer all of it. Each joins several series ("legs") with `or` and
// tags every leg with a series label, so a page load costs few metrics-store query slots.

// timelineSeriesLabel tags each leg of a timeline query with its series key.
const timelineSeriesLabel = "apm_series"

// timelinePoints is about how many points a timeline series gets over the window.
const timelinePoints = 120

// timelineSteps are the resolutions a timeline picks from: the smallest that gives at most
// about timelinePoints points.
var timelineSteps = []time.Duration{
	30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute,
	30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

// Series keys of a runtime timeline. The frontend and the AI tool read them by these names.
const (
	tsEventLoopP99     = "eventLoopDelayP99"       // seconds, slowest pod
	tsEventLoopUtil    = "eventLoopUtilization"    // 0-1, average pod
	tsEventLoopUtilMax = "eventLoopUtilizationMax" // 0-1, busiest pod
	tsGCPause          = "gcPause"                 // share of time paused for GC, average per pod; label = GC kind
	tsHeapUsed         = "heapUsed"                // bytes, largest pod
	tsHeapCommitted    = "heapCommitted"           // bytes, largest pod (heap total / committed / from the OS)
	tsHeapLimit        = "heapLimit"               // bytes
	tsCPUUsed          = "cpuUsed"                 // cores, average pod
	tsCPUUsedMax       = "cpuUsedMax"              // cores, busiest pod
	tsCPURequest       = "cpuRequest"              // cores
	tsCPULimit         = "cpuLimit"                // cores
	tsCPUThrottled     = "cpuThrottled"            // share of CFS periods throttled, all pods
	tsCPUThrottledMax  = "cpuThrottledMax"         // same, most throttled pod
	tsMemoryUsed       = "memoryUsed"              // working set bytes, average pod
	tsMemoryUsedMax    = "memoryUsedMax"           // working set bytes, largest pod
	tsMemoryRequest    = "memoryRequest"           // bytes
	tsMemoryLimit      = "memoryLimit"             // bytes
	tsPods             = "pods"                    // running pods
	tsHPACurrent       = "hpaCurrent"              // autoscaler's current replicas
	tsHPAMin           = "hpaMin"                  // autoscaler minimum
	tsHPAMax           = "hpaMax"                  // autoscaler maximum
	tsRestarts         = "restarts"                // container restarts in the interval (OOM kills included)
	tsOOMKills         = "oomKills"                // restarts whose last termination reason was OOMKilled
)

// Sections of a timeline, for RuntimeTimeline.Incomplete.
const (
	timelineSectionRuntime  = "runtime"
	timelineSectionInfra    = "CPU, memory and replicas"
	timelineSectionRestarts = "restarts"
)

// RuntimeTimeline is a service's runtime and infrastructure over a window.
type RuntimeTimeline struct {
	From int64 `json:"from"` // unix seconds, the first point (aligned to Step)
	To   int64 `json:"to"`   // unix seconds, the last point
	Step int64 `json:"step"` // seconds between points; each point covers the interval before it
	// Runtime is the detected runtime ("nodejs", "jvm", "go"), empty when none.
	Runtime string           `json:"runtime,omitempty"`
	Series  []TimelineSeries `json:"series"`
	// Incomplete names the sections whose query the metrics store did not answer.
	Incomplete []string `json:"incomplete,omitempty"`
}

// uncacheable keeps a timeline with failed queries out of the response cache.
func (r RuntimeTimeline) uncacheable() bool { return len(r.Incomplete) > 0 }

// TimelineSeries is one series of a runtime timeline.
type TimelineSeries struct {
	Metric string `json:"metric"`
	// Label is the breakdown value when the metric is split (the GC kind for gcPause).
	Label string `json:"label,omitempty"`
	// Points are [unix seconds, value] pairs. Intervals without data have no point.
	Points [][2]float64 `json:"points"`
}

func (a *App) handleRuntimeTimeline(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	environment := parseEnvironment(req)
	if !requireServiceParam(w, service) {
		return
	}
	from, to := parseTimeRange(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("runtime-timeline", orgID, roundedUnix(from), roundedUnix(to), namespace, service, environment)
	a.writeCached(w, ck, "querying the runtime timeline failed", func() (any, error) {
		return a.runtimeTimeline(ctx, a.prom(ctx), namespace, service, environment, from, to), nil
	})
}

// timelineStep picks the resolution for a window: the smallest step giving at most about
// timelinePoints points.
func timelineStep(from, to time.Time) time.Duration {
	want := to.Sub(from) / timelinePoints
	for _, s := range timelineSteps {
		if s >= want {
			return s
		}
	}
	return timelineSteps[len(timelineSteps)-1]
}

// alignRange widens [from, to] to whole steps, so the metrics store can cache the result.
func alignRange(from, to time.Time, step time.Duration) (time.Time, time.Time) {
	s := int64(step.Seconds())
	if s <= 0 {
		return from, to
	}
	start := from.Unix() / s * s
	end := (to.Unix() + s - 1) / s * s
	if end <= start {
		end = start + s
	}
	return time.Unix(start, 0), time.Unix(end, 0)
}

// promDuration renders a duration as a PromQL range, in whole seconds.
func promDuration(d time.Duration) string {
	return fmt.Sprintf("%ds", int64(d.Seconds()))
}

// maxDuration returns the longer of two durations.
func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// timelineWindows are the range-vector windows of a timeline's queries.
type timelineWindows struct {
	gauge string // for *_over_time of gauges: one step, at least a minute
	rate  string // for rate(): one step, at least two minutes (a few scrapes)
}

func windowsFor(step time.Duration) timelineWindows {
	return timelineWindows{
		gauge: promDuration(maxDuration(step, time.Minute)),
		rate:  promDuration(maxDuration(step, 2*time.Minute)),
	}
}

// matchers joins the non-empty label matchers of a selector.
func matchers(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ", ")
}

// promRegexLiteral quotes s for a PromQL regex matcher inside a double-quoted string.
func promRegexLiteral(s string) string {
	return strings.ReplaceAll(regexp.QuoteMeta(s), `\`, `\\`)
}

// timelineLeg is one series of a timeline query.
type timelineLeg struct {
	key  string // the series key
	expr string // PromQL; keeps at most the breakdown label
	by   string // the breakdown label the expression keeps, if any
}

// joinLegs joins legs into one query with `or`, tagging each with its key.
func joinLegs(legs []timelineLeg) string {
	parts := make([]string, len(legs))
	for i, l := range legs {
		parts[i] = fmt.Sprintf(`label_replace(%s, "%s", "%s", "", "")`, l.expr, timelineSeriesLabel, l.key)
	}
	return strings.Join(parts, " or ")
}

// firstDiscovered returns the first of names the service emits, or "".
func firstDiscovered(discovered map[string]bool, names ...string) string {
	for _, n := range names {
		if n != "" && discovered[n] {
			return n
		}
	}
	return ""
}

// runtimeTimelineLegs builds the runtime legs for the metric families the service emits,
// and names the runtime. Node.js, JVM and Go have their own names; the series keys are shared
// so the charts read the same for every runtime.
func (a *App) runtimeTimelineLegs(discovered map[string]bool, f string, w timelineWindows) (string, []timelineLeg) {
	rt := a.otelCfg.Runtime
	runtime := ""
	var legs []timelineLeg
	add := func(key, by, format string, args ...any) {
		legs = append(legs, timelineLeg{key: key, expr: fmt.Sprintf(format, args...), by: by})
	}
	setRuntime := func(name string) {
		if runtime == "" {
			runtime = name
		}
	}

	n := rt.NodeJS
	if discovered[n.HeapUsed] || discovered[n.EventLoopP99] || discovered[n.VersionInfo] {
		setRuntime("nodejs")
		// Some exporters leave the unit suffix off.
		if m := firstDiscovered(discovered, n.EventLoopP99, strings.TrimSuffix(n.EventLoopP99, "_seconds")); m != "" {
			add(tsEventLoopP99, "", `max(max_over_time(%s{%s}[%s]))`, m, f, w.gauge)
		}
		if m := firstDiscovered(discovered, n.EventLoopUtil, strings.TrimSuffix(n.EventLoopUtil, "_ratio")); m != "" {
			add(tsEventLoopUtil, "", `avg(avg_over_time(%s{%s}[%s]))`, m, f, w.gauge)
			add(tsEventLoopUtilMax, "", `max(max_over_time(%s{%s}[%s]))`, m, f, w.gauge)
		}
		if discovered[n.GCDuration+"_sum"] {
			add(tsGCPause, n.KindLabel, `sum by (%s) (rate(%s_sum{%s}[%s])) / scalar(count(count by (instance) (%s_count{%s})))`,
				n.KindLabel, n.GCDuration, f, w.rate, n.GCDuration, f)
		}
		if discovered[n.HeapUsed] {
			add(tsHeapUsed, "", `max(max_over_time(%s{%s}[%s]))`, n.HeapUsed, f, w.gauge)
		}
		if discovered[n.HeapTotal] {
			add(tsHeapCommitted, "", `max(max_over_time(%s{%s}[%s]))`, n.HeapTotal, f, w.gauge)
		}
		if discovered[n.HeapLimit] {
			add(tsHeapLimit, "", `max(max_over_time(%s{%s}[%s]))`, n.HeapLimit, f, w.gauge)
		}
	}

	j := rt.JVM
	if discovered[j.MemoryUsed] || discovered[j.ThreadsLive] || discovered[j.Info] {
		setRuntime("jvm")
		heap := fmt.Sprintf(`%s, %s="heap"`, f, j.AreaLabel)
		if discovered[j.GCDuration+"_sum"] {
			add(tsGCPause, j.GCLabel, `sum by (%s) (rate(%s_sum{%s}[%s])) / scalar(count(count by (instance) (%s{%s})))`,
				j.GCLabel, j.GCDuration, f, w.rate, j.MemoryUsed, heap)
		}
		// Heap pools summed per pod, then the largest pod. A pool without a maximum reports -1.
		if discovered[j.MemoryUsed] {
			add(tsHeapUsed, "", `max(sum by (instance) (max_over_time(%s{%s}[%s])))`, j.MemoryUsed, heap, w.gauge)
		}
		if discovered[j.MemoryCommitted] {
			add(tsHeapCommitted, "", `max(sum by (instance) (max_over_time(%s{%s}[%s])))`, j.MemoryCommitted, heap, w.gauge)
		}
		if discovered[j.MemoryMax] {
			add(tsHeapLimit, "", `max(sum by (instance) (max_over_time(%s{%s}[%s]) > 0))`, j.MemoryMax, heap, w.gauge)
		}
	}

	g := rt.Go
	if discovered[g.Goroutines] || discovered[g.MemAlloc] {
		setRuntime("go")
		if discovered[g.GCDuration+"_sum"] {
			add(tsGCPause, "", `sum(rate(%s_sum{%s}[%s])) / scalar(count(count by (instance) (%s{%s})))`,
				g.GCDuration, f, w.rate, g.Goroutines, f)
		}
		if discovered[g.MemAlloc] {
			add(tsHeapUsed, "", `max(max_over_time(%s{%s}[%s]))`, g.MemAlloc, f, w.gauge)
		}
		if discovered[g.MemSys] {
			add(tsHeapCommitted, "", `max(max_over_time(%s{%s}[%s]))`, g.MemSys, f, w.gauge)
		}
	}
	return runtime, legs
}

// infraTimelineLegs builds the container and replica legs: cAdvisor and kube-state-metrics,
// selected like the Runtime tab's container card (container=service, namespace).
func (a *App) infraTimelineLegs(service, namespace string, w timelineWindows) []timelineLeg {
	c := a.otelCfg.Runtime.Container
	k := a.otelCfg.Runtime.Kube
	nsLabel := a.otelCfg.Runtime.Labels.Namespace
	ctr := a.otelCfg.ContainerFilter(service, namespace)
	res := func(kind string) string { return fmt.Sprintf(`%s, %s="%s"`, ctr, c.ResourceLabel, kind) }

	var nsMatcher string
	if namespace != "" {
		nsMatcher = fmt.Sprintf(`%s="%s"`, nsLabel, namespace)
	}
	// The autoscaler that scales the workload, whatever it is called.
	hpa := fmt.Sprintf(`max by (%s, horizontalpodautoscaler) (%s{%s})`,
		nsLabel, k.HPAInfo, matchers(nsMatcher, fmt.Sprintf(`scaletargetref_name="%s"`, service)))
	hpaLeg := func(key, metric string) timelineLeg {
		return timelineLeg{key: key, expr: fmt.Sprintf(`max(max by (%s, horizontalpodautoscaler) (%s{%s}) * on (%s, horizontalpodautoscaler) %s)`,
			nsLabel, metric, nsMatcher, nsLabel, hpa)}
	}

	return []timelineLeg{
		{key: tsCPUUsed, expr: fmt.Sprintf(`avg(rate(%s{%s}[%s]))`, c.CPUUsage, ctr, w.rate)},
		{key: tsCPUUsedMax, expr: fmt.Sprintf(`max(rate(%s{%s}[%s]))`, c.CPUUsage, ctr, w.rate)},
		{key: tsCPURequest, expr: fmt.Sprintf(`max(%s{%s})`, c.ResourceReqs, res("cpu"))},
		{key: tsCPULimit, expr: fmt.Sprintf(`max(%s{%s})`, c.ResourceLimits, res("cpu"))},
		{key: tsCPUThrottled, expr: fmt.Sprintf(`sum(rate(%s{%s}[%s])) / sum(rate(%s{%s}[%s]))`,
			k.CPUThrottledPeriods, ctr, w.rate, k.CPUPeriods, ctr, w.rate)},
		{key: tsCPUThrottledMax, expr: fmt.Sprintf(`max(rate(%s{%s}[%s]) / rate(%s{%s}[%s]))`,
			k.CPUThrottledPeriods, ctr, w.rate, k.CPUPeriods, ctr, w.rate)},
		{key: tsMemoryUsed, expr: fmt.Sprintf(`avg(avg_over_time(%s{%s}[%s]))`, k.MemoryWorkingSet, ctr, w.gauge)},
		{key: tsMemoryUsedMax, expr: fmt.Sprintf(`max(max_over_time(%s{%s}[%s]))`, k.MemoryWorkingSet, ctr, w.gauge)},
		{key: tsMemoryRequest, expr: fmt.Sprintf(`max(%s{%s})`, c.ResourceReqs, res("memory"))},
		{key: tsMemoryLimit, expr: fmt.Sprintf(`max(%s{%s})`, c.ResourceLimits, res("memory"))},
		{key: tsPods, expr: fmt.Sprintf(`count(max by (pod) (%s{%s}) == 1)`, k.ContainerRunning, ctr)},
		hpaLeg(tsHPACurrent, k.HPACurrent),
		hpaLeg(tsHPAMin, k.HPAMin),
		hpaLeg(tsHPAMax, k.HPAMax),
	}
}

// restartTimelineLegs counts restarts per interval, and the OOM kills among them: restarts of
// containers whose last termination reason was OOMKilled. window is the query's own step.
func (a *App) restartTimelineLegs(service, namespace string, window time.Duration) []timelineLeg {
	c := a.otelCfg.Runtime.Container
	k := a.otelCfg.Runtime.Kube
	ctr := a.otelCfg.ContainerFilter(service, namespace)
	nsLabel := a.otelCfg.Runtime.Labels.Namespace
	by := fmt.Sprintf("%s, pod, %s", nsLabel, c.ContainerLabel)
	win := promDuration(window)
	return []timelineLeg{
		{key: tsRestarts, expr: fmt.Sprintf(`sum(increase(%s{%s}[%s]))`, c.Restarts, ctr, win)},
		{key: tsOOMKills, expr: fmt.Sprintf(
			`sum(max by (%s) (increase(%s{%s}[%s])) * on (%s) max by (%s) (%s{%s, reason="%s"}))`,
			by, c.Restarts, ctr, win, by, by, k.LastTerminatedReason, ctr, k.OOMKilledReason)},
	}
}

// restartStep is the restart query's step: increase() needs a few scrapes per interval, and the
// intervals must not overlap or a restart counts twice.
func restartStep(step time.Duration) time.Duration {
	return maxDuration(step, 2*time.Minute)
}

// runtimeTimeline queries a service's runtime and infrastructure over [from, to]: one discovery
// query and three range queries, in parallel.
func (a *App) runtimeTimeline(ctx context.Context, client *queries.PrometheusClient, namespace, service, environment string, from, to time.Time) RuntimeTimeline {
	step := timelineStep(from, to)
	start, end := alignRange(from, to, step)
	tl := RuntimeTimeline{From: start.Unix(), To: end.Unix(), Step: int64(step.Seconds()), Series: []TimelineSeries{}}
	if client == nil {
		return tl
	}
	logger := log.DefaultLogger.With("handler", "runtime-timeline")
	w := windowsFor(step)

	var mu sync.Mutex
	run := func(section string, legs []timelineLeg, qStart, qEnd time.Time, qStep time.Duration) {
		if len(legs) == 0 {
			return
		}
		results, err := client.RangeQuery(ctx, joinLegs(legs), qStart, qEnd, qStep)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			logger.Warn("runtime timeline query failed", "section", section, "error", err)
			tl.Incomplete = append(tl.Incomplete, section)
			return
		}
		tl.Series = append(tl.Series, parseTimelineSeries(results, legs)...)
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		svcFilter := a.otelCfg.RuntimeFilter(service, namespace)
		if environment != "" {
			svcFilter += fmt.Sprintf(`, %s="%s"`, a.otelCfg.Labels.DeploymentEnv, environment)
		}
		discovered, err := discoverRuntimeMetrics(ctx, client, svcFilter, to)
		if err != nil {
			logger.Warn("runtime discovery query failed", "error", err)
			mu.Lock()
			tl.Incomplete = append(tl.Incomplete, timelineSectionRuntime)
			mu.Unlock()
			return
		}
		runtime, legs := a.runtimeTimelineLegs(discovered, svcFilter, w)
		mu.Lock()
		tl.Runtime = runtime
		mu.Unlock()
		run(timelineSectionRuntime, legs, start, end, step)
	}()
	go func() {
		defer wg.Done()
		run(timelineSectionInfra, a.infraTimelineLegs(service, namespace, w), start, end, step)
	}()
	go func() {
		defer wg.Done()
		rs := restartStep(step)
		rStart, rEnd := alignRange(from, to, rs)
		run(timelineSectionRestarts, a.restartTimelineLegs(service, namespace, rs), rStart, rEnd, rs)
	}()
	wg.Wait()

	sort.Slice(tl.Series, func(i, j int) bool {
		if tl.Series[i].Metric != tl.Series[j].Metric {
			return tl.Series[i].Metric < tl.Series[j].Metric
		}
		return tl.Series[i].Label < tl.Series[j].Label
	})
	sort.Strings(tl.Incomplete)
	return tl
}

// countSeries are counts: increase() extrapolates (1.01 restarts), so they are rounded.
var countSeries = map[string]bool{tsRestarts: true, tsOOMKills: true}

// parseTimelineSeries turns a joined query's result into series, by the series label each leg
// carries. NaN and infinite values (a ratio over no data) are left out.
func parseTimelineSeries(results []queries.PromResult, legs []timelineLeg) []TimelineSeries {
	byLabel := make(map[string]string, len(legs))
	for _, l := range legs {
		byLabel[l.key] = l.by
	}
	out := make([]TimelineSeries, 0, len(results))
	for _, r := range results {
		key := r.Metric[timelineSeriesLabel]
		by, known := byLabel[key]
		if !known {
			continue
		}
		s := TimelineSeries{Metric: key, Points: make([][2]float64, 0, len(r.Values))}
		if by != "" {
			s.Label = r.Metric[by]
		}
		for _, v := range r.Values {
			f := v.Float()
			if !isValidMetricValue(f) {
				continue
			}
			if countSeries[key] {
				f = math.Round(f)
			} else {
				f = roundSignificant(f, 4)
			}
			s.Points = append(s.Points, [2]float64{float64(v.Timestamp()), f})
		}
		if len(s.Points) > 0 {
			out = append(out, s)
		}
	}
	return out
}

// roundSignificant rounds a fraction to n significant digits: charts need no more, and the
// response stays small. Values of 1000 and more (bytes, counts) are only rounded to integers,
// so a 512 MiB limit stays exact.
func roundSignificant(f float64, n int) float64 {
	if f == 0 || !isValidMetricValue(f) {
		return f
	}
	if math.Abs(f) >= 1000 {
		return math.Round(f)
	}
	pow := math.Pow(10, float64(n)-math.Ceil(math.Log10(math.Abs(f))))
	return math.Round(f*pow) / pow
}
