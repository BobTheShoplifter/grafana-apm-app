package plugin

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The change queries' legs, and how their answers become changes. Every leg answers only at the
// points where something changed: a state is compared with itself one step earlier (`offset`),
// so a query over 30 days of a busy namespace returns a handful of points rather than every
// series at every step. A change seen at point t happened in (t-step, t].

// Leg keys of the change queries.
const (
	legRestarts     = "restarts"     // restarts in the step
	legTerminatedAt = "terminatedAt" // a container's last termination time, where it changed
	legReason       = "reason"       // a container's last termination reason (1 while it holds)
	legExitCode     = "exitCode"     // a container's last exit code
	legWaiting      = "waiting"      // a container started waiting for a reason
	legDisruption   = "disruption"   // a pod was evicted or preempted
	legPodNode      = "podNode"      // the nodes the pods ran on (1 while they did)
	legScaledTo     = "scaledTo"     // replicas, where they changed: the new count
	legScaledFrom   = "scaledFrom"   // the same points: the count before
	legScalePeak    = "scalePeak"    // the step's highest count, above both ends
	legScaleDip     = "scaleDip"     // the step's lowest count, below both ends
	legRollout      = "rolloutPhase" // a Rollout entered a phase
	legCordoned     = "nodeCordoned"
	legUncordoned   = "nodeUncordoned"
	legNodeCreated  = "nodeCreated" // a node's creation time, near it
	legNodeRemoved  = "nodeRemoved"
	legTaintOn      = "taintOn"
	legTaintOff     = "taintOff"
	legConfigMap    = "configMap"        // a ConfigMap's version changed
	legConfigNew    = "configMapCreated" // a ConfigMap's creation time, near it
	legArgoSync     = "argoSync"         // Argo CD syncs in the step
	legArgoHealth   = "argoHealth"       // an Argo CD app entered a health status
)

// waitingReasons are the reasons a container cannot start that count as a change. A crash loop
// is left out: its restarts already are.
const waitingReasons = "ImagePullBackOff|ErrImagePull|CreateContainerConfigError|CreateContainerError|InvalidImageName|RunContainerError"

// nodeTaintKeys are the node taints that count as a change. The cordon taint is left out: the
// spec's unschedulable flag already is.
const nodeTaintKeys = `ToBeDeletedByClusterAutoscaler|node\\.kubernetes\\.io/(not-ready|unreachable|disk-pressure|memory-pressure|pid-pressure|network-unavailable|out-of-service)`

// nodeRecoveryKeys are the taints whose end is a change too (the node is back).
const nodeRecoveryKeys = `node\\.kubernetes\\.io/(not-ready|unreachable)`

// podNamePattern matches the pods of a service's workload: <name>-<template hash>-<id> for a
// Deployment or Rollout, <name>-<ordinal> for a StatefulSet, <name>-<id> for a Job (and
// <name>-<minutes>-<id> for a CronJob's). Matches every pod without one. The generated parts use
// Kubernetes' alphabet, so a sibling's pods (StatefulSet api-redis: api-redis-0) are not the
// service's (api).
func podNamePattern(service string) string {
	if service == "" {
		return ".+"
	}
	return promRegexLiteral(service) + "-" + k8sPodSuffix
}

// legBuilder writes the legs of one change query.
type legBuilder struct {
	win   string // the step, as a PromQL range
	avail changeAvailability
	legs  []timelineLeg
}

func newLegBuilder(step time.Duration, avail changeAvailability) *legBuilder {
	return &legBuilder{win: promDuration(step), avail: avail}
}

// add adds a leg when its metric exists.
func (b *legBuilder) add(key, metric, format string, args ...any) {
	if b.avail.has(metric) {
		b.legs = append(b.legs, timelineLeg{key: key, expr: fmt.Sprintf(format, args...)})
	}
}

// over is fn over the step, now or one step earlier: `max_over_time(m{sel}[5m] offset 5m)`. An
// empty fn reads the plain sample: `m{sel} offset 5m`.
func (b *legBuilder) over(fn, metric, sel string, earlier bool) string {
	off := ""
	if earlier {
		off = " offset " + b.win
	}
	if fn == "" {
		return fmt.Sprintf("%s{%s}%s", metric, sel, off)
	}
	return fmt.Sprintf("%s(%s{%s}[%s]%s)", fn, metric, sel, b.win, off)
}

// entering is the points where a state (a series above zero in the step) starts.
func (b *legBuilder) entering(by, metric, sel string) string {
	return fmt.Sprintf(`max by (%s) (%s > 0) unless max by (%s) (%s > 0)`,
		by, b.over("max_over_time", metric, sel, false), by, b.over("max_over_time", metric, sel, true))
}

