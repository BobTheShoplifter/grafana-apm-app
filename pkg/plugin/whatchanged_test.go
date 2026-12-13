package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func series(labels map[string]string, pts ...[2]float64) queries.PromResult {
	r := queries.PromResult{Metric: labels}
	for _, p := range pts {
		r.Values = append(r.Values, queries.NewPromValue(p[0], fstr(p[1])))
	}
	return r
}

func fstr(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

func allChangeMetrics(a *App) changeAvailability {
	all := changeAvailability{}
	for _, n := range a.changeMetricNames() {
		all[n] = true
	}
	return all
}

func findChange(evs []ChangeEvent, kind, titlePart string) *ChangeEvent {
	for i := range evs {
		if evs[i].Kind == kind && strings.Contains(evs[i].Title, titlePart) {
			return &evs[i]
		}
	}
	return nil
}

func TestChangeEventStep(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	cases := map[time.Duration]time.Duration{
		5 * time.Minute:     time.Minute,
		3 * time.Hour:       time.Minute,
		24 * time.Hour:      10 * time.Minute,
		7 * 24 * time.Hour:  time.Hour,
		30 * 24 * time.Hour: 3 * time.Hour,
	}
	for window, want := range cases {
		if got := changeEventStep(base, base.Add(window)); got != want {
			t.Errorf("%s window: step %s, want %s", window, got, want)
		}
	}
}

func TestWorkloadChangeLegsForAService(t *testing.T) {
	a := newTimelineApp()
	q := joinLegs(a.workloadChangeLegs(changeTarget{namespace: "shop", service: "checkout"}, time.Minute, allChangeMetrics(a)))
	for _, want := range []string{
		`kube_pod_container_status_restarts_total{container="checkout", namespace="shop"}[60s] offset 60s`,
		`pod=~"checkout-` + k8sPodSuffix + `"`,
		`scaletargetref_name="checkout"`,
		`rollout_phase{exported_namespace="shop", name="checkout"}[60s]`,
		`rollout_phase{namespace="shop", name="checkout"}[60s]`,
		`"apm_series", "scalePeak"`,
		`unless max by (namespace, pod, container, reason)`,
	} {
		if !strings.Contains(q, want) {
			t.Errorf("service legs lack %q", want)
		}
	}
	// Without an autoscaler metric the spec's replicas stand in.
	avail := allChangeMetrics(a)
	delete(avail, a.otelCfg.Runtime.Kube.HPAInfo)
	q = joinLegs(a.workloadChangeLegs(changeTarget{namespace: "shop", service: "checkout"}, time.Minute, avail))
	if !strings.Contains(q, `deployment="checkout"`) || strings.Contains(q, "horizontalpodautoscaler") {
		t.Errorf("no autoscaler: want the spec's replicas:\n%s", q)
	}
}

func TestWorkloadChangeLegsForANamespaceReadPlainSamples(t *testing.T) {
	a := newTimelineApp()
	q := joinLegs(a.workloadChangeLegs(changeTarget{namespace: "shop"}, time.Hour, allChangeMetrics(a)))
	for _, want := range []string{
		`max by (namespace, pod, container) (kube_pod_container_status_restarts_total{namespace="shop"}) - max by (namespace, pod, container) (kube_pod_container_status_restarts_total{namespace="shop"} offset 3600s) > 0`,
		`max by (node) (kube_pod_info{namespace="shop"})`,
	} {
		if !strings.Contains(q, want) {
			t.Errorf("namespace legs lack %q", want)
		}
	}
	if strings.Contains(q, "scalePeak") || strings.Contains(q, `container="`) {
		t.Errorf("namespace legs: no peaks, no container filter:\n%s", q)
	}
	// Missing metrics drop their legs.
	if legs := a.workloadChangeLegs(changeTarget{namespace: "shop"}, time.Hour, changeAvailability{}); len(legs) != 0 {
		t.Errorf("no metrics, no legs: %+v", legs)
	}
}

func TestNodeAndNamespaceLegs(t *testing.T) {
	a := newTimelineApp()
	nodes := joinLegs(a.nodeChangeLegs(5*time.Minute, allChangeMetrics(a)))
	for _, want := range []string{`kube_node_spec_unschedulable{}[300s] offset 300s`, `> time() - 600`, `and on () count(`, `ToBeDeletedByClusterAutoscaler`} {
		if !strings.Contains(nodes, want) {
			t.Errorf("node legs lack %q", want)
		}
	}
	avail := allChangeMetrics(a)
	delete(avail, a.otelCfg.Runtime.Kube.PodInfo)
	if legs := a.nodeChangeLegs(time.Minute, avail); legs != nil {
		t.Errorf("without the pods' nodes there is nothing to tie node changes to: %+v", legs)
	}
	ns := joinLegs(a.namespaceChangeLegs(changeTarget{namespace: "shop", service: "checkout"}, time.Minute, allChangeMetrics(a)))
	for _, want := range []string{
		`kube_configmap_metadata_resource_version{namespace="shop"} offset 60s`,
		`argocd_app_info{dest_namespace="shop"}`,
		`max by (name, phase) (argocd_app_sync_total) - max by (name, phase) (argocd_app_sync_total offset 60s) > 0 and on (name)`,
	} {
		if !strings.Contains(ns, want) {
			t.Errorf("namespace legs lack %q", want)
		}
	}
}

func TestWorkloadChanges(t *testing.T) {
	a := newTimelineApp()
	pod := map[string]string{"namespace": "shop", "pod": "checkout-7d9f8-abcde", "container": "checkout"}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range pod {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	s := changeSeries{
		legRestarts:     {series(pod, [2]float64{1200, 2})},
		legTerminatedAt: {series(pod, [2]float64{1200, 1170})},
		legReason:       {series(with(map[string]string{"reason": "OOMKilled"}), [2]float64{1140, 1}, [2]float64{1200, 1})},
		legExitCode:     {series(pod, [2]float64{1200, 137})},
		legWaiting: {
			series(with(map[string]string{"reason": "ImagePullBackOff"}), [2]float64{1260, 1}),
			// At the first point: maybe only where the data begins.
			series(with(map[string]string{"reason": "ErrImagePull"}), [2]float64{1000, 1}),
		},
		legDisruption: {series(map[string]string{"namespace": "shop", "pod": "checkout-7d9f8-fghij", "reason": "EvictionByEvictionAPI"}, [2]float64{1320, 1})},
		legScaledTo:   {series(map[string]string{"horizontalpodautoscaler": "checkout", "scaletargetref_name": "checkout"}, [2]float64{1380, 6})},
		legScaledFrom: {series(map[string]string{"horizontalpodautoscaler": "checkout", "scaletargetref_name": "checkout"}, [2]float64{1380, 3})},
		legScalePeak:  {series(map[string]string{"horizontalpodautoscaler": "checkout", "scaletargetref_name": "checkout"}, [2]float64{1500, 9})},
		legRollout:    {series(map[string]string{"name": "checkout", "phase": "Abort"}, [2]float64{1440, 1})},
	}
	evs := a.workloadChanges(changeTarget{namespace: "shop", service: "checkout"}, s, time.Minute, 1000)

	r := findChange(evs, changeKindRestart, "Restarted 2 times")
	if r == nil {
		t.Fatalf("no restart in %+v", evs)
	}
	if r.Time != 1170 || r.Approx != 0 || r.Severity != changeSeverityCritical || !strings.Contains(r.Title, "OOMKilled") ||
		!strings.Contains(r.Detail, "exit code 137") || r.Count != 2 || r.Scope != changeScopeService || r.Workload != "checkout" ||
		r.Source != changeSourceKSM {
		t.Errorf("restart = %+v", *r)
	}
	if w := findChange(evs, changeKindRestart, "ImagePullBackOff"); w == nil || w.Time != 1260 || w.Approx != 60 {
		t.Errorf("waiting = %+v", w)
	}
	if findChange(evs, changeKindRestart, "ErrImagePull") != nil {
		t.Error("a state entered at the first point is not a change")
	}
	if d := findChange(evs, changeKindNode, "Pod evicted"); d == nil || d.Workload != "checkout" || d.Object != "checkout-7d9f8-fghij" {
		t.Errorf("eviction = %+v", d)
	}
	if sc := findChange(evs, changeKindScaling, "Scaled up 3 → 6"); sc == nil || !strings.Contains(sc.Detail, "autoscaler checkout") {
		t.Errorf("scaling = %+v in %+v", sc, evs)
	}
	if findChange(evs, changeKindScaling, "Briefly scaled up to 9") == nil {
		t.Errorf("no peak in %+v", evs)
	}
	if ro := findChange(evs, changeKindRollout, "aborted"); ro == nil || ro.Severity != changeSeverityCritical {
		t.Errorf("rollout = %+v", ro)
	}
}

func TestDescribeRestart(t *testing.T) {
	title, detail, sev := describeRestart(1, []string{"Error"}, 1, true, "OOMKilled")
	if title != "Restarted: Error" || sev != changeSeverityWarning || detail != "Last termination: exit code 1." {
		t.Errorf("got %q %q %q", title, detail, sev)
	}
	title, detail, _ = describeRestart(1, nil, 0, false, "OOMKilled")
	if title != "Restarted" || detail != "" {
		t.Errorf("no reason: %q %q", title, detail)
	}
}

func TestNodeChanges(t *testing.T) {
	a := newTimelineApp()
	node := func(n string) map[string]string { return map[string]string{"node": n} }
	taint := func(n, key string) map[string]string { return map[string]string{"node": n, "key": key} }
	s := changeSeries{
		legNodeCreated: {
			series(node("pool-new"), [2]float64{2100, 2050}, [2]float64{2160, 2050}),
			series(node("pool-other"), [2]float64{2100, 2040}),
		},
		legTaintOn: {
			// Not ready while joining: part of being added.
			series(taint("pool-new", "node.kubernetes.io/not-ready"), [2]float64{2100, 1}),
			series(taint("pool-old", "node.kubernetes.io/disk-pressure"), [2]float64{2400, 1}),
			series(taint("pool-old", "ToBeDeletedByClusterAutoscaler"), [2]float64{3000, 1}),
		},
		legCordoned:    {series(node("pool-old"), [2]float64{3000, 1})},
		legNodeRemoved: {series(node("pool-old"), [2]float64{3300, 1})},
		// Uncordoned as it went: not a change of its own.
		legUncordoned: {series(node("pool-old"), [2]float64{3300, 1})},
	}
	nodes := map[string]bool{"pool-new": true, "pool-old": true}
	evs := a.nodeChanges(s, nodes, time.Minute, time.Unix(2000, 0), time.Unix(4000, 0), 2000)
	if added := findChange(evs, changeKindNode, "Node added"); added == nil || added.Time != 2050 || added.Approx != 0 {
		t.Errorf("added = %+v", added)
	}
	if findChange(evs, changeKindNode, "Node not ready") != nil {
		t.Error("a joining node's not-ready taint is not a change")
	}
	if p := findChange(evs, changeKindNode, "disk pressure"); p == nil || p.Scope != changeScopeNode {
		t.Errorf("pressure = %+v", p)
	}
	if findChange(evs, changeKindNode, "cluster autoscaler") == nil || findChange(evs, changeKindNode, "Node cordoned") == nil {
		t.Errorf("drain missing in %+v", evs)
	}
	if rm := findChange(evs, changeKindNode, "Node removed"); rm == nil || rm.Time != 3240 || rm.Approx != 60 {
		t.Errorf("removed = %+v", rm)
	}
	if findChange(evs, changeKindNode, "uncordoned") != nil {
		t.Error("uncordoned at removal is not a change")
	}
	for _, e := range evs {
		if e.Object == "pool-other" {
			t.Errorf("a node the pods never ran on: %+v", e)
		}
	}
	if got := a.nodeChanges(s, nil, time.Minute, time.Unix(2000, 0), time.Unix(4000, 0), 2000); got != nil {
		t.Errorf("no pods, no nodes: %+v", got)
	}
}

func TestNamespaceChanges(t *testing.T) {
	a := newTimelineApp()
	s := changeSeries{
		legConfigNew: {series(map[string]string{"configmap": "checkout-env"}, [2]float64{5100, 5070})},
		legConfigMap: {series(map[string]string{"configmap": "shared-flags"}, [2]float64{5160, 9})},
		legArgoSync: {
			series(map[string]string{"name": "prod-checkout", "phase": "Succeeded"}, [2]float64{5220, 1}),
			series(map[string]string{"name": "orders", "phase": "Failed"}, [2]float64{5280, 2}),
		},
		legArgoHealth: {
			series(map[string]string{"name": "prod-checkout", "health_status": "Healthy"}, [2]float64{5000, 1}, [2]float64{5460, 1}),
			series(map[string]string{"name": "prod-checkout", "health_status": "Degraded"}, [2]float64{5400, 1}),
		},
	}
	evs := a.namespaceChanges(changeTarget{namespace: "shop", service: "checkout"}, s, time.Minute, time.Unix(5000, 0), time.Unix(6000, 0), 5000)
	if c := findChange(evs, changeKindConfig, "ConfigMap created"); c == nil || c.Scope != changeScopeService || c.Time != 5070 {
		t.Errorf("created = %+v", c)
	}
	if c := findChange(evs, changeKindConfig, "ConfigMap changed"); c == nil || c.Scope != changeScopeNamespace || c.Object != "shared-flags" {
		t.Errorf("changed = %+v", c)
	}
	if s := findChange(evs, changeKindSync, "synced prod-checkout"); s == nil || s.Scope != changeScopeService || !strings.Contains(s.Detail, "no revision") {
		t.Errorf("sync = %+v", s)
	}
	if f := findChange(evs, changeKindSync, "sync failed: orders"); f == nil || f.Severity != changeSeverityWarning || f.Count != 2 {
		t.Errorf("failed sync = %+v", f)
	}
	if findChange(evs, changeKindSync, "degraded") == nil || findChange(evs, changeKindSync, "healthy again") == nil {
		t.Errorf("health in %+v", evs)
	}
	if len(evs) != 6 {
		t.Errorf("want 6 changes (Healthy at the first point is none), got %d: %+v", len(evs), evs)
	}
}

func TestBuildDeployMarkersClassifiesConfigChanges(t *testing.T) {
	from, to := time.Unix(10_000, 0), time.Unix(20_000, 0)
	created := []queries.PromResult{
		series(map[string]string{"replicaset": "checkout-aaaaa"}, [2]float64{12_000, 9_000}),
		series(map[string]string{"replicaset": "checkout-bbbbb"}, [2]float64{12_000, 11_000}),
		series(map[string]string{"replicaset": "checkout-ccccc"}, [2]float64{18_000, 15_000}),
	}
	images := []queries.PromResult{
		{Metric: map[string]string{"replicaset": "checkout-aaaaa", "image_spec": "reg/checkout:1.4.1"}},
		{Metric: map[string]string{"replicaset": "checkout-bbbbb", "image_spec": "reg/checkout:1.4.2"}},
		{Metric: map[string]string{"replicaset": "checkout-ccccc", "image_spec": "reg/checkout:1.4.2"}},
	}
	got := buildDeployMarkers(created, images, from, to)
	want := []DeployMarker{
		{Time: 11_000, ReplicaSet: "checkout-bbbbb", Version: "1.4.2", Change: deployChangeImage, Previous: "1.4.1"},
		{Time: 15_000, ReplicaSet: "checkout-ccccc", Version: "1.4.2", Change: deployChangeConfig, Previous: "1.4.2"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("deploys = %+v, want %+v", got, want)
	}
	if ev := deployEvent(got[1], "checkout", changeScopeService); ev.Kind != changeKindConfig || !strings.Contains(ev.Title, "same image 1.4.2") {
		t.Errorf("config event = %+v", ev)
	}
	if ev := deployEvent(got[0], "checkout", changeScopeService); ev.Kind != changeKindDeploy || ev.Title != "Deploy 1.4.2" || !strings.Contains(ev.Detail, "replacing 1.4.1") {
		t.Errorf("deploy event = %+v", ev)
	}
}

func TestNamespaceDeployEvents(t *testing.T) {
	from, to := time.Unix(10_000, 0), time.Unix(20_000, 0)
	created := []queries.PromResult{
		series(map[string]string{"replicaset": "orders-aaaaa", "owner_name": "orders"}, [2]float64{12_000, 9_000}),
		series(map[string]string{"replicaset": "orders-bbbbb", "owner_name": "orders"}, [2]float64{12_000, 11_000}),
		series(map[string]string{"replicaset": "cart-ccccc", "owner_name": "cart"}, [2]float64{18_000, 15_000}),
	}
	images := []queries.PromResult{
		{Metric: map[string]string{"replicaset": "orders-aaaaa", "container": "orders", "image_spec": "reg/orders:1"}},
		{Metric: map[string]string{"replicaset": "orders-aaaaa", "container": "proxy", "image_spec": "reg/proxy:9"}},
		{Metric: map[string]string{"replicaset": "orders-bbbbb", "container": "orders", "image_spec": "reg/orders:2"}},
		{Metric: map[string]string{"replicaset": "orders-bbbbb", "container": "proxy", "image_spec": "reg/proxy:9"}},
		{Metric: map[string]string{"replicaset": "cart-ccccc", "container": "app", "image_spec": "reg/cart:7"}},
	}
	evs := namespaceDeployEvents(created, images, "container", from, to)
	if len(evs) != 2 {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].Workload != "cart" || evs[0].Title != "Deploy 7" || evs[0].Scope != changeScopeNamespace {
		t.Errorf("cart = %+v", evs[0])
	}
	if evs[1].Workload != "orders" || evs[1].Title != "Deploy 2" || !strings.Contains(evs[1].Detail, "replacing 1") {
		t.Errorf("orders (sidecar ignored) = %+v", evs[1])
	}
}

func TestWorkloadOf(t *testing.T) {
	cases := map[[2]string]string{
		{"Pod", "checkout-7d9f8c-abcde"}:  "checkout",
		{"Pod", "web-app-7d9f8c-abcde"}:   "web-app",
		{"Pod", "kafka-0"}:                "kafka",
		{"ReplicaSet", "checkout-7d9f8"}:  "checkout",
		{"HorizontalPodAutoscaler", "ab"}: "ab",
		{"Pod", "single"}:                 "single",
	}
	for in, want := range cases {
		if got := workloadOf(in[0], in[1]); got != want {
			t.Errorf("workloadOf(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestPickEventJob(t *testing.T) {
	if got := pickEventJob([]string{"loki.source.kubernetes.pods", "integrations/kubernetes/eventhandler"}); got != "integrations/kubernetes/eventhandler" {
		t.Errorf("known job: %q", got)
	}
	if got := pickEventJob([]string{"apps", "cluster-events-shipper"}); got != "cluster-events-shipper" {
		t.Errorf("any job with event in it: %q", got)
	}
	if got := pickEventJob([]string{"apps"}); got != "" {
		t.Errorf("no event job: %q", got)
	}
}

func TestWarningEventsQuery(t *testing.T) {
	a := newTimelineApp()
	s := &k8sEventStream{job: "kubernetes-events", selector: `{job="kubernetes-events"}`, nsLabel: "namespace", envLabel: true}
	q := a.warningEventsQuery(s, changeTarget{namespace: "shop", service: "web.app"}, "prod")
	for _, want := range []string{
		`{job="kubernetes-events", namespace="shop", ` + a.otelCfg.Labels.DeploymentEnv + `="prod"}`,
		"|= `type=Warning` | logfmt | type=\"Warning\"",
		"| name=~`web\\.app|keda-hpa-web\\.app|web\\.app-" + k8sPodSuffix + "`",
	} {
		if !strings.Contains(q, want) {
			t.Errorf("query lacks %q:\n%s", want, q)
		}
	}
	s = &k8sEventStream{job: "events", json: true}
	q = a.warningEventsQuery(s, changeTarget{namespace: "shop"}, "prod")
	if !strings.Contains(q, "| json") || !strings.Contains(q, "| namespace=`shop`") || strings.Contains(q, "name=~") || strings.Contains(q, "prod") {
		t.Errorf("JSON stream without labels, whole namespace:\n%s", q)
	}
}

// A service's pods and objects are told from a sibling's by the parts Kubernetes generates: the
// StatefulSet checkout-redis (pods checkout-redis-0) or the Job checkout-migrate are not checkout's.
func TestServiceObjectPatternsSkipSiblings(t *testing.T) {
	pods := regexp.MustCompile("^(?:" + podNamePattern("checkout") + ")$")
	objects := regexp.MustCompile("^(?:" + eventObjectPattern("checkout") + ")$")
	long := strings.Repeat("c", 50)
	longPods := regexp.MustCompile("^(?:" + podNamePattern(long) + ")$")
	for _, name := range []string{
		"checkout-5f7b9c8d64-x2k4p", // Deployment or Rollout
		"checkout-0", "checkout-12", // StatefulSet
		"checkout-x7k2p",          // Job
		"checkout-29421840-x7k2p", // a CronJob's Job
	} {
		if !pods.MatchString(name) || !objects.MatchString(name) {
			t.Errorf("%s is the service's pod", name)
		}
	}
	// Over 58 characters the ReplicaSet's name is cut before the pod's id is added.
	if name := long + "-5f7b9c8" + "x2k4p"; !longPods.MatchString(name) {
		t.Errorf("%s is the service's pod", name)
	}
	for _, name := range []string{"checkout", "checkout-5f7b9c8d64", "keda-hpa-checkout", "checkout-29421840"} {
		if !objects.MatchString(name) {
			t.Errorf("%s is the service's object", name)
		}
	}
	for _, name := range []string{
		"checkout-redis-0", "checkout-redis", "checkout-worker-5f7b9c8d64-x2k4p", "checkout-worker-x7k2p",
		"checkout-migrate-x7k2p", "checkout-api-0",
	} {
		if pods.MatchString(name) || objects.MatchString(name) {
			t.Errorf("%s is a sibling's, not the service's", name)
		}
	}
}

func TestGroupWarningEvents(t *testing.T) {
	streams := []lokiStream{
		{Stream: map[string]string{"job": "kubernetes-events", "kind": "Pod", "name": "checkout-7d9f8-abcde", "reason": "Unhealthy", "msg": "Readiness probe failed"},
			Values: [][2]string{{"1700000065000000000", "x"}, {"1700000010000000000", "x"}}},
		{Stream: map[string]string{"job": "kubernetes-events", "kind": "Pod", "name": "checkout-7d9f8-fghij", "reason": "Unhealthy", "msg": "Liveness probe failed"},
			Values: [][2]string{{"1700000030000000000", "x"}}},
		// The parser's fields did not come back as labels: read from the line.
		{Stream: map[string]string{"job": "kubernetes-events"},
			Values: [][2]string{{"1700000040000000000", `name=checkout kind=HorizontalPodAutoscaler reason=FailedGetResourceMetric type=Warning msg="no metrics"`}}},
		{Stream: map[string]string{"job": "kubernetes-events"},
			Values: [][2]string{{"1700000050000000000", `{"name":"checkout-7d9f8","kind":"ReplicaSet","reason":"FailedCreate","type":"Warning","msg":"quota"}`}}},
	}
	evs, lines := groupWarningEvents(streams, changeScopeService)
	if lines != 5 {
		t.Errorf("lines = %d", lines)
	}
	var probe *ChangeEvent
	for i := range evs {
		if evs[i].Title == "Unhealthy (Pod)" && evs[i].Time < 1700000060 {
			probe = &evs[i]
		}
	}
	if probe == nil || probe.Count != 2 || probe.Workload != "checkout" || probe.Time != 1700000030 || probe.Detail != "Liveness probe failed" {
		t.Errorf("probe group (one minute, one workload) = %+v", probe)
	}
	if hpa := findChange(evs, changeKindEvent, "FailedGetResourceMetric"); hpa == nil || hpa.Detail != "no metrics" || hpa.Workload != "checkout" {
		t.Errorf("logfmt line = %+v", hpa)
	}
	if rs := findChange(evs, changeKindEvent, "FailedCreate (ReplicaSet)"); rs == nil || rs.Workload != "checkout" {
		t.Errorf("json line = %+v", rs)
	}
	if late := findChange(evs, changeKindEvent, "Unhealthy"); late == nil {
		t.Fatal("no Unhealthy")
	}
	var nextMinute int
	for _, e := range evs {
		if e.Title == "Unhealthy (Pod)" && e.Time == 1700000065 {
			nextMinute++
		}
	}
	if nextMinute != 1 {
		t.Errorf("the next minute is its own group: %+v", evs)
	}
}

func TestMergeRangeResults(t *testing.T) {
	a := []queries.PromResult{series(map[string]string{"k": "x"}, [2]float64{100, 1}, [2]float64{160, 2})}
	b := []queries.PromResult{
		series(map[string]string{"k": "x"}, [2]float64{160, 3}, [2]float64{220, 4}),
		series(map[string]string{"k": "y"}, [2]float64{40, 9}),
	}
	got := mergeRangeResults(100, 300, a, b)
	if len(got) != 1 {
		t.Fatalf("y has no point in range: %+v", got)
	}
	vals := got[0].Values
	if len(vals) != 3 || vals[1].Float() != 3 || vals[2].Timestamp() != 220 {
		t.Errorf("merged = %+v", vals)
	}
}

func TestSettledRangeQueryKeepsTheSettledPart(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var ranges [][2]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mu.Lock()
		ranges = append(ranges, [2]string{r.FormValue("start"), r.FormValue("end")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "matrix", Result: []queries.PromResult{
			series(map[string]string{"k": "x"}, [2]float64{1_699_990_000, 1}),
		}}})
	}))
	t.Cleanup(srv.Close)
	prom := queries.NewPrometheusClient(srv.URL, "")
	now := time.Unix(1_700_000_000, 0)
	start, end := now.Add(-3*time.Hour).Truncate(time.Minute), now
	for i := 0; i < 2; i++ {
		if _, err := settledRangeQuery(context.Background(), prom, "up", start, end, time.Minute, now); err != nil {
			t.Fatal(err)
		}
	}
	// First call: the settled hours and the rest; second call: the rest only.
	if got := calls.Load(); got != 3 {
		t.Errorf("calls = %d, want 3 (%v)", got, ranges)
	}
	// A window too recent to have settled hours is one plain query.
	calls.Store(0)
	if _, err := settledRangeQuery(context.Background(), prom, "up", now.Add(-5*time.Minute), now, time.Minute, now); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Errorf("recent window: %d calls", calls.Load())
	}
}

func TestFinishChanges(t *testing.T) {
	var all []ChangeEvent
	for i := 0; i < changeMaxEvents+10; i++ {
		all = append(all, ChangeEvent{Time: int64(1000 + i), Kind: changeKindRestart})
	}
	all = append(all, ChangeEvent{Time: 10, Kind: changeKindDeploy})
	got := finishChanges(all, time.Unix(500, 0), time.Unix(100_000, 0), time.Unix(100_000, 0), time.Unix(100_000, 0))
	if len(got) != changeMaxEvents || got[0].Time != 1010 || got[len(got)-1].Time != int64(1000+changeMaxEvents+9) {
		t.Errorf("kept %d, first %d", len(got), got[0].Time)
	}
}

// A 24h window ending now, 7 minutes past a 10-minute boundary: the query's last point is 3
// minutes after to, and a scale-up seen there happened in the window's last 7 minutes. It is kept,
// at to, with the part of the step inside the window; an exact change after to is not.
func TestFinishChangesKeepsTheLastPartialStep(t *testing.T) {
	a := newTimelineApp()
	to := time.Unix(1_765_539_600+7*60, 0) // 1_765_539_600 is on the 10-minute grid
	from := to.Add(-24 * time.Hour)
	step := changeEventStep(from, to)
	start, end := alignRange(from, to, step)
	if !end.After(to) {
		t.Fatalf("end %v is not past to %v", end, to)
	}
	lbl := map[string]string{"horizontalpodautoscaler": "checkout", "scaletargetref_name": "checkout"}
	s := changeSeries{
		legScaledTo:   {series(lbl, [2]float64{float64(end.Unix()), 6})},
		legScaledFrom: {series(lbl, [2]float64{float64(end.Unix()), 3})},
	}
	evs := a.workloadChanges(changeTarget{namespace: "shop", service: "checkout"}, s, step, start.Unix())
	if len(evs) != 1 {
		t.Fatalf("changes = %+v", evs)
	}
	evs = append(evs, ChangeEvent{Time: to.Unix() + 60, Kind: changeKindEvent, Title: "after the window"})
	got := finishChanges(evs, from, to, end, to.Add(time.Second)) // answered just after to
	if len(got) != 1 || got[0].Kind != changeKindScaling {
		t.Fatalf("kept = %+v, want the scale-up only", got)
	}
	if got[0].Time != to.Unix() || got[0].Approx != 7*60 {
		t.Errorf("scale-up at %d within %ds, want at to (%d) within the window's last 420s", got[0].Time, got[0].Approx, to.Unix())
	}
}

// A window that ended minutes ago, in the step its last point closes: that point is still ahead
// of now, but it has seen the minutes after to. A change seen there may be from after the window
// and is dropped, not shown at the window's end. A 24h window ending 3 minutes ago (10-minute
// step) showed a change from 2 minutes ago at to; a 72h one ending 15 minutes ago is settled,
// and kept that answer for 2 hours.
func TestFinishChangesDropsTheLastStepOfAWindowThatEndedMinutesAgo(t *testing.T) {
	grid := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) // on the 10- and 30-minute grids
	for _, tc := range []struct {
		name     string
		from, to time.Time
		ago      time.Duration
	}{
		{"a 24h window ending 3 minutes ago", grid.Add(-24 * time.Hour).Add(4 * time.Minute), grid.Add(4 * time.Minute), 3 * time.Minute},
		{"a 72h window ending 15 minutes ago", grid.Add(-72 * time.Hour).Add(time.Minute), grid.Add(time.Minute), 15 * time.Minute},
	} {
		step := changeEventStep(tc.from, tc.to)
		_, end := alignRange(tc.from, tc.to, step)
		now := tc.to.Add(tc.ago)
		if end.Before(now) {
			t.Fatalf("%s: end %v is before now %v: the case is not exercised", tc.name, end, now)
		}
		seen := ChangeEvent{Time: end.Unix(), Approx: int64(step.Seconds()), Kind: changeKindScaling, Title: "scaled"}
		exact := ChangeEvent{Time: tc.to.Unix() - 60, Kind: changeKindDeploy, Title: "deploy"}

		got := finishChanges([]ChangeEvent{seen, exact}, tc.from, tc.to, end, now)
		if len(got) != 1 || got[0].Kind != changeKindDeploy {
			t.Errorf("%s: kept %+v, want the deploy inside the window only", tc.name, got)
		}
	}
}

