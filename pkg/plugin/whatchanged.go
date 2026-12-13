package plugin

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// What changed: every kind of change around a service (or across a namespace) in a window,
// like an APM tool's change tracking. Deploys and config-only rollouts, Argo Rollouts state,
// autoscaling, container restarts with their reason, node drains and replacements, evictions,
// Kubernetes Warning events, ConfigMap edits and Argo CD syncs. Everything comes from data the
// cluster already exports (kube-state-metrics, the Argo controllers' metrics, an event stream
// in Loki); each source is optional and found on its own, so a cluster with only ReplicaSets
// still gets its deploys.
//
// A handful of range queries answer it, run in parallel: the workload's own series, the
// cluster's nodes, the namespace's ConfigMaps and Argo CD apps, the deploys, and the Warning
// events. Changes between two points of a query are placed at the later point, with Approx set
// to the step; changes with a timestamp of their own (a ReplicaSet's creation, a container's
// last termination, an event) are exact.

// Change kinds. The frontend's legend and the AI tool read them by these names.
const (
	changeKindDeploy   = "deploy"   // a new ReplicaSet with a new image
	changeKindConfig   = "config"   // a new ReplicaSet with the same image, or a ConfigMap edit
	changeKindRollout  = "rollout"  // Argo Rollouts phase: progressing, paused, aborted, completed
	changeKindScaling  = "scaling"  // the autoscaler's (or the spec's) replica count
	changeKindRestart  = "restart"  // container restarts and containers that cannot start
	changeKindNode     = "node"     // cordons, nodes added or removed, node taints, evictions
	changeKindEvent    = "event"    // Kubernetes Warning events (Loki)
	changeKindSync     = "sync"     // Argo CD syncs and app health
	changeKindSecurity = "security" // Falco runtime events of warning priority and above (Loki)
)

// Change scopes: whose object changed.
const (
	changeScopeService   = "service"   // the service's own workload
	changeScopeNode      = "node"      // a node the service's (or namespace's) pods ran on
	changeScopeNamespace = "namespace" // something else in the namespace
)

const (
	changeSeverityInfo     = "info"
	changeSeverityWarning  = "warning"
	changeSeverityCritical = "critical"
)

// ChangeEvent is one change.
type ChangeEvent struct {
	// Time is when it happened (unix seconds). With Approx, the change happened in the Approx
	// seconds up to Time: it was seen between two points of a query.
	Time   int64  `json:"time"`
	Approx int64  `json:"approx,omitempty"`
	Kind   string `json:"kind"`
	Scope  string `json:"scope"`
	// Workload is the Deployment, Rollout or app the change belongs to, when known.
	Workload string `json:"workload,omitempty"`
	// Object is what changed: a pod, ReplicaSet, node, ConfigMap or Argo CD app.
	Object   string `json:"object,omitempty"`
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"`
	Severity string `json:"severity"`
	// Count is how many of the same change one entry stands for (restarts, repeated events).
	Count int `json:"count,omitempty"`
	// Source is the data it came from: replicasets, kube-state-metrics, argo-rollouts, argocd or
	// kubernetes-events. Deploy markers draw the replicasets ones.
	Source string `json:"source"`
	// Version is a deploy's version (its image tag).
	Version string `json:"version,omitempty"`
	// Faulty is set on the deploy that looks like it broke the service (faultydeploys.go).
	Faulty *FaultyDeploy `json:"faulty,omitempty"`
}

// Change sources.
const (
	changeSourceReplicaSets = "replicasets"
	changeSourceKSM         = "kube-state-metrics"
	changeSourceRollouts    = "argo-rollouts"
	changeSourceArgoCD      = "argocd"
	changeSourceEvents      = "kubernetes-events"
	changeSourceFalco       = "falco"
)

// ChangeSource says whether the data behind one kind of change exists.
type ChangeSource struct {
	Kind      string `json:"kind"`
	Available bool   `json:"available"`
	// Source names the data ("kube-state-metrics", "Argo CD metrics", ...).
	Source string `json:"source"`
	// Note says what is missing or approximate.
	Note string `json:"note,omitempty"`
}

