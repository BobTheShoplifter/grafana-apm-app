package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Code hotspots: which functions a service spends its time in, from continuous profiles
// (Pyroscope). Pyroscope is reached through Grafana's datasource proxy, like Tempo and Mimir,
// using its Connect API with JSON bodies (times in epoch milliseconds).
//
// Spans carry no profile id, so nothing here is per request: a profile covers everything a
// process did in a window. The request views say so; this file only answers "in this window,
// for these labels, where did the time go".

// Pyroscope labels the profiles of a service with these (the OTel resource attributes,
// dots turned into underscores).
const (
	pyroServiceLabel   = "service_name"
	pyroNamespaceLabel = "service_namespace"
	pyroVersionLabel   = "service_version"
	pyroPodLabel       = "pod"

	pyroAPITimeout      = 45 * time.Second
	pyroMaxNodes        = 8192 // nodes kept in the merged tree; the rest folds into "other"
	defaultHotspotLimit = 20
	maxHotspotLimit     = 100
	maxProfileWindow    = 7 * 24 * time.Hour
)

// pyroscopeAPI calls Pyroscope's querier through Grafana's datasource proxy.
type pyroscopeAPI struct {
	base    string
	headers http.Header
	token   string
	client  *http.Client
}

func newPyroscopeAPI(base string, headers http.Header, token string, client *http.Client) *pyroscopeAPI {
	if client == nil {
		client = &http.Client{Timeout: pyroAPITimeout, Transport: queries.RedirectBlockingTransport(nil)}
	}
	return &pyroscopeAPI{base: base, headers: headers, token: token, client: client}
}

// pyroscopeUID is the detected Pyroscope datasource, or "" when there is none.
func (a *App) pyroscopeUID(ctx context.Context) string {
	p := a.cachedOrDetectCapabilities(ctx).Pyroscope
	if !p.Available {
		return ""
	}
	return sanitizeDatasourceUID(p.UID)
}

// call POSTs a Connect request (JSON) and decodes the answer into out.
func (p *pyroscopeAPI) call(ctx context.Context, method string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/querier.v1.QuerierService/"+method, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	applyProxyAuth(req, p.headers, p.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close() //nolint:errcheck
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("pyroscope %s returned HTTP %d: %s", method, resp.StatusCode, truncateStr(string(raw)))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("pyroscope %s: unexpected response: %w", method, err)
	}
	return nil
}

func (p *pyroscopeAPI) labelValues(ctx context.Context, name, selector string, start, end time.Time) ([]string, error) {
	body := map[string]any{"name": name, "start": start.UnixMilli(), "end": end.UnixMilli()}
	if selector != "" {
		body["matchers"] = []string{selector}
	}
	var out struct {
		Names []string `json:"names"`
	}
	if err := p.call(ctx, "LabelValues", body, &out); err != nil {
		return nil, err
	}
	sort.Strings(out.Names)
	return out.Names, nil
}

// pyroInt is an int64 that Connect's JSON may send as a string.
type pyroInt int64

func (v *pyroInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*v = 0
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return err
		}
		n = int64(f)
	}
	*v = pyroInt(n)
	return nil
}

// pyroFlamegraph is SelectMergeStacktraces' merged call tree in flamebearer form: per depth,
// groups of four values [x offset from the previous node's end, total, self, name index].
type pyroFlamegraph struct {
	Names  []string `json:"names"`
	Levels []struct {
		Values []pyroInt `json:"values"`
	} `json:"levels"`
	Total   pyroInt `json:"total"`
	MaxSelf pyroInt `json:"maxSelf"`
}

func (p *pyroscopeAPI) mergeStacktraces(ctx context.Context, profileType, selector string, start, end time.Time, maxNodes int) (*pyroFlamegraph, error) {
	body := map[string]any{
		"profileTypeID": profileType,
		"labelSelector": selector,
		"start":         start.UnixMilli(),
		"end":           end.UnixMilli(),
		"maxNodes":      maxNodes,
	}
	var out struct {
		Flamegraph *pyroFlamegraph `json:"flamegraph"`
	}
	if err := p.call(ctx, "SelectMergeStacktraces", body, &out); err != nil {
		return nil, err
	}
	if out.Flamegraph == nil {
		return &pyroFlamegraph{}, nil
	}
	return out.Flamegraph, nil
}

// ---------------------------------------------------------------------------
// Selectors and profile types
// ---------------------------------------------------------------------------

// profileTarget is what a profile query covers: one service, optionally narrowed.
type profileTarget struct {
	Service   string
	Namespace string
	Version   string
	Pod       string
}