// leaving is the points where a state ended in the step before.
func (b *legBuilder) leaving(by, metric, sel string) string {
	return fmt.Sprintf(`max by (%s) (%s > 0) unless max by (%s) (%s > 0)`,
		by, b.over("max_over_time", metric, sel, true), by, b.over("max_over_time", metric, sel, false))
}

// workloadChangeLegs builds the legs about the workload itself (every workload of the namespace
// for a namespace target): restarts and their reasons, containers that cannot start, evictions,
// the nodes the pods ran on, the autoscaler's and the spec's replicas, and the Rollout's phases.
// A namespace's restart counters are read as plain samples rather than max_over_time: there are
// many, and a rise between two samples still shows.
func (a *App) workloadChangeLegs(t changeTarget, step time.Duration, avail changeAvailability) []timelineLeg {
	k := a.otelCfg.Runtime.Kube
	c := a.otelCfg.Runtime.Container
	r := a.otelCfg.Runtime.Argo
	nsLabel := a.otelCfg.Runtime.Labels.Namespace
	b := newLegBuilder(step, avail)
	ns := fmt.Sprintf(`%s="%s"`, nsLabel, t.namespace)
	ctr, pods := ns, ns
	if !t.wholeNamespace() {
		ctr = a.otelCfg.ContainerFilter(t.service, t.namespace)
		pods = matchers(ns, fmt.Sprintf(`pod=~"%s"`, podNamePattern(t.service)))
	}
	byCtr := fmt.Sprintf("%s, pod, %s", nsLabel, c.ContainerLabel)
	// A namespace's dense series (a counter or gauge per pod or autoscaler) are read as plain
	// samples: *_over_time would read every sample of hundreds of series.
	dense, last := "max_over_time", "last_over_time"
	if t.wholeNamespace() {
		dense, last = "", ""
	}

	restarts := func(earlier bool) string {
		return fmt.Sprintf("max by (%s) (%s)", byCtr, b.over(dense, c.Restarts, ctr, earlier))
	}
	rose := fmt.Sprintf(`%s - %s > 0`, restarts(false), restarts(true))
	b.add(legRestarts, c.Restarts, "%s", rose)
	b.add(legTerminatedAt, k.LastTerminatedTimestamp, `max by (%s) (%s) != max by (%s) (%s)`,
		byCtr, b.over("max_over_time", k.LastTerminatedTimestamp, ctr, false),
		byCtr, b.over("max_over_time", k.LastTerminatedTimestamp, ctr, true))
	// A container's last termination reason and exit code hold for the rest of its life: read
	// them only where it restarted.
	if avail.has(c.Restarts) {
		b.add(legReason, k.LastTerminatedReason, `max by (%s, %s) (%s > 0) and on (%s) (%s)`,
			byCtr, k.ReasonLabel, b.over("max_over_time", k.LastTerminatedReason, ctr, false), byCtr, rose)
		b.add(legExitCode, k.LastTerminatedExitCode, `max by (%s) (%s) and on (%s) (%s)`,
			byCtr, b.over("max_over_time", k.LastTerminatedExitCode, ctr, false), byCtr, rose)
	}
	b.add(legWaiting, k.WaitingReason, "%s", b.entering(byCtr+", "+k.ReasonLabel, k.WaitingReason,
		fmt.Sprintf(`%s, %s=~"%s"`, ctr, k.ReasonLabel, waitingReasons)))
	b.add(legDisruption, k.PodDisruptionReason, "%s", b.entering(nsLabel+", pod, "+k.ReasonLabel, k.PodDisruptionReason, pods))
	b.add(legPodNode, k.PodInfo, `max by (%s) (%s)`, k.NodeLabel, b.over(dense, k.PodInfo, pods, false))

	// Replicas: the autoscaler's (by its target), else the spec's (a Deployment's or a Rollout's).
	// Each as "now" and "one step earlier", compared where they differ.
	var replicas func(fn string, earlier bool) string
	scaleBy := ""
	if avail.has(k.HPAInfo) && (avail.has(k.HPADesired) || avail.has(k.HPACurrent)) {
		info := ns
		if !t.wholeNamespace() {
			info = matchers(ns, fmt.Sprintf(`scaletargetref_name="%s"`, t.service))
		}
		hpaBy := nsLabel + ", horizontalpodautoscaler"
		scaleBy = "horizontalpodautoscaler, scaletargetref_name"
		replicas = func(fn string, earlier bool) string {
			var parts []string
			for _, m := range []string{k.HPADesired, k.HPACurrent} {
				if avail.has(m) {
					parts = append(parts, fmt.Sprintf(`max by (%s) (%s)`, hpaBy, b.over(fn, m, ns, earlier)))
				}
			}
			return fmt.Sprintf(`max by (%s) ((%s) * on (%s) group_left (scaletargetref_name) max by (%s, scaletargetref_name) (%s{%s}))`,
				scaleBy, strings.Join(parts, " or "), hpaBy, hpaBy, k.HPAInfo, info)
		}
	} else if avail.has(c.DesiredReplicas) || avail.has(r.RolloutDesired) {
		scaleBy = "workload"
		replicas = func(fn string, earlier bool) string {
			var specs []string
			if avail.has(c.DesiredReplicas) {
				dep := ns
				if !t.wholeNamespace() {
					dep = matchers(ns, fmt.Sprintf(`deployment="%s"`, t.service))
				}
				specs = append(specs, fmt.Sprintf(`label_replace(max by (deployment) (%s), "workload", "$1", "deployment", "(.+)")`,
					b.over(fn, c.DesiredReplicas, dep, earlier)))
			}
			if avail.has(r.RolloutDesired) {
				specs = append(specs, fmt.Sprintf(`label_replace(max by (%s) (%s), "workload", "$1", "%s", "(.+)")`,
					r.RolloutNameLabel, a.argoOver(b, fn, r.RolloutDesired, t, earlier), r.RolloutNameLabel))
			}
			return fmt.Sprintf(`max by (workload) (%s)`, strings.Join(specs, " or "))
		}
	}
	if replicas != nil {
		now, before := replicas(last, false), replicas(last, true)
		b.legs = append(b.legs,
			timelineLeg{key: legScaledTo, expr: fmt.Sprintf("%s != %s", now, before)},
			timelineLeg{key: legScaledFrom, expr: fmt.Sprintf("%s != %s", before, now)})
		// A rise and fall within one step: only for a single workload, whose few series can be
		// read in full.
		if !t.wholeNamespace() {
			b.legs = append(b.legs,
				timelineLeg{key: legScalePeak, expr: fmt.Sprintf("%s > %s and %s > %s",
					replicas("max_over_time", false), now, replicas("max_over_time", false), before)},
				timelineLeg{key: legScaleDip, expr: fmt.Sprintf("%s < %s and %s < %s",
					replicas("min_over_time", false), now, replicas("min_over_time", false), before)})
		}
	}

	if avail.has(r.RolloutPhase) {
		by := r.RolloutNameLabel + ", " + r.PhaseLabel
		b.legs = append(b.legs, timelineLeg{key: legRollout, expr: fmt.Sprintf(`max by (%s) ((%s) > 0) unless max by (%s) ((%s) > 0)`,
			by, a.argoOver(b, "max_over_time", r.RolloutPhase, t, false), by, a.argoOver(b, "max_over_time", r.RolloutPhase, t, true))})
	}
	return b.legs
}

