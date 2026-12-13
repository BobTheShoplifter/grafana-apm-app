package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The change list's other sources: deploys (ReplicaSets), and Kubernetes Warning events from an
// event stream in Loki.

// --- Deploys ---------------------------------------------------------------------------------

// deployChanges lists the rollouts in [from, to] as changes: the service's (deploys.go), or every
// workload's in the namespace.
func (a *App) deployChanges(ctx context.Context, prom *queries.PrometheusClient, t changeTarget, from, to time.Time) ([]ChangeEvent, error) {
	if t.wholeNamespace() {
		return a.namespaceDeploys(ctx, prom, t.namespace, from, to)
	}
	resp := a.deployMarkers(ctx, prom, t.namespace, t.service, from, to)
	for _, s := range resp.Incomplete {
		if s == "deploys" {
			return nil, fmt.Errorf("deploy query failed")
		}
	}
	out := make([]ChangeEvent, 0, len(resp.Deploys))
	for _, d := range resp.Deploys {
		out = append(out, deployEvent(d, t.service, changeScopeService))
	}
	return out, nil
}

// deployEvent words a rollout as a change: a new version, or a new ReplicaSet with the same image.
func deployEvent(d DeployMarker, workload, scope string) ChangeEvent {
	ev := ChangeEvent{Time: d.Time, Kind: changeKindDeploy, Scope: scope, Workload: workload, Object: d.ReplicaSet,
		Severity: changeSeverityInfo, Source: changeSourceReplicaSets, Version: d.Version}
	switch {
	case d.Change == deployChangeConfig:
		ev.Kind = changeKindConfig
		ev.Title = "Config change"
		if d.Version != "" {
			ev.Title += " (same image " + d.Version + ")"
		}
		ev.Detail = "New ReplicaSet " + d.ReplicaSet + " with the previous image: an env, config or pod spec change."
	case d.Version != "":
		ev.Title = "Deploy " + d.Version
		ev.Detail = "New ReplicaSet " + d.ReplicaSet
		if d.Previous != "" && d.Previous != d.Version {
			ev.Detail += ", replacing " + d.Previous
		}
		ev.Detail += "."
	default:
		ev.Title = "Deploy"
		ev.Detail = "New ReplicaSet " + d.ReplicaSet + "."
	}
	return ev
}

// namespaceDeployQueries builds the namespace's deploy queries: every ReplicaSet's creation time
// with its owner, and the images its pods ran. Plain samples at the deploy step: ReplicaSets stay
// for the workload's revision history, so a coarse step still sees each.
func (a *App) namespaceDeployQueries(namespace string) (created, images string) {
	k := a.otelCfg.Runtime.Kube
	nsLabel := a.otelCfg.Runtime.Labels.Namespace
	ns := fmt.Sprintf(`%s="%s"`, nsLabel, namespace)
	created = fmt.Sprintf(`max by (replicaset, owner_name) (%s{%s} * on (%s, replicaset) group_left (owner_name) max by (%s, replicaset, owner_name) (%s{%s, owner_kind!=""}))`,
		k.ReplicaSetCreated, ns, nsLabel, nsLabel, k.ReplicaSetOwner, ns)
	images = fmt.Sprintf(`max by (replicaset, %s, image_spec, image) (label_replace(%s{%s}, "replicaset", "$1", "pod", "(.+)-[a-z0-9]+"))`,
		a.otelCfg.Runtime.Container.ContainerLabel, k.ContainerInfo, ns)
	return created, images
}

// namespaceDeploys lists the rollouts of every workload in the namespace.
func (a *App) namespaceDeploys(ctx context.Context, prom *queries.PrometheusClient, namespace string, from, to time.Time) ([]ChangeEvent, error) {
	step := deployStep(from, to)
	start, end := alignRange(from, to, step)
	createdQ, imagesQ := a.namespaceDeployQueries(namespace)
	var created, images []queries.PromResult
	var createdErr, imagesErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		created, createdErr = settledRangeQuery(ctx, prom, createdQ, start, end, step, time.Now())
	}()
	go func() {
		defer wg.Done()
		images, imagesErr = settledRangeQuery(ctx, prom, imagesQ, start, end, step, time.Now())
	}()
	wg.Wait()
	if createdErr != nil {
		return nil, createdErr
	}
	if imagesErr != nil {
		log.DefaultLogger.Warn("namespace deploy versions query failed", "error", imagesErr)
	}
	return namespaceDeployEvents(created, images, a.otelCfg.Runtime.Container.ContainerLabel, from, to), nil
}