func pyroLabelValue(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

// selector renders the target as a Pyroscope label selector. withNamespace is false for the
// retry when a service's profiles carry no namespace label.
func (t profileTarget) selector(withNamespace bool) string {
	parts := []string{pyroServiceLabel + "=" + pyroLabelValue(t.Service)}
	if withNamespace && t.Namespace != "" {
		parts = append(parts, pyroNamespaceLabel+"="+pyroLabelValue(t.Namespace))
	}
	if t.Version != "" {
		parts = append(parts, pyroVersionLabel+"="+pyroLabelValue(t.Version))
	}
	if t.Pod != "" {
		parts = append(parts, pyroPodLabel+"="+pyroLabelValue(t.Pod))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// profileTypePattern is Pyroscope's fully qualified profile type id:
// name:sampleType:sampleUnit:periodType:periodUnit.
var profileTypePattern = regexp.MustCompile(`^[A-Za-z0-9_.\-]+(:[A-Za-z0-9_.\-]+){4}$`)

func validProfileType(s string) bool {
	return len(s) <= 200 && profileTypePattern.MatchString(s)
}

// preferredProfileType picks the type to open on: CPU time, whatever the runtime calls it.
// The runtime's own profiler comes first (wall:cpu on Node, cpu on JVM SDKs): it names the code.
// process_cpu is Go's SDK profile, but also what an eBPF profiler writes for every process, so
// on a Node service it is the native-only view (GC, thread pool, kernel) and must not win
// over wall:cpu; the native-work hint offers it instead. Then any CPU or wall profile, then
// the first.
func preferredProfileType(ids []string) string {
	for _, want := range []func(string) bool{
		func(id string) bool { return strings.HasPrefix(id, "wall:cpu:") },
		func(id string) bool { return strings.HasPrefix(id, "cpu:") },
		func(id string) bool { return strings.HasPrefix(id, "process_cpu:cpu:") },
		func(id string) bool {
			return strings.HasPrefix(id, "process_cpu:") || strings.HasPrefix(id, "wall:")
		},
	} {
		for _, id := range ids {
			if want(id) {
				return id
			}
		}
	}
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}

// profileUnit is the sample unit of a profile type id ("nanoseconds", "bytes", "count").
func profileUnit(id string) string {
	parts := strings.Split(id, ":")
	if len(parts) >= 3 {
		return parts[2]
	}
	return ""
}

// profileTypeLabel names a profile type for people: "wall:cpu:..." → "CPU time".
func profileTypeLabel(id string) string {
	parts := strings.Split(id, ":")
	if len(parts) < 2 {
		return id
	}
	switch name, sample := parts[0], parts[1]; {
	case sample == "cpu":
		return "CPU time"
	case name == "wall" && sample == "wall":
		return "wall-clock time"
	case sample == "samples":
		return name + " samples"
	default:
		return name + " " + strings.ReplaceAll(sample, "_", " ")
	}
}

// ---------------------------------------------------------------------------
// Top functions
// ---------------------------------------------------------------------------

// ProfileFunction is one function's share of a merged profile, in the profile's sample unit.
type ProfileFunction struct {
	// Name is the frame as the profiler wrote it.
	Name string `json:"name"`
	// Function and File split a "file:function:line" frame (Node, Python); for other runtimes
	// Function is the whole name and File is empty. Paths inside node_modules are shortened
	// to the package.
	Function string `json:"function"`
	File     string `json:"file,omitempty"`
	// Self is time in the function's own code; Total adds everything it calls (each
	// recursion counted once).
	Self  int64 `json:"self"`
	Total int64 `json:"total"`
}

// hotspots is a merged profile reduced to per-function numbers.
type hotspots struct {
	Total     int64
	Idle      int64 // the runtime's idle pseudo-frame (Node's "(idle)"), not code
	Truncated int64 // nodes Pyroscope folded into "other" to keep the tree small
	BySelf    []ProfileFunction
	ByTotal   []ProfileFunction
}

func isIdleFrame(name string) bool { return strings.Contains(name, "(idle)") }

// topFunctions sums self and total time per function name across the merged tree. A node's
// parent is the node one level up whose span contains it; total skips a node whose ancestor
// has the same name, so recursion is not counted twice. The root ("total"), "other" and the
// idle pseudo-frame are kept out of the lists (idle and other are reported on their own).
func topFunctions(fg *pyroFlamegraph, limit int) hotspots {
	out := hotspots{Total: int64(fg.Total)}
	if len(fg.Names) == 0 || len(fg.Levels) == 0 {
		return out
	}
	self := make(map[int]int64)
	total := make(map[int]int64)

	type node struct {
		start, end int64
		name       int
		ancestors  map[int]bool
	}
	var prev []node
	for depth, level := range fg.Levels {
		v := level.Values
		cur := make([]node, 0, len(v)/4)
		var x int64
		pi := 0
		for i := 0; i+3 < len(v); i += 4 {
			x += int64(v[i])
			t, s, n := int64(v[i+1]), int64(v[i+2]), int(v[i+3])
			if n < 0 || n >= len(fg.Names) {
				x += t
				continue
			}
			for pi < len(prev) && prev[pi].end <= x {
				pi++
			}
			var parentAnc map[int]bool
			if pi < len(prev) && prev[pi].start <= x {
				parentAnc = prev[pi].ancestors
			}
			if depth > 0 { // depth 0 is the root, "total"
				self[n] += s
				if !parentAnc[n] {
					total[n] += t
				}
			}
			anc := make(map[int]bool, len(parentAnc)+1)
			for k := range parentAnc {
				anc[k] = true
			}
			anc[n] = true
			cur = append(cur, node{start: x, end: x + t, name: n, ancestors: anc})
			x += t
		}
		prev = cur
	}

	funcs := make([]ProfileFunction, 0, len(total))
	for n, t := range total {
		name := fg.Names[n]
		switch {
		case name == "other":
			out.Truncated += self[n]
			continue
		case isIdleFrame(name):
			out.Idle += self[n]
			continue
		}
		fn, file := splitFrame(name)
		funcs = append(funcs, ProfileFunction{Name: name, Function: fn, File: file, Self: self[n], Total: t})
	}
	if limit <= 0 {
		limit = defaultHotspotLimit
	}
	out.BySelf = topBy(funcs, limit, func(f ProfileFunction) int64 { return f.Self })
	out.ByTotal = topBy(funcs, limit, func(f ProfileFunction) int64 { return f.Total })
	return out
}

func topBy(funcs []ProfileFunction, limit int, key func(ProfileFunction) int64) []ProfileFunction {
	sorted := append([]ProfileFunction(nil), funcs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if key(sorted[i]) != key(sorted[j]) {
			return key(sorted[i]) > key(sorted[j])
		}
		return sorted[i].Name < sorted[j].Name
	})
	var out []ProfileFunction
	for _, f := range sorted {
		if len(out) == limit || key(f) <= 0 {
			break
		}
		out = append(out, f)
	}
	return out
}

// nodeFrame is a "file:function:line" frame as Node and Python profilers write it. The file
// part has a slash or a "node:" scheme, so Go names such as "main.(*T).Run" do not match.
var nodeFrame = regexp.MustCompile(`^(.*[/\\].*|node:.*|):([^:]*):(\d+)$`)

// splitFrame separates a frame into the function and where it is, shortening paths inside
// node_modules to the package's own path.
func splitFrame(name string) (function, file string) {
	m := nodeFrame.FindStringSubmatch(name)
	if m == nil {
		return name, ""
	}
	file, function, line := m[1], m[2], m[3]
	if i := strings.LastIndex(file, "/node_modules/"); i >= 0 {
		file = file[i+len("/node_modules/"):]
	}
	if function == "" {
		function = "(anonymous)"
	}
	if file == "" {
		return function, ""
	}
	if line != "0" {
		file += ":" + line
	}
	return function, file
}

// ---------------------------------------------------------------------------
// The hotspots query
// ---------------------------------------------------------------------------

// ProfileHotspotsResponse is the /profiles/hotspots payload. Values are in Unit, the
// profile type's sample unit (nanoseconds for CPU and wall time).
type ProfileHotspotsResponse struct {
	Available    bool              `json:"available"`
	Note         string            `json:"note,omitempty"`
	ProfileType  string            `json:"profileType,omitempty"`
	ProfileTypes []string          `json:"profileTypes"`
	Unit         string            `json:"unit,omitempty"`
	Selector     string            `json:"selector,omitempty"`
	Total        int64             `json:"total"`
	Idle         int64             `json:"idle"`
	Truncated    int64             `json:"truncated"`
	Versions     []string          `json:"versions"`
	Functions    []ProfileFunction `json:"functions"`
	ByTotal      []ProfileFunction `json:"byTotal"`
	// From and To (unix ms) are set when the profiles cover only part of a long window: its
	// last 24 hours (merging days of profiles does not answer in time).
	From int64 `json:"from,omitempty"`
	To   int64 `json:"to,omitempty"`
}

type hotspotOptions struct {
	ProfileType string
	Limit       int
}

func emptyHotspots(note string) ProfileHotspotsResponse {
	return ProfileHotspotsResponse{Note: note, ProfileTypes: []string{}, Versions: []string{}, Functions: []ProfileFunction{}, ByTotal: []ProfileFunction{}}
}

// profileHotspots answers "where does this service spend its time" for a window: the profile
// types it has, its versions, and its top functions by self and total time.
func profileHotspots(ctx context.Context, api *pyroscopeAPI, t profileTarget, opts hotspotOptions, start, end time.Time) (ProfileHotspotsResponse, error) {
	resp := emptyHotspots("")
	resp.Available = true

	// The namespace narrows the service to one environment when the profiles carry it; a
	// service whose profiles lack the label is still found without it.
	withNamespace := true
	selector := t.selector(withNamespace)
	types, err := api.labelValues(ctx, "__profile_type__", selector, start, end)
	if err != nil {
		return resp, err
	}
	if len(types) == 0 && t.Namespace != "" {
		withNamespace = false
		selector = t.selector(withNamespace)
		if types, err = api.labelValues(ctx, "__profile_type__", selector, start, end); err != nil {
			return resp, err
		}
	}
	resp.ProfileTypes = append(resp.ProfileTypes, types...)
	resp.Selector = selector
	if len(types) == 0 {
		resp.Note = "No profiles for this service in the window."
		return resp, nil
	}

	resp.ProfileType = preferredProfileType(types)
	if opts.ProfileType != "" {
		resp.ProfileType = opts.ProfileType
	}
	resp.Unit = profileUnit(resp.ProfileType)

	// Versions without the version filter, so the picker keeps offering the others.
	versionSel := profileTarget{Service: t.Service, Namespace: t.Namespace, Pod: t.Pod}.selector(withNamespace)
	if versions, verr := api.labelValues(ctx, pyroVersionLabel, versionSel, start, end); verr == nil {
		resp.Versions = append(resp.Versions, versions...)
	}

	fg, err := api.mergeStacktraces(ctx, resp.ProfileType, selector, start, end, pyroMaxNodes)
	if err != nil {
		return resp, err
	}
	h := topFunctions(fg, opts.Limit)
	resp.Total, resp.Idle, resp.Truncated = h.Total, h.Idle, h.Truncated
	if h.BySelf != nil {
		resp.Functions = h.BySelf
	}
	if h.ByTotal != nil {
		resp.ByTotal = h.ByTotal
	}
	if resp.Total == 0 {
		resp.Note = "No samples of this profile type in the window."
	}
	return resp, nil
}

// handleProfileHotspots serves
// GET /services/{namespace}/{service}/profiles/hotspots?from=&to=&profileType=&version=&pod=&limit=
func (a *App) handleProfileHotspots(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	from, to := parseTimeRange(req)
	if !to.After(from) {
		http.Error(w, `{"error":"to must be after from"}`, http.StatusBadRequest)
		return
	}
	if to.Sub(from) > maxProfileWindow {
		from = to.Add(-maxProfileWindow)
	}
	narrowed := isLongRange(from, to)
	if narrowed {
		from = to.Add(-longRangeTraceWindow)
	}
	q := req.URL.Query()
	target := profileTarget{
		Service:   service,
		Namespace: namespace,
		Version:   queries.MustSanitizeLabel(q.Get("version")),
		Pod:       queries.MustSanitizeLabel(q.Get("pod")),
	}
	opts := hotspotOptions{Limit: defaultHotspotLimit}
	if pt := q.Get("profileType"); pt != "" {
		if !validProfileType(pt) {
			http.Error(w, `{"error":"invalid profileType"}`, http.StatusBadRequest)
			return
		}
		opts.ProfileType = pt
	}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		opts.Limit = min(n, maxHotspotLimit)
	}

	uid := a.pyroscopeUID(ctx)
	if uid == "" {
		writeJSON(w, emptyHotspots("No profiling datasource (Pyroscope) was found."))
		return
	}
	api := newPyroscopeAPI(a.proxyURL(uid), req.Header, a.resolveServiceToken(req.Context()), nil)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("profilehotspots", orgID, uid, roundedUnix(from), roundedUnix(to), namespace, service,
		target.Version, target.Pod, opts.ProfileType, strconv.Itoa(opts.Limit))
	a.writeCached(ctx, w, ck, "querying profiles failed", func(ctx context.Context) (any, error) {
		qctx, cancel := context.WithTimeout(ctx, pyroAPITimeout)
		defer cancel()
		resp, err := profileHotspots(qctx, api, target, opts, from, to)
		if err != nil {
			log.DefaultLogger.Warn("profile hotspots failed", "service", service, "error", err)
			return nil, errors.New("pyroscope query failed")
		}
		if narrowed {
			resp.From, resp.To = from.UnixMilli(), to.UnixMilli()
		}
		return resp, nil
	})
}
