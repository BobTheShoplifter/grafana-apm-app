package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Runtime threats: Falco's events, as falcosidekick ships them to Loki. Each event is one log
// line in a stream labelled with the rule that fired, its priority, and (for container events)
// k8s_ns_name and k8s_pod_name. The line is the rule's output: a message, then the event's
// fields as key=value pairs, among them container_name, which ties an event to the service's
// own container rather than a sidecar or another workload whose pods share a name prefix.

const (
	// runtimeEventLines caps the events read; the per-rule counts come from a metric query and
	// stay exact past it.
	runtimeEventLines = 500
	// runtimeRulePods caps the pods listed per rule.
	runtimeRulePods = 10
	// runtimeFieldMax and runtimeFieldsMax cap an event's fields: a command line can be long.
	runtimeFieldMax  = 500
	runtimeFieldsMax = 40
	// runtimeDetectReach is how far back detection looks for Falco events.
	runtimeDetectReach = 7 * 24 * time.Hour
)

// RuntimeRule is one Falco rule that fired, with its priority, over the window.
type RuntimeRule struct {
	Rule     string `json:"rule"`
	Priority string `json:"priority"`
	Count    int    `json:"count"`
	// LastSeen is the newest event read (unix ms); 0 when the read list was cut before it.
	LastSeen int64    `json:"lastSeen,omitempty"`
	Pods     []string `json:"pods,omitempty"`
	// Tags are the rule's tags (MITRE ATT&CK tactics and techniques among them).
	Tags []string `json:"tags,omitempty"`
}

// RuntimeEvent is one Falco event.
type RuntimeEvent struct {
	Time      int64             `json:"time"` // unix ms
	Rule      string            `json:"rule"`
	Priority  string            `json:"priority"`
	Namespace string            `json:"namespace,omitempty"`
	Pod       string            `json:"pod,omitempty"`
	Message   string            `json:"message"`
	Fields    map[string]string `json:"fields,omitempty"`
}

// RuntimeSecurity is the runtime events of a service (or a namespace) in a window.
type RuntimeSecurity struct {
	// Rules that fired, most urgent priority first, then by count.
	Rules []RuntimeRule `json:"rules"`
	// Events, newest first, up to runtimeEventLines.
	Events []RuntimeEvent `json:"events"`
	Total  int            `json:"total"`
	// Truncated is set when there were more events than the list holds.
	Truncated bool `json:"truncated,omitempty"`
}

// runtimeTarget is whose events to read: a service's container in a namespace, a whole
// namespace (service ""), or every namespace (both "").
type runtimeTarget struct {
	namespace string
	service   string
	cluster   string // extra stream matchers (clusterMatchers)
	// urgentOnly keeps the events of warning priority and above.
	urgentOnly bool
}

// runtimeSelector is the LogQL for t's events. Pure.
func runtimeSelector(t runtimeTarget) string {
	sel := []string{`rule=~".+"`, `priority=~".+"`}
	if t.urgentOnly {
		sel[1] = `priority=~"(?i)emergency|alert|critical|error|warning"`
	}
	if t.namespace != "" {
		sel = append(sel, "k8s_ns_name="+strconv.Quote(t.namespace))
	} else {
		sel = append(sel, `k8s_ns_name=~".+"`)
	}
	if t.service != "" {
		sel = append(sel, fmt.Sprintf(`k8s_pod_name=~"%s-.+"`, promRegexLiteral(t.service)))
	}
	if t.cluster != "" {
		sel = append(sel, t.cluster)
	}
	q := "{" + strings.Join(sel, ", ") + "}"
	if t.service != "" {
		q += " |~ `container_name=" + regexp.QuoteMeta(t.service) + "( |$)`"
	}
	return q
}

// runtimeCountQuery counts t's events by rule and priority over a window. Pure.
func runtimeCountQuery(t runtimeTarget, window time.Duration) string {
	return fmt.Sprintf(`sum by (rule, priority) (count_over_time(%s [%s]))`, runtimeSelector(t), promDuration(window))
}

// runtimeEvents reads t's Falco events in [from, to]: the per-rule counts and the newest events.
func runtimeEvents(ctx context.Context, l *lokiSource, t runtimeTarget, from, to time.Time) (*RuntimeSecurity, error) {
	ctx, cancel := context.WithTimeout(ctx, securityTimeout)
	defer cancel()
	var counts []queries.PromResult
	var streams []lokiStream
	var countErr, streamErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		body, err := l.get(ctx, "/loki/api/v1/query", url.Values{
			"query": {runtimeCountQuery(t, to.Sub(from))},
			"time":  {strconv.FormatInt(to.UnixNano(), 10)},
		})
		if err != nil {
			countErr = err
			return
		}
		counts, countErr = parseLokiVector(body)
	}()
	go func() {
		defer wg.Done()
		body, err := l.get(ctx, "/loki/api/v1/query_range", url.Values{
			"query":     {runtimeSelector(t)},
			"start":     {strconv.FormatInt(from.UnixNano(), 10)},
			"end":       {strconv.FormatInt(to.UnixNano(), 10)},
			"limit":     {strconv.Itoa(runtimeEventLines)},
			"direction": {"backward"},
		})
		if err != nil {
			streamErr = err
			return
		}
		streams, streamErr = parseLokiStreams(body)
	}()
	wg.Wait()
	if streamErr != nil {
		return nil, streamErr
	}
	if countErr != nil {
		// The events alone still give counts, exact unless the list was cut.
		counts = nil
	}
	return foldRuntime(counts, streams), nil
}