func TestEndsAboutNow(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		to   time.Time
		want bool
	}{
		{now, true},
		{now.Add(-30 * time.Second), true},
		{now.Add(5 * time.Second), true},
		{now.Add(-time.Minute), false},
		{now.Add(-3 * time.Minute), false},
	} {
		if got := endsAboutNow(tc.to, now); got != tc.want {
			t.Errorf("endsAboutNow(now%+v) = %v, want %v", tc.to.Sub(now), got, tc.want)
		}
	}
}

// A window that ended in the past: the query's last point, past to, also saw the data after
// to, so a change seen there may be from after the window. A deploy at 12:08 must not show at
// the 12:05 end of the window "within the 5m before": it is dropped. Same for the Investigate
// change tool's 7-day windows with their 1-hour step.
func TestFinishChangesDropsTheLastStepOfAPastWindow(t *testing.T) {
	grid := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		from, to time.Time
	}{
		{"an absolute window ending 12:05", grid.Add(-24 * time.Hour).Add(5 * time.Minute), grid.Add(5 * time.Minute)},
		{"a 7-day window", grid.Add(-7 * 24 * time.Hour).Add(5 * time.Minute), grid.Add(5 * time.Minute)},
	} {
		step := changeEventStep(tc.from, tc.to)
		_, end := alignRange(tc.from, tc.to, step)
		if !end.After(tc.to) {
			t.Fatalf("%s: end %v is not past to %v", tc.name, end, tc.to)
		}
		seen := ChangeEvent{Time: end.Unix(), Approx: int64(step.Seconds()), Kind: changeKindRollout, Title: "rollout"}
		inside := ChangeEvent{Time: end.Unix() - int64(step.Seconds()), Approx: int64(step.Seconds()), Kind: changeKindRestart}

		got := finishChanges([]ChangeEvent{seen, inside}, tc.from, tc.to, end, end.Add(time.Hour))
		if len(got) != 1 || got[0].Kind != changeKindRestart {
			t.Errorf("%s, answered after its last point: kept %+v, want the change of the last whole step only", tc.name, got)
		}
		// While the last point is still ahead, nothing after to exists yet: the change is kept at to.
		got = finishChanges([]ChangeEvent{seen, inside}, tc.from, tc.to, end, tc.to.Add(time.Second))
		if len(got) != 2 || got[1].Time != tc.to.Unix() || got[1].Approx != 5*60 {
			t.Errorf("%s, answered at to: kept %+v, want the rollout at to within the last 5m", tc.name, got)
		}
	}
}