// namespaceDeployEvents groups ReplicaSets by owner and lists each owner's rollouts. A pod's image
// is its container named after the workload, or its only container. Pure.
func namespaceDeployEvents(created, images []queries.PromResult, containerLabel string, from, to time.Time) []ChangeEvent {
	byOwner := map[string][]queries.PromResult{}
	ownerOf := map[string]string{}
	for _, r := range created {
		owner := r.Metric["owner_name"]
		if owner == "" {
			continue
		}
		byOwner[owner] = append(byOwner[owner], r)
		ownerOf[r.Metric["replicaset"]] = owner
	}
	containers := map[string]map[string]bool{}
	for _, r := range images {
		rs := r.Metric["replicaset"]
		if containers[rs] == nil {
			containers[rs] = map[string]bool{}
		}
		containers[rs][r.Metric[containerLabel]] = true
	}
	imagesOf := map[string][]queries.PromResult{}
	for _, r := range images {
		rs := r.Metric["replicaset"]
		owner, ok := ownerOf[rs]
		if !ok {
			continue
		}
		c := r.Metric[containerLabel]
		if c != owner && (containers[rs][owner] || len(containers[rs]) > 1) {
			continue // a sidecar
		}
		imagesOf[owner] = append(imagesOf[owner], r)
	}
	owners := make([]string, 0, len(byOwner))
	for o := range byOwner {
		owners = append(owners, o)
	}
	sort.Strings(owners)
	var out []ChangeEvent
	for _, owner := range owners {
		for _, d := range buildDeployMarkers(byOwner[owner], imagesOf[owner], from, to) {
			out = append(out, deployEvent(d, owner, changeScopeNamespace))
		}
	}
	return out
}

// --- Kubernetes Warning events (Loki) --------------------------------------------------------

// lokiSource is a Loki datasource with the caller's auth.
type lokiSource struct {
	base    string // the datasource proxy URL
	headers http.Header
	token   string
}

// changeHTTP reads Loki for the change list: longer than the health checks' timeout, since an
// event scan over a long window takes a while.
var changeHTTP = &http.Client{Timeout: changeTimeout, Transport: queries.LoopbackAware(nil)}

// get fetches a Loki API path.
func (l *lokiSource) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	applyProxyAuth(req, l.headers, l.token)
	resp, err := changeHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close() //nolint:errcheck
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("loki returned %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	return body, nil
}

// k8sEventStream is the Loki stream Kubernetes events are shipped to.
type k8sEventStream struct {
	selector string // the stream selector, e.g. {job="kubernetes-events"}
	job      string
	// nsLabel is the stream label holding the event's namespace; "" when there is none.
	nsLabel string
	// envLabel is set when the stream carries the environment label.
	envLabel bool
	json     bool // lines are JSON rather than logfmt
}

// eventJobs are the usual job names of Kubernetes event streams, best first: Grafana Alloy's
// loki.source.kubernetes_events, the Kubernetes monitoring Helm chart's event handler, and
// event exporters. Any other job with "event" in its name is tried after them.
var eventJobs = []string{"kubernetes-events", "integrations/kubernetes/eventhandler", "kube-events", "k8s-events", "eventrouter", "event-exporter"}

// pickEventJob picks the event stream's job among a Loki's jobs, or "". Pure.
func pickEventJob(jobs []string) string {
	have := map[string]bool{}
	for _, j := range jobs {
		have[j] = true
	}
	for _, j := range eventJobs {
		if have[j] {
			return j
		}
	}
	sorted := append([]string(nil), jobs...)
	sort.Strings(sorted)
	for _, j := range sorted {
		if strings.Contains(strings.ToLower(j), "event") {
			return j
		}
	}
	return ""
}

var eventStreamAnswers = newChangeMemo[*k8sEventStream]()