// parseLokiVector reads a Loki metric query's instant answer. Pure.
func parseLokiVector(body []byte) ([]queries.PromResult, error) {
	var resp struct {
		Data struct {
			ResultType string               `json:"resultType"`
			Result     []queries.PromResult `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	if resp.Data.ResultType != "vector" {
		return nil, nil
	}
	return resp.Data.Result, nil
}

// foldRuntime builds the rules and events from the counts (nil: count the events) and the
// event streams. Pure.
func foldRuntime(counts []queries.PromResult, streams []lokiStream) *RuntimeSecurity {
	out := &RuntimeSecurity{Rules: []RuntimeRule{}, Events: []RuntimeEvent{}}
	type ruleKey struct{ rule, priority string }
	rules := map[ruleKey]*RuntimeRule{}
	get := func(k ruleKey) *RuntimeRule {
		r, ok := rules[k]
		if !ok {
			r = &RuntimeRule{Rule: k.rule, Priority: k.priority}
			rules[k] = r
		}
		return r
	}
	for _, s := range streams {
		k := ruleKey{s.Stream["rule"], s.Stream["priority"]}
		r := get(k)
		if len(r.Tags) == 0 {
			r.Tags = falcoTags(s.Stream["tags"])
		}
		pod := s.Stream["k8s_pod_name"]
		for _, v := range s.Values {
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				continue
			}
			ms := ns / int64(time.Millisecond)
			msg, fields := parseFalcoLine(v[1], k.priority)
			out.Events = append(out.Events, RuntimeEvent{Time: ms, Rule: k.rule, Priority: k.priority,
				Namespace: s.Stream["k8s_ns_name"], Pod: pod, Message: msg, Fields: fields})
			if counts == nil {
				r.Count++
			}
			if ms > r.LastSeen {
				r.LastSeen = ms
			}
			if pod != "" && len(r.Pods) < runtimeRulePods && !containsString(r.Pods, pod) {
				r.Pods = append(r.Pods, pod)
			}
		}
	}
	for _, c := range counts {
		n := int(safeFloat(c.Value.Float()))
		if n <= 0 {
			continue
		}
		get(ruleKey{c.Metric["rule"], c.Metric["priority"]}).Count = n
	}
	for _, r := range rules {
		if r.Count == 0 {
			// A rule seen in the events the counts do not have (they were read at another moment).
			r.Count = 1
		}
		sort.Strings(r.Pods)
		out.Rules = append(out.Rules, *r)
		out.Total += r.Count
	}
	sort.Slice(out.Rules, func(i, j int) bool {
		a, b := out.Rules[i], out.Rules[j]
		if ra, rb := falcoPriorityRank(a.Priority), falcoPriorityRank(b.Priority); ra != rb {
			return ra < rb
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Rule < b.Rule
	})
	sort.SliceStable(out.Events, func(i, j int) bool { return out.Events[i].Time > out.Events[j].Time })
	if len(out.Events) >= runtimeEventLines {
		out.Truncated = true
		out.Events = out.Events[:runtimeEventLines]
	}
	return out
}

// falcoPriorityRank orders Falco priorities, most urgent first. Pure.
func falcoPriorityRank(p string) int {
	switch strings.ToLower(p) {
	case "emergency":
		return 0
	case "alert":
		return 1
	case "critical":
		return 2
	case "error":
		return 3
	case "warning":
		return 4
	case "notice":
		return 5
	case "informational", "info":
		return 6
	case "debug":
		return 7
	default:
		return 8
	}
}

// falcoTags splits falcosidekick's tags label (",T1565,container,mitre_discovery"). Pure.
func falcoTags(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

var (
	// falcoTimePrefix is the event time a line starts with ("09:06:44.859921416: " from Falco's
	// own format, or an RFC 3339 time from falcosidekick's).
	falcoTimePrefix = regexp.MustCompile(`^[0-9][0-9:.TZ+\-]*: `)
	// falcoFieldKey finds "key=" at the start of a field.
	falcoFieldKey = regexp.MustCompile(`(?:^|[ (])([a-z][a-z0-9_.]*)=`)
)

// falcoGreedyKeys hold values that may contain spaces and key=value pairs of their own (a
// command line): their value runs to the next field in falcoKnownKeys.
var falcoGreedyKeys = map[string]bool{"command": true, "cmdline": true, "proc.cmdline": true, "pcmdline": true}

// falcoKnownKeys are the fields Falco's default rules and append_output print.
var falcoKnownKeys = map[string]bool{
	"evt_type": true, "user": true, "user_uid": true, "user_loginuid": true, "process": true, "proc_exepath": true,
	"parent": true, "gparent": true, "ggparent": true, "command": true, "terminal": true, "exe_flags": true,
	"container_id": true, "container_name": true, "container_image_repository": true, "container_image_tag": true,
	"k8s_pod_name": true, "k8s_ns_name": true, "connection": true, "lport": true, "rport": true, "fd_type": true,
	"fd_proto": true, "file": true, "flags": true, "pid": true, "ppid": true, "tty": true, "image": true,
	"cluster": true, "evt.type": true, "user.name": true, "proc.name": true, "container.id": true,
	"container.name": true, "k8s.pod.name": true, "k8s.ns.name": true,
}

// parseFalcoLine splits an event line into its message and fields. priority is the stream's,
// dropped from the line's start. Pure.
func parseFalcoLine(line, priority string) (string, map[string]string) {
	s := strings.TrimSpace(line)
	if loc := falcoTimePrefix.FindStringIndex(s); loc != nil {
		s = s[loc[1]:]
	}
	if priority != "" && strings.HasPrefix(s, priority+" ") {
		s = s[len(priority)+1:]
	}
	msg, rest, found := strings.Cut(s, " | ")
	if !found {
		// Older outputs: "Message (key=value key=value)".
		if loc := falcoFieldKey.FindStringIndex(s); loc != nil && loc[0] > 0 {
			msg, rest = s[:loc[0]], s[loc[0]:]
		} else {
			msg, rest = s, ""
		}
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(msg), "(")), parseFalcoFields(rest)
}

// parseFalcoFields reads "key=value key=value" pairs; a greedy key's value runs to the next
// known key. nil without fields. Pure.
func parseFalcoFields(s string) map[string]string {
	locs := falcoFieldKey.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return nil
	}
	fields := map[string]string{}
	for i := 0; i < len(locs) && len(fields) < runtimeFieldsMax; {
		key := s[locs[i][2]:locs[i][3]]
		j := i + 1
		if falcoGreedyKeys[key] {
			for j < len(locs) && !falcoKnownKeys[s[locs[j][2]:locs[j][3]]] {
				j++
			}
		}
		end := len(s)
		if j < len(locs) {
			end = locs[j][0]
		}
		v := strings.TrimSpace(s[locs[i][1]:end])
		if j >= len(locs) {
			v = strings.TrimSuffix(v, ")")
		}
		if len(v) > runtimeFieldMax {
			v = v[:runtimeFieldMax] + "…"
		}
		if _, dup := fields[key]; !dup {
			fields[key] = v
		}
		i = j
	}
	return fields
}

// detectRuntimeEvents says whether Loki holds Falco events with a namespace and pod.
func detectRuntimeEvents(ctx context.Context, l *lokiSource) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	now := time.Now()
	body, err := l.get(ctx, "/loki/api/v1/label/k8s_pod_name/values", url.Values{
		"query": {`{rule=~".+", priority=~".+", k8s_ns_name=~".+"}`},
		"start": {strconv.FormatInt(now.Add(-runtimeDetectReach).UnixNano(), 10)},
		"end":   {strconv.FormatInt(now.UnixNano(), 10)},
	})
	if err != nil {
		return false
	}
	var resp struct {
		Data []string `json:"data"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return false
	}
	return len(resp.Data) > 0
}

// runtimeChangeSource reports the Falco source of the change list.
func runtimeChangeSource(available bool) ChangeSource {
	src := ChangeSource{Kind: changeKindSecurity, Available: available, Source: "Falco events in Loki",
		Note: "Warning priority and above, in the service's own container."}
	if !available {
		src.Note = "No Falco events found in Loki."
	}
	return src
}

// runtimeChanges words the urgent runtime events (warning and above) as changes, one per rule,
// pod and minute. Pure.
func runtimeChanges(rt *RuntimeSecurity, workload, scope string) []ChangeEvent {
	if rt == nil {
		return nil
	}
	type key struct {
		minute    int64
		rule, pod string
	}
	byKey := map[key]*ChangeEvent{}
	var order []key
	for _, e := range rt.Events {
		rank := falcoPriorityRank(e.Priority)
		if rank > 4 {
			continue
		}
		k := key{e.Time / 60000, e.Rule, e.Pod}
		if ev, ok := byKey[k]; ok {
			ev.Count++
			continue
		}
		sev := changeSeverityWarning
		if rank <= 2 {
			sev = changeSeverityCritical
		}
		detail := e.Message
		if p := e.Fields["process"]; p != "" {
			detail += " (process " + p + ")"
		}
		ev := &ChangeEvent{Time: e.Time / 1000, Kind: changeKindSecurity, Scope: scope, Workload: workload,
			Object: e.Pod, Title: e.Rule, Detail: detail, Severity: sev, Count: 1, Source: changeSourceFalco}
		byKey[k] = ev
		order = append(order, k)
	}
	out := make([]ChangeEvent, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out
}