func TestFormatChangeEventsNearestFirst(t *testing.T) {
	r := ChangesResponse{
		Changes: []ChangeEvent{
			{Time: 1_700_000_000, Kind: changeKindDeploy, Scope: changeScopeService, Severity: changeSeverityInfo, Title: "Deploy 1.2.0", Object: "checkout-aaaaa"},
			{Time: 1_700_003_000, Approx: 60, Kind: changeKindRestart, Scope: changeScopeService, Severity: changeSeverityCritical, Title: "Restarted: OOMKilled", Object: "checkout-aaaaa-bbbbb", Workload: "checkout"},
		},
		Sources:    []ChangeSource{{Kind: changeKindSync, Source: "Argo CD metrics"}},
		Incomplete: []string{"nodes"},
	}
	text := formatChangeEvents(r, time.Unix(1_700_002_900, 0))
	if strings.Index(text, "OOMKilled") > strings.Index(text, "Deploy 1.2.0") {
		t.Errorf("nearest first:\n%s", text)
	}
	for _, want := range []string{"INCOMPLETE: no answer for nodes", "Not checked, no data: sync (Argo CD metrics)", "(within the 1m before)", "of checkout"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(formatChangeEvents(ChangesResponse{}, time.Time{}), "No changes found.") {
		t.Error("empty list")
	}
}

// changeTestServer answers detection with every change metric, the deploy and workload queries
// with canned series, and records the queries.
func changeTestServer(t *testing.T, a *App, failNodes bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		var result []queries.PromResult
		switch {
		case strings.HasPrefix(q, "group by (__name__)"):
			for _, n := range a.changeMetricNames() {
				result = append(result, queries.PromResult{Metric: map[string]string{"__name__": n}})
			}
		case strings.Contains(q, `"nodeCordoned"`):
			if failNodes {
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
		case strings.Contains(q, `"restarts"`):
			result = []queries.PromResult{
				series(map[string]string{timelineSeriesLabel: legRestarts, "namespace": "shop", "pod": "checkout-7d9f8-abcde", "container": "checkout"},
					[2]float64{1_700_000_600, 1}),
				series(map[string]string{timelineSeriesLabel: legPodNode, "node": "pool-a"}, [2]float64{1_700_000_600, 1}),
			}
		case strings.Contains(q, "kube_replicaset_created"):
			result = []queries.PromResult{series(map[string]string{"replicaset": "checkout-7d9f8"}, [2]float64{1_700_000_600, 1_700_000_300})}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "matrix", Result: result}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestChangeEventsEndToEnd(t *testing.T) {
	a := newTimelineApp()
	srv := changeTestServer(t, a, true)
	from := time.Unix(1_700_000_000, 0)
	resp := a.changeEvents(context.Background(), changeEventSources{prom: queries.NewPrometheusClient(srv.URL, "")},
		changeTarget{namespace: "shop", service: "checkout"}, "", from, from.Add(time.Hour))
	if findChange(resp.Changes, changeKindRestart, "Restarted") == nil || findChange(resp.Changes, changeKindDeploy, "Deploy") == nil {
		t.Errorf("changes = %+v", resp.Changes)
	}
	if len(resp.Incomplete) != 1 || resp.Incomplete[0] != "nodes" || !resp.uncacheable() {
		t.Errorf("incomplete = %v", resp.Incomplete)
	}
	if resp.Step != 60 || len(resp.Sources) != 9 {
		t.Errorf("step %d, sources %+v", resp.Step, resp.Sources)
	}
	for _, s := range resp.Sources {
		if s.Kind == changeKindEvent && s.Available {
			t.Error("no Loki, no events")
		}
		if s.Kind == changeKindSecurity && s.Available {
			t.Error("no Loki, no Falco events")
		}
	}
}

func TestChangeEventsHandlers(t *testing.T) {
	a := newTimelineApp()
	a.respCache = newResponseCache()
	srv := changeTestServer(t, a, false)
	a.promClient = queries.NewPrometheusClient(srv.URL, "")
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	for _, path := range []string{"/services/shop/checkout/changes", "/namespaces/shop/changes"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?from=1700000000&to=1700003600", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		var resp ChangesResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.From != 1_700_000_000 || resp.Changes == nil {
			t.Errorf("%s: %+v", path, resp)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/services/shop/checkout/changes?from=1700003600&to=1700000000", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("reversed window: %d", rec.Code)
	}
}

func TestDetectChangeSourcesImpliesEventLikeMetrics(t *testing.T) {
	a := newTimelineApp()
	k := a.otelCfg.Runtime.Kube
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(queries.PromResponse{Status: "success", Data: queries.PromData{ResultType: "vector", Result: []queries.PromResult{
			{Metric: map[string]string{"__name__": k.PodInfo}},
			{Metric: map[string]string{"__name__": a.otelCfg.Runtime.Container.Restarts}},
		}}})
	}))
	t.Cleanup(srv.Close)
	avail := a.detectChangeSources(context.Background(), queries.NewPrometheusClient(srv.URL, ""))
	for _, m := range []string{k.WaitingReason, k.PodDisruptionReason, k.LastTerminatedReason, k.LastTerminatedExitCode} {
		if !avail.has(m) {
			t.Errorf("%s exists only while something happens: assumed with its exporter", m)
		}
	}
	if avail.has(a.otelCfg.Runtime.Argo.RolloutPhase) {
		t.Error("no Argo Rollouts metrics")
	}
	report := a.changeSourceReport(avail, nil)
	for _, s := range report {
		if s.Kind == changeKindRollout && (s.Available || s.Note == "") {
			t.Errorf("rollout source = %+v", s)
		}
		if s.Kind == changeKindRestart && !s.Available {
			t.Errorf("restart source = %+v", s)
		}
	}
}