// argoOver applies fn over the step to an Argo Rollouts metric of t's Rollouts, matching their
// namespace under the namespace label or the scrape's exported_namespace.
func (a *App) argoOver(b *legBuilder, fn, metric string, t changeTarget, earlier bool) string {
	r := a.otelCfg.Runtime.Argo
	var name string
	if !t.wholeNamespace() {
		name = fmt.Sprintf(`%s="%s"`, r.RolloutNameLabel, t.service)
	}
	parts := make([]string, 0, 2)
	for _, l := range []string{a.otelCfg.Runtime.Labels.Namespace, r.ExportedNamespaceLabel} {
		if l != "" {
			parts = append(parts, b.over(fn, metric, matchers(fmt.Sprintf(`%s="%s"`, l, t.namespace), name), earlier))
		}
	}
	return strings.Join(parts, " or ")
}

// nodeChangeLegs builds the legs about every node: cordons, creation, removal and taints. Few
// series, and the same for every service, so the settled part is shared between pages.
func (a *App) nodeChangeLegs(step time.Duration, avail changeAvailability) []timelineLeg {
	k := a.otelCfg.Runtime.Kube
	if !avail.has(k.PodInfo) {
		return nil // without the pods' nodes, no node change can be tied to anything
	}
	b := newLegBuilder(step, avail)
	node := k.NodeLabel
	b.add(legCordoned, k.NodeUnschedulable, "%s", b.entering(node, k.NodeUnschedulable, ""))
	b.add(legUncordoned, k.NodeUnschedulable, "%s", b.leaving(node, k.NodeUnschedulable, ""))
	// Seen at the two points after it, so a creation scraped just after a point is not missed.
	b.add(legNodeCreated, k.NodeCreated, `max by (%s) (%s) > time() - %d`,
		node, b.over("max_over_time", k.NodeCreated, "", false), 2*int64(step.Seconds()))
	// Gone since the step before, while other nodes are still there (not a gap in the scrapes).
	b.add(legNodeRemoved, k.NodeInfo, `(max by (%s) (%s) unless max by (%s) (%s)) and on () count(%s) > 0`,
		node, b.over("max_over_time", k.NodeInfo, "", true), node, b.over("max_over_time", k.NodeInfo, "", false),
		b.over("max_over_time", k.NodeInfo, "", false))
	b.add(legTaintOn, k.NodeTaint, "%s", b.entering(node+", key", k.NodeTaint, fmt.Sprintf(`key=~"%s"`, nodeTaintKeys)))
	b.add(legTaintOff, k.NodeTaint, "%s", b.leaving(node+", key", k.NodeTaint, fmt.Sprintf(`key=~"%s"`, nodeRecoveryKeys)))
	return b.legs
}