// detectEventStream finds the Kubernetes event stream in Loki and how it is labelled, kept for a
// while per datasource and org. nil when there is none (or Loki did not answer).
func (a *App) detectEventStream(ctx context.Context, l *lokiSource) *k8sEventStream {
	s, err := eventStreamAnswers.do(ctx, lokiIdentity(l), changeDetectKeep, func(ctx context.Context) (*k8sEventStream, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		now := time.Now()
		span := url.Values{"start": {strconv.FormatInt(now.Add(-time.Hour).UnixNano(), 10)}, "end": {strconv.FormatInt(now.UnixNano(), 10)}}
		body, err := l.get(ctx, "/loki/api/v1/label/job/values", span)
		if err != nil {
			return nil, err
		}
		var values struct {
			Data []string `json:"data"`
		}
		if err := json.Unmarshal(body, &values); err != nil {
			return nil, err
		}
		job := pickEventJob(values.Data)
		if job == "" {
			return nil, nil
		}
		s := &k8sEventStream{job: job, selector: fmt.Sprintf(`{job=%q}`, job)}
		q := url.Values{"query": {s.selector}, "limit": {"1"}, "direction": {"backward"}, "start": span["start"], "end": span["end"]}
		body, err = l.get(ctx, "/loki/api/v1/query_range", q)
		if err != nil {
			return nil, err
		}
		streams, err := parseLokiStreams(body)
		if err != nil {
			return nil, err
		}
		for _, st := range streams {
			if _, ok := st.Stream[a.otelCfg.Runtime.Labels.Namespace]; ok {
				s.nsLabel = a.otelCfg.Runtime.Labels.Namespace
			}
			if _, ok := st.Stream[a.otelCfg.Labels.DeploymentEnv]; ok {
				s.envLabel = true
			}
			for _, v := range st.Values {
				s.json = strings.HasPrefix(strings.TrimSpace(v[1]), "{")
			}
		}
		return s, nil
	})
	if err != nil {
		log.DefaultLogger.Warn("event stream detection failed", "error", err)
		return nil
	}
	return s
}

// parseLokiStreams reads a Loki streams answer.
func parseLokiStreams(body []byte) ([]lokiStream, error) {
	var resp struct {
		Data struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	if resp.Data.ResultType != "streams" {
		return nil, nil
	}
	var streams []lokiStream
	if err := json.Unmarshal(resp.Data.Result, &streams); err != nil {
		return nil, err
	}
	return streams, nil
}

// The parts Kubernetes adds to a workload's name. A template hash and a pod's id are drawn from
// its own alphabet, without vowels or 0, 1 and 3, so a word ("redis", "worker") is not one.
const (
	// k8sGenerated is one character of that alphabet.
	k8sGenerated = "[bcdfghjklmnpqrstvwxz2456789]"
	// k8sOwnerPart is what a workload adds for its ReplicaSets (the template hash), a CronJob for
	// its Jobs (the scheduled minute) and a StatefulSet for its pods (the ordinal).
	k8sOwnerPart = "[bcdfghjklmnpqrstvwxz0-9]{1,10}"
	// k8sPodSuffix is what follows "<workload>-" in a pod's name: the ordinal, or the pod's id
	// after the owner's part. A name over 58 characters is cut before the id is added, which can
	// leave the id run into a cut hash.
	k8sPodSuffix = "(" + k8sOwnerPart + "|(" + k8sOwnerPart + "-)?" + k8sGenerated + "{5,15})"
)

// eventObjectPattern matches the names of a service's objects in its events: the workload and its
// autoscaler (named after it, or keda-hpa-<name>), its ReplicaSets (and a CronJob's Jobs) and its
// pods, but not a sibling's (api-redis, api-redis-0 for api). A sibling named from Kubernetes'
// alphabet alone (api-db) still reads as a ReplicaSet of the service. RE2, anchored by LogQL.
// Empty for a namespace target.
func eventObjectPattern(service string) string {
	if service == "" {
		return ""
	}
	s := regexp.QuoteMeta(service)
	return fmt.Sprintf(`%s|keda-hpa-%s|%s-%s`, s, s, s, k8sPodSuffix)
}

// warningEventsQuery builds the LogQL for t's Warning events.
func (a *App) warningEventsQuery(s *k8sEventStream, t changeTarget, environment string) string {
	sel := []string{fmt.Sprintf(`job=%q`, s.job)}
	if s.nsLabel != "" {
		sel = append(sel, fmt.Sprintf(`%s=%q`, s.nsLabel, t.namespace))
	}
	if s.envLabel && environment != "" {
		if m := envMatcher(a.otelCfg.Labels.DeploymentEnv, environment); m != "" {
			sel = append(sel, m)
		}
	}
	q := "{" + strings.Join(sel, ", ") + "}"
	if s.json {
		q += " |= `\"Warning\"` | json"
	} else {
		q += " |= `type=Warning` | logfmt"
	}
	q += ` | type="Warning"`
	if s.nsLabel == "" {
		q += fmt.Sprintf(" | namespace=`%s`", t.namespace)
	}
	if p := eventObjectPattern(t.service); p != "" {
		q += fmt.Sprintf(" | name=~`%s`", p)
	}
	return q
}

// changeEventLines caps the Warning events read: the newest are kept.
const changeEventLines = 500

// warningEvents reads t's Warning events in [from, to] and groups them by minute. truncated is
// set when there were more than changeEventLines.
func (a *App) warningEvents(ctx context.Context, l *lokiSource, s *k8sEventStream, t changeTarget, environment string, from, to time.Time) ([]ChangeEvent, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	q := url.Values{
		"query":     {a.warningEventsQuery(s, t, environment)},
		"start":     {strconv.FormatInt(from.UnixNano(), 10)},
		"end":       {strconv.FormatInt(to.UnixNano(), 10)},
		"limit":     {strconv.Itoa(changeEventLines)},
		"direction": {"backward"},
	}
	body, err := l.get(ctx, "/loki/api/v1/query_range", q)
	if err != nil {
		return nil, false, err
	}
	streams, err := parseLokiStreams(body)
	if err != nil {
		return nil, false, err
	}
	scope := changeScopeService
	if t.wholeNamespace() {
		scope = changeScopeNamespace
	}
	evs, lines := groupWarningEvents(streams, scope)
	return evs, lines >= changeEventLines, nil
}

// eventFields reads an event line's fields: Loki adds the fields its parser extracted to the
// stream's labels (suffixed _extracted when they clash with one), and the line itself is parsed
// for whatever is missing.
func eventFields(labels map[string]string, line string) map[string]string {
	field := func(m map[string]string, name string) string {
		if v, ok := m[name+"_extracted"]; ok {
			return v
		}
		return m[name]
	}
	src := labels
	if field(labels, "reason") == "" {
		src = parseEventLine(line) // the parser's fields did not come back as labels
	}
	out := map[string]string{}
	for _, name := range []string{"kind", "name", "reason", "msg"} {
		out[name] = field(src, name)
	}
	if out["msg"] == "" {
		out["msg"] = field(src, "message")
	}
	return out
}

// parseEventLine parses an event line, JSON or logfmt.
func parseEventLine(line string) map[string]string {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "{") {
		var raw map[string]any
		out := map[string]string{}
		if json.Unmarshal([]byte(line), &raw) == nil {
			for k, v := range raw {
				if s, ok := v.(string); ok {
					out[k] = s
				}
			}
		}
		return out
	}
	return parseLogfmt(line)
}