// ChangesResponse is what changed in a window.
type ChangesResponse struct {
	From int64 `json:"from"` // unix seconds
	To   int64 `json:"to"`
	// Step is the resolution changes between query points are placed at (seconds).
	Step int64 `json:"step"`
	// Changes, oldest first.
	Changes []ChangeEvent  `json:"changes"`
	Sources []ChangeSource `json:"sources"`
	// Incomplete names the sources whose query failed: their changes are missing, not absent.
	Incomplete []string `json:"incomplete,omitempty"`
	// EventsTruncated is set when there were more Warning events than the list holds (the
	// newest are kept).
	EventsTruncated bool `json:"eventsTruncated,omitempty"`
	// EventsFrom (unix seconds) is set when Warning events were read for only the end of a long
	// window, from then on.
	EventsFrom int64 `json:"eventsFrom,omitempty"`
}

func (r ChangesResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

const (
	// changePoints is about how many points a change query takes over the window.
	changePoints = 240
	// changeMaxEvents caps the list; the newest are kept.
	changeMaxEvents = 500
	// changeMetricsSettled: metrics older than this no longer change (scrapes and ingestion
	// land well within it), so a query's answer about them may be kept.
	changeMetricsSettled = 10 * time.Minute
	// changeRangeKeep is how long a settled part of a change query is kept.
	changeRangeKeep = 2 * time.Hour
	// changeDetectKeep is how long the list of available sources is kept.
	changeDetectKeep = 10 * time.Minute
	// changeTimeout bounds one change query.
	changeTimeout = 25 * time.Second
	// changeEventsReach is how much of a window Warning events are read for (its end): a log scan
	// costs by the bytes in the window, and a month of events is hundreds of megabytes.
	changeEventsReach = 7 * 24 * time.Hour
)

// changeSteps are the resolutions a change query picks from: each divides the next whole hour
// (or a multiple of it), so the settled part of a query can be cut on whole chunks.
var changeSteps = []time.Duration{
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour,
}

// changeEventStep picks the resolution for a window: the smallest step giving at most about
// changePoints points.
func changeEventStep(from, to time.Time) time.Duration {
	want := to.Sub(from) / changePoints
	for _, s := range changeSteps {
		if s >= want {
			return s
		}
	}
	return changeSteps[len(changeSteps)-1]
}

// changeTarget is whose changes to list: a service in a namespace, or the whole namespace.
type changeTarget struct {
	namespace string
	service   string // "" for the whole namespace
}

func (t changeTarget) wholeNamespace() bool { return t.service == "" }

func (a *App) handleServiceChangeEvents(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	a.writeChangeEvents(ctx, w, req, changeTarget{namespace: namespace, service: service})
}

func (a *App) handleNamespaceChangeEvents(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace := queries.ParseNamespace(req.PathValue("namespace"))
	if namespace == "" {
		http.Error(w, `{"error":"missing or invalid namespace"}`, http.StatusBadRequest)
		return
	}
	a.writeChangeEvents(ctx, w, req, changeTarget{namespace: namespace})
}

func (a *App) writeChangeEvents(ctx context.Context, w http.ResponseWriter, req *http.Request, t changeTarget) {
	from, to := parseTimeRange(req)
	if !to.After(from) {
		http.Error(w, `{"error":"from must be before to"}`, http.StatusBadRequest)
		return
	}
	environment := parseEnvironment(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("change-events", orgID, roundedUnix(from), roundedUnix(to), t.namespace, t.service, environment)
	a.writeCached(ctx, w, ck, "querying what changed failed", func(ctx context.Context) (any, error) {
		src := changeEventSources{prom: a.prom(ctx), loki: a.changeLoki(req.Header, a.resolveServiceToken(ctx), environment),
			runtime: a.cachedOrDetectCapabilities(ctx).Security.RuntimeEvents}
		return a.changeEvents(ctx, src, t, environment, from, to), nil
	})
}

// changeEventSources are the datasources the change list reads.
type changeEventSources struct {
	prom *queries.PrometheusClient
	loki *lokiSource // nil without a logs datasource
	// runtime says the logs datasource holds Falco events.
	runtime bool
}

// changeLoki is the logs datasource with the caller's auth, or nil without one.
func (a *App) changeLoki(headers http.Header, token, environment string) *lokiSource {
	base := a.lokiURL(environment)
	if base == "" {
		return nil
	}
	return &lokiSource{base: base, headers: headers, token: token}
}

// changeEvents lists what changed for t in [from, to]: detection, then every available source in
// parallel. A whole answer about a settled window is kept.
func (a *App) changeEvents(ctx context.Context, src changeEventSources, t changeTarget, environment string, from, to time.Time) ChangesResponse {
	step := changeEventStep(from, to)
	start, end := alignRange(from, to, step)
	resp := ChangesResponse{From: from.Unix(), To: to.Unix(), Step: int64(step.Seconds()), Changes: []ChangeEvent{}}
	if src.prom == nil {
		resp.Sources = append(a.changeSourceReport(changeAvailability{}, nil), runtimeChangeSource(false))
		return resp
	}
	settled := to.Before(time.Now().Add(-changeMetricsSettled))
	key := ""
	if settled {
		key = strings.Join([]string{changeStoreKey(ctx, src.prom), lokiIdentity(src.loki), t.namespace, t.service, environment,
			strconv.FormatInt(from.Unix(), 10), strconv.FormatInt(to.Unix(), 10)}, "|")
		if r, ok := changeEventAnswers.get(key); ok {
			return r
		}
	}

	avail := a.detectChangeSources(ctx, src.prom)
	var stream *k8sEventStream
	if src.loki != nil {
		stream = a.detectEventStream(ctx, src.loki)
	}
	resp.Sources = append(a.changeSourceReport(avail, stream), runtimeChangeSource(src.runtime && src.loki != nil))

	logger := log.DefaultLogger.With("handler", "change-events")
	var mu sync.Mutex
	var all []ChangeEvent
	fail := func(source string, err error) {
		logger.Warn("change query failed", "source", source, "error", err)
		mu.Lock()
		resp.Incomplete = append(resp.Incomplete, source)
		mu.Unlock()
	}
	add := func(evs []ChangeEvent) {
		mu.Lock()
		all = append(all, evs...)
		mu.Unlock()
	}
	q := changeQuery{prom: src.prom, start: start, end: end, step: step, from: from, to: to}
	// Without a namespace only the deploys can be told apart (a service's pods, nodes, events
	// and ConfigMaps are found through its namespace).
	scoped := t.namespace != ""

	// The workload's series and the cluster's nodes are joined: node changes count for the nodes
	// the pods ran on. Both run in parallel and are joined once both are back.
	var workload, nodes changeSeries
	var workloadErr, nodesErr error
	var wg sync.WaitGroup
	run := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
	}
	if legs := a.workloadChangeLegs(t, step, avail); scoped && len(legs) > 0 {
		run(func() { workload, workloadErr = q.run(ctx, legs) })
	}
	if legs := a.nodeChangeLegs(step, avail); scoped && len(legs) > 0 {
		run(func() { nodes, nodesErr = q.run(ctx, legs) })
	}
	if legs := a.namespaceChangeLegs(t, step, avail); scoped && len(legs) > 0 {
		run(func() {
			s, err := q.run(ctx, legs)
			if err != nil {
				fail("ConfigMaps and Argo CD", err)
				return
			}
			add(a.namespaceChanges(t, s, step, from, to, start.Unix()))
		})
	}
	if avail.has(a.otelCfg.Runtime.Kube.ReplicaSetCreated) {
		run(func() {
			evs, err := a.deployChanges(ctx, src.prom, t, from, to)
			if err != nil {
				fail("deploys", err)
				return
			}
			add(evs)
		})
	}
	if src.runtime && src.loki != nil && scoped {
		rtFrom := from
		if to.Sub(from) > changeEventsReach {
			rtFrom = to.Add(-changeEventsReach)
		}
		run(func() {
			rt, err := runtimeEvents(ctx, src.loki, runtimeTarget{namespace: t.namespace, service: t.service,
				cluster: a.clusterMatchers(environment), urgentOnly: true}, rtFrom, to)
			if err != nil {
				fail("Falco events", err)
				return
			}
			scope := changeScopeService
			if t.wholeNamespace() {
				scope = changeScopeNamespace
			}
			add(runtimeChanges(rt, t.service, scope))
		})
	}
	if stream != nil && scoped {
		eventsFrom := from
		if to.Sub(from) > changeEventsReach {
			eventsFrom = to.Add(-changeEventsReach)
			resp.EventsFrom = eventsFrom.Unix()
		}
		run(func() {
			evs, truncated, err := a.warningEvents(ctx, src.loki, stream, t, environment, eventsFrom, to)
			if err != nil {
				fail("Kubernetes events", err)
				return
			}
			add(evs)
			if truncated {
				mu.Lock()
				resp.EventsTruncated = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	if workloadErr != nil {
		fail("workload", workloadErr)
	} else {
		add(a.workloadChanges(t, workload, step, start.Unix()))
	}
	if nodesErr != nil {
		fail("nodes", nodesErr)
	} else if workloadErr == nil {
		add(a.nodeChanges(nodes, nodesOf(workload, a.otelCfg.Runtime.Kube.NodeLabel), step, from, to, start.Unix()))
	}

	resp.Changes = finishChanges(all, from, to, end, time.Now())
	if !t.wholeNamespace() && hasDeploy(resp.Changes) {
		calls := a.cachedOrDetectCapabilities(ctx).SpanMetrics.CallsMetric
		if found, err := a.faultyDeploys(ctx, src.prom, calls, environment, to); err == nil {
			markFaultyDeploy(resp.Changes, found.Deploys, t, to)
		} else {
			fail("faulty-deploys", err)
		}
	}
	sort.Strings(resp.Incomplete)
	if settled && !resp.uncacheable() {
		changeEventAnswers.set(key, resp, changeRangeKeep)
	}
	return resp
}

var (
	// changeEventAnswers keeps whole answers about settled windows.
	changeEventAnswers = newChangeMemo[ChangesResponse]()
	// changeRangeAnswers keeps the settled part of change queries.
	changeRangeAnswers = newChangeMemo[[]queries.PromResult]()
	// changeSourceAnswers keeps the metric names a store has, per store.
	changeSourceAnswers = newChangeMemo[changeAvailability]()
)

// changeStoreKey names a metrics store and the org reading it, for the change memos: a
// datasource's proxy URL names it by uid, and a uid is only unique within one org.
func changeStoreKey(ctx context.Context, prom *queries.PrometheusClient) string {
	return prom.Identity() + "|" + httpHeaders(ctx).Get("X-Grafana-Org-Id")
}

// lokiIdentity names a logs datasource and the org reading it (see changeStoreKey).
func lokiIdentity(l *lokiSource) string {
	if l == nil {
		return ""
	}
	return l.base + "|" + l.headers.Get("X-Grafana-Org-Id")
}

// finishChanges keeps the changes in [from, to], oldest first, at most changeMaxEvents (the
// newest). alignRange puts the queries' last point (end) on the step after to. For a window
// ending now (endsAboutNow) while that point is still at or after now, it has seen no data past
// to yet, so a change seen there happened before to: it is kept, at to, with Approx cut to the
// part of the step inside the window. Otherwise the point also covers data after to (from
// (to, end], or (to, now] for a window that ended minutes ago in the same step), and a change
// seen there may be after the window: it is dropped. Pure.
func finishChanges(all []ChangeEvent, from, to, end, now time.Time) []ChangeEvent {
	snapLast := endsAboutNow(to, now) && !end.Before(now)
	out := make([]ChangeEvent, 0, len(all))
	for _, e := range all {
		if snapLast && e.Approx > 0 && e.Time > to.Unix() && e.Time-e.Approx < to.Unix() {
			e.Approx = to.Unix() - (e.Time - e.Approx)
			e.Time = to.Unix()
		}
		if e.Time < from.Unix() || e.Time > to.Unix() {
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time < out[j].Time
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Object < out[j].Object
	})
	if len(out) > changeMaxEvents {
		out = out[len(out)-changeMaxEvents:]
	}
	return out
}

// --- Detection -------------------------------------------------------------------------------

// changeAvailability is the set of change metrics a store has.
type changeAvailability map[string]bool

func (c changeAvailability) has(metric string) bool { return metric != "" && c[metric] }

// changeMetricNames are the metrics detection looks for.
func (a *App) changeMetricNames() []string {
	k := a.otelCfg.Runtime.Kube
	c := a.otelCfg.Runtime.Container
	r := a.otelCfg.Runtime.Argo
	return []string{
		k.ReplicaSetCreated, c.Restarts, k.LastTerminatedTimestamp, k.LastTerminatedReason, k.LastTerminatedExitCode,
		k.WaitingReason, k.PodDisruptionReason, k.PodInfo, k.HPAInfo, k.HPADesired, k.HPACurrent, c.DesiredReplicas,
		k.NodeInfo, k.NodeCreated, k.NodeUnschedulable, k.NodeTaint, k.ConfigMapVersion, k.ConfigMapCreated,
		r.RolloutPhase, r.RolloutDesired, r.AppInfo, r.AppSync,
	}
}

// changeDetectQuery names which of the change metrics have series now.
func (a *App) changeDetectQuery() string {
	names := a.changeMetricNames()
	quoted := make([]string, 0, len(names))
	for _, n := range names {
		if n != "" {
			quoted = append(quoted, promRegexLiteral(n))
		}
	}
	return fmt.Sprintf(`group by (__name__) ({__name__=~"%s"})`, strings.Join(quoted, "|"))
}

// detectChangeSources finds the change metrics the store has, kept for a while per store. A
// failed probe reads as every metric present: the queries then say themselves what is missing.
func (a *App) detectChangeSources(ctx context.Context, prom *queries.PrometheusClient) changeAvailability {
	avail, err := changeSourceAnswers.do(ctx, changeStoreKey(ctx, prom), changeDetectKeep, func(ctx context.Context) (changeAvailability, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		res, err := prom.InstantQuery(ctx, a.changeDetectQuery(), time.Now())
		if err != nil {
			return nil, err
		}
		out := changeAvailability{}
		for _, r := range res {
			out[r.Metric["__name__"]] = true
		}
		a.impliedChangeMetrics(out)
		return out, nil
	})
	if err != nil {
		log.DefaultLogger.Warn("change source detection failed", "error", err)
		all := changeAvailability{}
		for _, n := range a.changeMetricNames() {
			all[n] = true
		}
		return all
	}
	return avail
}

// impliedChangeMetrics marks the metrics that exist only while something is happening (a
// container waiting, a pod being evicted, a container that has terminated) as present when their
// exporter is: probed at one instant they are often absent, and their legs cost nothing when so.
func (a *App) impliedChangeMetrics(avail changeAvailability) {
	k := a.otelCfg.Runtime.Kube
	if avail.has(k.PodInfo) {
		avail[k.WaitingReason] = true
		avail[k.PodDisruptionReason] = true
	}
	if avail.has(a.otelCfg.Runtime.Container.Restarts) {
		avail[k.LastTerminatedTimestamp] = true
		avail[k.LastTerminatedReason] = true
		avail[k.LastTerminatedExitCode] = true
	}
}

// changeSourceReport says, per kind, whether its data exists and what it cannot tell.
func (a *App) changeSourceReport(avail changeAvailability, stream *k8sEventStream) []ChangeSource {
	k, c, r := a.otelCfg.Runtime.Kube, a.otelCfg.Runtime.Container, a.otelCfg.Runtime.Argo
	has := func(names ...string) bool {
		for _, n := range names {
			if avail.has(n) {
				return true
			}
		}
		return false
	}
	out := []ChangeSource{
		{Kind: changeKindDeploy, Available: has(k.ReplicaSetCreated), Source: "kube-state-metrics (ReplicaSets)",
			Note: "A deploy is a new ReplicaSet of the workload; the version is its image tag."},
		{Kind: changeKindConfig, Available: has(k.ReplicaSetCreated, k.ConfigMapVersion), Source: "kube-state-metrics (ReplicaSets, ConfigMaps)",
			Note: "A new ReplicaSet with the same image is an env, config or spec change. ConfigMap edits need " +
				k.ConfigMapVersion + ". Secret changes are not in the metrics."},
		{Kind: changeKindRollout, Available: has(r.RolloutPhase), Source: "Argo Rollouts metrics"},
		{Kind: changeKindScaling, Available: has(k.HPADesired, k.HPACurrent, c.DesiredReplicas, r.RolloutDesired),
			Source: "kube-state-metrics (autoscalers, replicas)"},
		{Kind: changeKindRestart, Available: has(c.Restarts), Source: "kube-state-metrics (containers)"},
		{Kind: changeKindNode, Available: has(k.NodeInfo, k.NodeUnschedulable, k.PodDisruptionReason),
			Source: "kube-state-metrics (nodes, pod disruptions)"},
		{Kind: changeKindEvent, Source: "Kubernetes events in Loki"},
		{Kind: changeKindSync, Available: has(r.AppSync), Source: "Argo CD metrics",
			Note: "Argo CD's metrics carry no revision or commit, so a sync is not tied to a commit."},
	}
	for i := range out {
		if out[i].Kind == changeKindEvent {
			if stream != nil {
				out[i].Available = true
				out[i].Source = fmt.Sprintf("Kubernetes events in Loki (%s)", stream.selector)
				out[i].Note = "Warning events only."
			} else {
				out[i].Note = "No Kubernetes event stream found in Loki."
			}
		}
		if !out[i].Available && out[i].Note == "" {
			out[i].Note = "Not in the metrics store."
		}
	}
	return out
}

// --- Queries ---------------------------------------------------------------------------------

// changeSeries is a change query's answer: each leg's series by key.
type changeSeries map[string][]queries.PromResult

// changeQuery runs change legs over one window.
type changeQuery struct {
	prom       *queries.PrometheusClient
	start, end time.Time // aligned to step
	step       time.Duration
	from, to   time.Time
}

// run joins legs into one range query and splits the answer by leg.
func (q changeQuery) run(ctx context.Context, legs []timelineLeg) (changeSeries, error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	res, err := settledRangeQuery(ctx, q.prom, joinLegs(legs), q.start, q.end, q.step, time.Now())
	if err != nil {
		return nil, err
	}
	out := changeSeries{}
	for _, r := range res {
		key := r.Metric[timelineSeriesLabel]
		if key == "" {
			continue
		}
		// The settled part of the answer is kept and handed to later calls: copy, never edit it.
		labels := make(map[string]string, len(r.Metric))
		for k, v := range r.Metric {
			if k != timelineSeriesLabel {
				labels[k] = v
			}
		}
		r.Metric = labels
		r.Values = append([]queries.PromValue(nil), r.Values...)
		out[key] = append(out[key], r)
	}
	return out, nil
}

// settledRangeQuery is a range query whose settled part is kept: the whole chunks (an hour, or
// the step when longer) that ended changeMetricsSettled before now are read once and kept, and
// only the rest is read on every call. Both parts sit on the same step grid, so the answer is
// the one an uncut query gives.
func settledRangeQuery(ctx context.Context, prom *queries.PrometheusClient, query string, start, end time.Time, step time.Duration, now time.Time) ([]queries.PromResult, error) {
	chunk := maxDuration(step, time.Hour)
	split := now.Add(-changeMetricsSettled).Truncate(chunk)
	histFrom := start.Truncate(chunk)
	if !split.After(histFrom.Add(step)) {
		return prom.RangeQuery(ctx, query, start, end, step)
	}
	if !split.Before(end) {
		key := strings.Join([]string{changeStoreKey(ctx, prom), query, start.Format(time.RFC3339), end.Format(time.RFC3339), step.String()}, "|")
		return changeRangeAnswers.do(ctx, key, changeRangeKeep, func(ctx context.Context) ([]queries.PromResult, error) {
			return prom.RangeQuery(ctx, query, start, end, step)
		})
	}
	key := strings.Join([]string{changeStoreKey(ctx, prom), query, histFrom.Format(time.RFC3339), split.Format(time.RFC3339), step.String()}, "|")
	var hist, recent []queries.PromResult
	var histErr, recentErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		hist, histErr = changeRangeAnswers.do(ctx, key, changeRangeKeep, func(ctx context.Context) ([]queries.PromResult, error) {
			return prom.RangeQuery(ctx, query, histFrom, split, step)
		})
	}()
	go func() {
		defer wg.Done()
		recent, recentErr = prom.RangeQuery(ctx, query, split, end, step)
	}()
	wg.Wait()
	if histErr != nil {
		return nil, histErr
	}
	if recentErr != nil {
		return nil, recentErr
	}
	return mergeRangeResults(start.Unix(), end.Unix(), hist, recent), nil
}

// mergeRangeResults joins range answers by label set, keeping the points in [start, end]; a
// timestamp in both keeps the later answer's point. Pure.
func mergeRangeResults(start, end int64, parts ...[]queries.PromResult) []queries.PromResult {
	index := map[string]int{}
	var out []queries.PromResult
	points := []map[int64]queries.PromValue{}
	for _, part := range parts {
		for _, r := range part {
			k := labelsKey(r.Metric)
			i, ok := index[k]
			if !ok {
				i = len(out)
				index[k] = i
				out = append(out, queries.PromResult{Metric: r.Metric})
				points = append(points, map[int64]queries.PromValue{})
			}
			for _, v := range r.Values {
				if ts := v.Timestamp(); ts >= start && ts <= end {
					points[i][ts] = v
				}
			}
		}
	}
	kept := out[:0]
	for i := range out {
		if len(points[i]) == 0 {
			continue
		}
		vals := make([]queries.PromValue, 0, len(points[i]))
		for _, v := range points[i] {
			vals = append(vals, v)
		}
		sort.Slice(vals, func(a, b int) bool { return vals[a].Timestamp() < vals[b].Timestamp() })
		out[i].Values = vals
		kept = append(kept, out[i])
	}
	return kept
}

// changeToolMax caps the changes the AI tool lists.
const changeToolMax = 60

// formatChangeEvents renders the change list for the AI tool: nearest to at first when at is set,
// else oldest first, with what was not checked.
func formatChangeEvents(r ChangesResponse, at time.Time) string {
	var b strings.Builder
	b.WriteString("Changes to the service, its namespace and its pods' nodes in the window")
	if !at.IsZero() {
		fmt.Fprintf(&b, ", nearest to %s first", at.UTC().Format(time.RFC3339))
	}
	b.WriteString(":\n")
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer for %s; those changes are missing, not absent.\n", strings.Join(r.Incomplete, ", "))
	}
	var missing []string
	for _, s := range r.Sources {
		if !s.Available {
			missing = append(missing, fmt.Sprintf("%s (%s)", s.Kind, s.Source))
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(&b, "Not checked, no data: %s.\n", strings.Join(missing, ", "))
	}
	if r.EventsFrom != 0 {
		fmt.Fprintf(&b, "Kubernetes events were read from %s on only.\n", time.Unix(r.EventsFrom, 0).UTC().Format(time.RFC3339))
	}
	if len(r.Changes) == 0 {
		b.WriteString("No changes found.\n")
		return b.String()
	}
	evs := append([]ChangeEvent(nil), r.Changes...)
	if !at.IsZero() {
		sortByDistance(evs, at.Unix())
	}
	if len(evs) > changeToolMax {
		fmt.Fprintf(&b, "(%d changes; the %d %s are listed.)\n", len(evs), changeToolMax,
			map[bool]string{true: "nearest", false: "newest"}[!at.IsZero()])
		if at.IsZero() {
			evs = evs[len(evs)-changeToolMax:]
		} else {
			evs = evs[:changeToolMax]
		}
	}
	for _, e := range evs {
		ts := time.Unix(e.Time, 0).UTC().Format(time.RFC3339)
		if e.Approx > 0 {
			ts += fmt.Sprintf(" (within the %s before)", fmtWindow(time.Duration(e.Approx)*time.Second))
		}
		fmt.Fprintf(&b, "- %s [%s, %s, %s] %s", ts, e.Kind, e.Scope, e.Severity, e.Title)
		if e.Count > 1 && !strings.Contains(e.Title, strconv.Itoa(e.Count)) {
			fmt.Fprintf(&b, " (x%d)", e.Count)
		}
		if e.Object != "" {
			fmt.Fprintf(&b, "; %s", e.Object)
		}
		if e.Workload != "" && e.Workload != e.Object {
			fmt.Fprintf(&b, " of %s", e.Workload)
		}
		if e.Detail != "" {
			fmt.Fprintf(&b, ". %s", e.Detail)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// sortByDistance orders changes by how far they are from at, nearest first. Pure.
func sortByDistance(evs []ChangeEvent, at int64) {
	dist := func(e ChangeEvent) int64 {
		d := e.Time - at
		if d < 0 {
			d = -d
		}
		return d
	}
	sort.SliceStable(evs, func(i, j int) bool { return dist(evs[i]) < dist(evs[j]) })
}