// namespaceChangeLegs builds the legs about the namespace: ConfigMap edits and creations, and the
// syncs and health of the Argo CD apps deploying into it. Plain samples: a change between two
// samples still shows.
func (a *App) namespaceChangeLegs(t changeTarget, step time.Duration, avail changeAvailability) []timelineLeg {
	k := a.otelCfg.Runtime.Kube
	r := a.otelCfg.Runtime.Argo
	b := newLegBuilder(step, avail)
	ns := fmt.Sprintf(`%s="%s"`, a.otelCfg.Runtime.Labels.Namespace, t.namespace)
	dest := fmt.Sprintf(`%s="%s"`, r.AppDestNamespaceLabel, t.namespace)
	off := " offset " + b.win
	b.add(legConfigMap, k.ConfigMapVersion, `max by (configmap) (%s{%s}) != max by (configmap) (%s{%s}%s)`,
		k.ConfigMapVersion, ns, k.ConfigMapVersion, ns, off)
	b.add(legConfigNew, k.ConfigMapCreated, `max by (configmap) (%s{%s}) > time() - %d`,
		k.ConfigMapCreated, ns, 2*int64(step.Seconds()))
	if avail.has(r.AppInfo) {
		by := r.AppNameLabel + ", " + r.PhaseLabel
		b.add(legArgoSync, r.AppSync, `max by (%s) (%s) - max by (%s) (%s%s) > 0 and on (%s) max by (%s) (%s{%s})`,
			by, r.AppSync, by, r.AppSync, off, r.AppNameLabel, r.AppNameLabel, r.AppInfo, dest)
		hb := r.AppNameLabel + ", " + r.AppHealthLabel
		b.add(legArgoHealth, r.AppInfo, `max by (%s) (%s{%s}) unless max by (%s) (%s{%s}%s)`,
			hb, r.AppInfo, dest, hb, r.AppInfo, dest, off)
	}
	return b.legs
}

// --- Turning answers into changes ------------------------------------------------------------

// point is one sample of a series.
type point struct {
	t int64
	v float64
}

// pointsOf reads a series' valid samples, oldest first.
func pointsOf(r queries.PromResult) []point {
	out := make([]point, 0, len(r.Values))
	for _, v := range r.Values {
		if f := v.Float(); isValidMetricValue(f) {
			out = append(out, point{t: v.Timestamp(), v: f})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].t < out[j].t })
	return out
}

// valueAt is a series' value at t.
func valueAt(ps []point, t int64) (float64, bool) {
	i := sort.Search(len(ps), func(i int) bool { return ps[i].t >= t })
	if i < len(ps) && ps[i].t == t {
		return ps[i].v, true
	}
	return 0, false
}

// workloadOf names the workload a pod or ReplicaSet belongs to: the name without the template
// hash and the pod's id (a StatefulSet's pod: without its ordinal). Other objects are their own.
func workloadOf(kind, name string) string {
	parts := strings.Split(name, "-")
	strip := 0
	switch strings.ToLower(kind) {
	case "pod":
		strip = 2
		if len(parts) > 1 && isOrdinal(parts[len(parts)-1]) {
			strip = 1
		}
	case "replicaset":
		strip = 1
	}
	if strip > 0 && len(parts) > strip {
		return strings.Join(parts[:len(parts)-strip], "-")
	}
	return name
}