// groupWarningEvents turns event lines into changes: one per minute, reason and object (pods of
// one workload together), with how many lines it stands for. Returns the line count too. Pure.
func groupWarningEvents(streams []lokiStream, scope string) ([]ChangeEvent, int) {
	type group struct {
		ev     ChangeEvent
		latest int64
	}
	groups := map[string]*group{}
	var order []string
	lines := 0
	for _, st := range streams {
		for _, v := range st.Values {
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				continue
			}
			f := eventFields(st.Stream, v[1])
			kind, name, reason, msg := f["kind"], f["name"], f["reason"], f["msg"]
			workload := workloadOf(kind, name)
			lines++
			at := ns / int64(time.Second)
			minute := at / 60 * 60
			key := fmt.Sprintf("%d|%s|%s|%s", minute, reason, kind, workload)
			g, ok := groups[key]
			if !ok {
				title := reason
				if kind != "" {
					title += " (" + kind + ")"
				}
				g = &group{ev: ChangeEvent{Time: at, Kind: changeKindEvent, Scope: scope, Workload: workload, Object: name,
					Title: orDefault(title, "Warning event"), Detail: truncate(msg, 300), Severity: changeSeverityWarning,
					Source: changeSourceEvents}}
				groups[key] = g
				order = append(order, key)
			}
			g.ev.Count++
			if at >= g.latest {
				g.latest = at
				g.ev.Time = at
				g.ev.Object = name
				if msg != "" {
					g.ev.Detail = truncate(msg, 300)
				}
			}
		}
	}
	out := make([]ChangeEvent, 0, len(order))
	for _, k := range order {
		out = append(out, groups[k].ev)
	}
	return out, lines
}