func isOrdinal(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// workloadChanges turns the workload query's answer into restarts, containers that cannot start,
// evictions, scaling and Rollout phases. A state entered at the first point (first) is left out:
// it may only be where the data begins. Pure.
func (a *App) workloadChanges(t changeTarget, s changeSeries, step time.Duration, first int64) []ChangeEvent {
	stepSec := int64(step.Seconds())
	scope := changeScopeService
	if t.wholeNamespace() {
		scope = changeScopeNamespace
	}
	k := a.otelCfg.Runtime.Kube
	nsLabel := a.otelCfg.Runtime.Labels.Namespace
	ctrLabel := a.otelCfg.Runtime.Container.ContainerLabel
	podKey := func(m map[string]string) string { return m[nsLabel] + "/" + m["pod"] + "/" + m[ctrLabel] }
	var out []ChangeEvent

	// Restarts, placed at the container's last termination when that falls in the step.
	termAt := map[string][]point{}
	for _, r := range s[legTerminatedAt] {
		termAt[podKey(r.Metric)] = pointsOf(r)
	}
	exitCode := map[string][]point{}
	for _, r := range s[legExitCode] {
		exitCode[podKey(r.Metric)] = pointsOf(r)
	}
	reasons := map[string]map[int64][]string{}
	for _, r := range s[legReason] {
		key := podKey(r.Metric)
		if reasons[key] == nil {
			reasons[key] = map[int64][]string{}
		}
		for _, p := range pointsOf(r) {
			reasons[key][p.t] = append(reasons[key][p.t], r.Metric[k.ReasonLabel])
		}
	}
	for _, r := range s[legRestarts] {
		key := podKey(r.Metric)
		for _, p := range pointsOf(r) {
			n := int(p.v + 0.5)
			if n < 1 {
				continue
			}
			ev := ChangeEvent{Time: p.t, Approx: stepSec, Kind: changeKindRestart, Scope: scope,
				Workload: r.Metric[ctrLabel], Object: r.Metric["pod"], Count: n, Source: changeSourceKSM}
			if at, ok := valueAt(termAt[key], p.t); ok && int64(at) > p.t-stepSec && int64(at) <= p.t {
				ev.Time, ev.Approx = int64(at), 0
			}
			code, hasCode := valueAt(exitCode[key], p.t)
			why := append([]string(nil), reasons[key][p.t]...)
			sort.Strings(why)
			ev.Title, ev.Detail, ev.Severity = describeRestart(n, why, code, hasCode, k.OOMKilledReason)
			out = append(out, ev)
		}
	}

	for _, r := range s[legWaiting] {
		reason := r.Metric[k.ReasonLabel]
		for _, p := range enteredAfter(pointsOf(r), first) {
			out = append(out, ChangeEvent{Time: p.t, Approx: stepSec, Kind: changeKindRestart, Scope: scope,
				Workload: r.Metric[ctrLabel], Object: r.Metric["pod"], Severity: changeSeverityCritical,
				Title: "Cannot start: " + reason, Detail: waitingDetail(reason), Source: changeSourceKSM})
		}
	}

	for _, r := range s[legDisruption] {
		title, detail := describeDisruption(r.Metric[k.ReasonLabel])
		for _, p := range enteredAfter(pointsOf(r), first) {
			out = append(out, ChangeEvent{Time: p.t, Approx: stepSec, Kind: changeKindNode, Scope: scope,
				Workload: workloadOf("pod", r.Metric["pod"]), Object: r.Metric["pod"], Severity: changeSeverityWarning,
				Title: title, Detail: detail, Source: changeSourceKSM})
		}
	}

	out = append(out, scalingChanges(s, stepSec, scope)...)

	argo := a.otelCfg.Runtime.Argo
	for _, r := range s[legRollout] {
		phase := r.Metric[argo.PhaseLabel]
		name := r.Metric[argo.RolloutNameLabel]
		title, sev := describeRolloutPhase(phase)
		for _, p := range enteredAfter(pointsOf(r), first) {
			out = append(out, ChangeEvent{Time: p.t, Approx: stepSec, Kind: changeKindRollout, Scope: scope,
				Workload: name, Object: name, Severity: sev, Title: title, Detail: "Argo Rollouts phase " + phase + ".",
				Source: changeSourceRollouts})
		}
	}
	return out
}

// scalingChanges words the replica legs: "Scaled up 3 → 6" where the count changed between two
// points, "Briefly scaled up to 6" where it rose and fell back within one. Pure.
func scalingChanges(s changeSeries, stepSec int64, scope string) []ChangeEvent {
	type key struct{ workload, by string }
	keyOf := func(m map[string]string) key {
		if hpa := m["horizontalpodautoscaler"]; hpa != "" {
			return key{workload: m["scaletargetref_name"], by: "autoscaler " + hpa}
		}
		return key{workload: m["workload"], by: "the workload's spec"}
	}
	before := map[key][]point{}
	for _, r := range s[legScaledFrom] {
		before[keyOf(r.Metric)] = pointsOf(r)
	}
	var out []ChangeEvent
	ev := func(k key, t int64, title string) ChangeEvent {
		return ChangeEvent{Time: t, Approx: stepSec, Kind: changeKindScaling, Scope: scope, Workload: k.workload,
			Object: k.workload, Severity: changeSeverityInfo, Title: title, Detail: "Replicas set by " + k.by + ".",
			Source: changeSourceKSM}
	}
	for _, r := range s[legScaledTo] {
		k := keyOf(r.Metric)
		for _, p := range pointsOf(r) {
			prev, ok := valueAt(before[k], p.t)
			switch {
			case !ok:
				out = append(out, ev(k, p.t, fmt.Sprintf("Scaled to %d", int(p.v))))
			case p.v > prev:
				out = append(out, ev(k, p.t, fmt.Sprintf("Scaled up %d → %d", int(prev), int(p.v))))
			case p.v < prev:
				out = append(out, ev(k, p.t, fmt.Sprintf("Scaled down %d → %d", int(prev), int(p.v))))
			}
		}
	}
	for _, r := range s[legScalePeak] {
		k := keyOf(r.Metric)
		for _, p := range pointsOf(r) {
			out = append(out, ev(k, p.t, fmt.Sprintf("Briefly scaled up to %d", int(p.v))))
		}
	}
	for _, r := range s[legScaleDip] {
		k := keyOf(r.Metric)
		for _, p := range pointsOf(r) {
			out = append(out, ev(k, p.t, fmt.Sprintf("Briefly scaled down to %d", int(p.v))))
		}
	}
	return out
}

// describeRestart words a restart: its reason and exit code, and how bad it is.
func describeRestart(n int, reasons []string, code float64, hasCode bool, oomReason string) (title, detail, severity string) {
	severity = changeSeverityWarning
	title = "Restarted"
	if n > 1 {
		title = fmt.Sprintf("Restarted %d times", n)
	}
	oom := false
	for _, r := range reasons {
		oom = oom || r == oomReason
	}
	if oom {
		severity = changeSeverityCritical
	}
	if len(reasons) > 0 {
		title += ": " + strings.Join(reasons, ", ")
	}
	var parts []string
	if hasCode {
		parts = append(parts, fmt.Sprintf("exit code %d%s", int(code), exitCodeMeaning(int(code))))
	}
	if oom {
		parts = append(parts, "the container went over its memory limit")
	}
	if len(parts) > 0 {
		detail = "Last termination: " + strings.Join(parts, "; ") + "."
	}
	return title, detail, severity
}

// exitCodeMeaning names the usual cause of an exit code.
func exitCodeMeaning(code int) string {
	switch code {
	case 0:
		return " (exited cleanly)"
	case 137:
		return " (SIGKILL: out of memory, or killed)"
	case 139:
		return " (SIGSEGV)"
	case 143:
		return " (SIGTERM)"
	}
	return ""
}

// waitingDetail explains why a container cannot start.
func waitingDetail(reason string) string {
	switch reason {
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName":
		return "The image cannot be pulled: a wrong tag, a missing image or registry credentials."
	case "CreateContainerConfigError":
		return "The container's config is invalid: often a missing ConfigMap or Secret."
	}
	return "The container cannot be created or run."
}

// describeDisruption words why a pod was taken away.
func describeDisruption(reason string) (title, detail string) {
	switch reason {
	case "EvictionByEvictionAPI":
		return "Pod evicted", "Evicted through the eviction API: a node drain, or the cluster autoscaler removing a node."
	case "PreemptionByScheduler":
		return "Pod preempted", "The scheduler made room for a pod of higher priority."
	case "DeletionByTaintManager":
		return "Pod evicted by a node taint", "Its node became not ready or unreachable."
	case "TerminationByKubelet":
		return "Pod terminated by the kubelet", "Node pressure (memory, disk) or a node shutdown."
	case "DeletionByPodGC":
		return "Pod garbage-collected", "Its node is gone."
	}
	return "Pod disrupted", "Disruption reason " + reason + "."
}

// describeRolloutPhase words a Rollout phase and how bad entering it is.
func describeRolloutPhase(phase string) (string, string) {
	switch phase {
	case "Progressing":
		return "Rollout in progress", changeSeverityInfo
	case "Paused":
		return "Rollout paused", changeSeverityInfo
	case "Completed", "Healthy":
		return "Rollout completed", changeSeverityInfo
	case "Abort", "Aborted":
		return "Rollout aborted", changeSeverityCritical
	case "Error", "Degraded", "InvalidSpec":
		return "Rollout failed (" + phase + ")", changeSeverityCritical
	case "Timeout":
		return "Rollout timed out", changeSeverityWarning
	}
	return "Rollout " + strings.ToLower(phase), changeSeverityInfo
}

// nodesOf names the nodes the target's pods ran on in the window.
func nodesOf(s changeSeries, nodeLabel string) map[string]bool {
	out := map[string]bool{}
	for _, r := range s[legPodNode] {
		if n := r.Metric[nodeLabel]; n != "" {
			out[n] = true
		}
	}
	return out
}

// nodeChanges turns the node query's answer into changes of the given nodes: added (at the exact
// creation time), removed, cordoned and uncordoned, tainted and recovered. A new node's first
// minutes (not ready until its kubelet is up) and a removed node's last (uncordoned as it goes)
// are not changes of their own; nor is a state entered at the first point. Pure.
func (a *App) nodeChanges(s changeSeries, nodes map[string]bool, step time.Duration, from, to time.Time, first int64) []ChangeEvent {
	if len(nodes) == 0 {
		return nil
	}
	nodeLabel := a.otelCfg.Runtime.Kube.NodeLabel
	stepSec := int64(step.Seconds())
	var out []ChangeEvent
	ev := func(at, approx int64, node, title, detail, sev string) ChangeEvent {
		return ChangeEvent{Time: at, Approx: approx, Kind: changeKindNode, Scope: changeScopeNode,
			Object: node, Title: title, Detail: detail, Severity: sev, Source: changeSourceKSM}
	}
	each := func(leg string, f func(node string, m map[string]string, p point)) {
		for _, r := range s[leg] {
			node := r.Metric[nodeLabel]
			if !nodes[node] {
				continue
			}
			for _, p := range pointsOf(r) {
				f(node, r.Metric, p)
			}
		}
	}
	created := map[string]int64{}
	each(legNodeCreated, func(node string, _ map[string]string, p point) { created[node] = int64(p.v) })
	for node, at := range created {
		if at >= from.Unix() && at <= to.Unix() {
			out = append(out, ev(at, 0, node, "Node added", "A new node joined the cluster.", changeSeverityInfo))
		}
	}
	starting := func(node string, at int64) bool {
		c, ok := created[node]
		return ok && at >= c && at-c <= 2*stepSec+nodeStartup
	}
	// An ending is seen one point late: it happened in the step before.
	removed := map[string]int64{}
	each(legNodeRemoved, func(node string, _ map[string]string, p point) {
		removed[node] = p.t
		out = append(out, ev(p.t-stepSec, stepSec, node, "Node removed", "The node left the cluster.", changeSeverityWarning))
	})
	each(legCordoned, func(node string, _ map[string]string, p point) {
		if p.t > first && !starting(node, p.t) {
			out = append(out, ev(p.t, stepSec, node, "Node cordoned", "No new pods are scheduled on it: a drain, an upgrade or a scale-down.", changeSeverityWarning))
		}
	})
	each(legUncordoned, func(node string, _ map[string]string, p point) {
		if removed[node] != p.t && !starting(node, p.t-stepSec) {
			out = append(out, ev(p.t-stepSec, stepSec, node, "Node uncordoned", "Pods can be scheduled on it again.", changeSeverityInfo))
		}
	})
	each(legTaintOn, func(node string, m map[string]string, p point) {
		if p.t > first && !starting(node, p.t) {
			title, detail, sev := describeTaint(m["key"])
			out = append(out, ev(p.t, stepSec, node, title, detail, sev))
		}
	})
	each(legTaintOff, func(node string, _ map[string]string, p point) {
		if removed[node] != p.t && !starting(node, p.t-stepSec) {
			out = append(out, ev(p.t-stepSec, stepSec, node, "Node ready again", "", changeSeverityInfo))
		}
	})
	return out
}

// nodeStartup is how long a new node may take to become ready: its not-ready taint until then is
// part of joining, not a change.
const nodeStartup = 10 * 60

// enteredAfter keeps the points of an entering leg after the first point of the query.
func enteredAfter(ps []point, first int64) []point {
	out := ps[:0:0]
	for _, p := range ps {
		if p.t > first {
			out = append(out, p)
		}
	}
	return out
}

// describeTaint words a node taint.
func describeTaint(key string) (title, detail, severity string) {
	switch {
	case key == "ToBeDeletedByClusterAutoscaler":
		return "Node being removed by the cluster autoscaler", "Its pods are moved off before it goes.", changeSeverityWarning
	case strings.HasSuffix(key, "/not-ready"):
		return "Node not ready", "The kubelet reports the node not ready.", changeSeverityCritical
	case strings.HasSuffix(key, "/unreachable"):
		return "Node unreachable", "The control plane lost contact with the node.", changeSeverityCritical
	case strings.HasSuffix(key, "-pressure"):
		what := strings.TrimSuffix(key[strings.LastIndex(key, "/")+1:], "-pressure")
		return "Node under " + what + " pressure", "The kubelet may evict pods to recover.", changeSeverityWarning
	}
	return "Node tainted: " + key, "", changeSeverityWarning
}

// namespaceChanges turns the namespace query's answer into ConfigMap edits and Argo CD syncs and
// health changes. For a service, those named after it are its own; the rest are the namespace's.
// Pure.
func (a *App) namespaceChanges(t changeTarget, s changeSeries, step time.Duration, from, to time.Time, first int64) []ChangeEvent {
	r := a.otelCfg.Runtime.Argo
	stepSec := int64(step.Seconds())
	scopeOf := func(name string, argoApp bool) (string, string) {
		if t.wholeNamespace() {
			return changeScopeNamespace, ""
		}
		if name == t.service || strings.HasPrefix(name, t.service+"-") || (argoApp && strings.HasSuffix(name, "-"+t.service)) {
			return changeScopeService, t.service
		}
		return changeScopeNamespace, ""
	}
	var out []ChangeEvent

	created := map[string]int64{}
	for _, res := range s[legConfigNew] {
		for _, p := range pointsOf(res) {
			created[res.Metric["configmap"]] = int64(p.v)
		}
	}
	for name, at := range created {
		if at < from.Unix() || at > to.Unix() {
			continue
		}
		scope, w := scopeOf(name, false)
		out = append(out, ChangeEvent{Time: at, Kind: changeKindConfig, Scope: scope, Workload: w, Object: name,
			Title: "ConfigMap created", Detail: "ConfigMap " + name + ".", Severity: changeSeverityInfo, Source: changeSourceKSM})
	}
	for _, res := range s[legConfigMap] {
		name := res.Metric["configmap"]
		scope, w := scopeOf(name, false)
		for _, p := range pointsOf(res) {
			out = append(out, ChangeEvent{Time: p.t, Approx: stepSec, Kind: changeKindConfig, Scope: scope, Workload: w,
				Object: name, Title: "ConfigMap changed", Severity: changeSeverityInfo, Source: changeSourceKSM,
				Detail: "ConfigMap " + name + " was edited (its resource version changed). Pods read a changed ConfigMap only when they restart, unless they watch it."})
		}
	}

	for _, res := range s[legArgoSync] {
		app := res.Metric[r.AppNameLabel]
		phase := res.Metric[r.PhaseLabel]
		scope, w := scopeOf(app, true)
		sev, title := changeSeverityInfo, "Argo CD synced "+app
		if phase != "" && phase != "Succeeded" {
			sev, title = changeSeverityWarning, "Argo CD sync "+strings.ToLower(phase)+": "+app
		}
		for _, p := range pointsOf(res) {
			n := int(p.v + 0.5)
			if n < 1 {
				continue
			}
			out = append(out, ChangeEvent{Time: p.t, Approx: stepSec, Kind: changeKindSync, Scope: scope, Workload: w,
				Object: app, Title: title, Count: n, Severity: sev, Source: changeSourceArgoCD,
				Detail: "Sync phase " + orDefault(phase, "unknown") + ". Argo CD's metrics carry no revision or commit."})
		}
	}

	// Health: entering Degraded or Missing; Healthy only after one of those in the window.
	type healthPoint struct {
		t     int64
		state string
	}
	byApp := map[string][]healthPoint{}
	for _, res := range s[legArgoHealth] {
		app := res.Metric[r.AppNameLabel]
		for _, p := range enteredAfter(pointsOf(res), first) {
			byApp[app] = append(byApp[app], healthPoint{t: p.t, state: res.Metric[r.AppHealthLabel]})
		}
	}
	for app, hs := range byApp {
		sort.Slice(hs, func(i, j int) bool { return hs[i].t < hs[j].t })
		scope, w := scopeOf(app, true)
		unhealthy := false
		for _, h := range hs {
			var title, sev string
			switch h.state {
			case "Degraded", "Missing":
				unhealthy = true
				title, sev = "Argo CD app "+strings.ToLower(h.state)+": "+app, changeSeverityWarning
			case "Healthy":
				if !unhealthy {
					continue
				}
				unhealthy = false
				title, sev = "Argo CD app healthy again: "+app, changeSeverityInfo
			default:
				continue
			}
			out = append(out, ChangeEvent{Time: h.t, Approx: stepSec, Kind: changeKindSync, Scope: scope, Workload: w,
				Object: app, Title: title, Severity: sev, Detail: "Argo CD health " + h.state + ".", Source: changeSourceArgoCD})
		}
	}
	return out
}
