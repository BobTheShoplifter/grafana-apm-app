package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// What changed in the code with a deploy (like an APM tool's profile comparison): the new
// version's CPU profile against the previous version's, over equally long windows on either
// side of the deploy. Pyroscope merges the two sides into one call tree (render-diff); from it
// come the flame graph diff the frontend draws and the functions whose share of the busy CPU
// time grew or shrank. Shares, not absolute time, because traffic and the number of pods
// differ between the windows: a function that takes a bigger slice of the CPU after the deploy
// got more expensive, whatever the load did.
//
// A side is narrowed to its version's processes when the profiles carry the version
// (service_version); without it the side is everything the service ran in its window, so a
// rollout that was still going on mixes both versions into the window after.

const (
	profileDiffMaxNodes  = 4096
	profileDiffMinWindow = 2 * time.Minute // profiles arrive about once a minute
	profileDiffMaxWindow = 24 * time.Hour  // Pyroscope's longest query
	profileDiffSlower    = 10
	profileDiffFaster    = 5
	// A function counts as changed when its share of the busy time moved by at least this
	// much, and by a fifth of itself or by two points.
	profileDiffMinShareDelta = 0.002
	profileDiffBigShareDelta = 0.02
	profileDiffMinRelative   = 0.2
)

// ProfileFunctionChange is one function's time on both sides, in the profile's unit.
type ProfileFunctionChange struct {
	Name        string `json:"name"`
	Function    string `json:"function"`
	File        string `json:"file,omitempty"`
	SelfBefore  int64  `json:"selfBefore"`
	SelfAfter   int64  `json:"selfAfter"`
	TotalBefore int64  `json:"totalBefore"`
	TotalAfter  int64  `json:"totalAfter"`
}

// ProfileDiffTree is the merged call tree in depth-first order, one entry per node, as
// Grafana's flame graph takes it: Levels are depths, Labels index Names, Values and Self are
// the side before the deploy, ValuesRight and SelfRight the side after.
type ProfileDiffTree struct {
	Names       []string `json:"names"`
	Labels      []int    `json:"labels"`
	Levels      []int    `json:"levels"`
	Values      []int64  `json:"values"`
	Self        []int64  `json:"self"`
	ValuesRight []int64  `json:"valuesRight"`
	SelfRight   []int64  `json:"selfRight"`
}

// ProfileDiffSide is one side's window (unix ms) and totals.
type ProfileDiffSide struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
	// Version is the version the side is narrowed to, "" when it is the whole window.
	Version string `json:"version,omitempty"`
	Total   int64  `json:"total"`
	// Idle is the runtime's idle pseudo-frame: Busy is Total without it.
	Idle int64 `json:"idle"`
	Busy int64 `json:"busy"`
}

// ProfileDiffResponse is the /profiles/diff payload.
type ProfileDiffResponse struct {
	Available    bool                    `json:"available"`
	Note         string                  `json:"note,omitempty"`
	ProfileType  string                  `json:"profileType,omitempty"`
	ProfileTypes []string                `json:"profileTypes"`
	Unit         string                  `json:"unit,omitempty"`
	Before       ProfileDiffSide         `json:"before"`
	After        ProfileDiffSide         `json:"after"`
	Slower       []ProfileFunctionChange `json:"slower"`
	Faster       []ProfileFunctionChange `json:"faster"`
	Tree         *ProfileDiffTree        `json:"tree,omitempty"`
}

func emptyProfileDiff(note string) ProfileDiffResponse {
	return ProfileDiffResponse{Note: note, ProfileTypes: []string{}, Slower: []ProfileFunctionChange{}, Faster: []ProfileFunctionChange{}}
}

// pyroDiffJSON is render-diff's answer: a flamebearer in the "double" format, seven values per
// node: [left x offset, left total, left self, right x offset, right total, right self, name],
// each offset from the end of the previous node of the level on its own side.
type pyroDiffJSON struct {
	Flamebearer struct {
		Names  []string    `json:"names"`
		Levels [][]pyroInt `json:"levels"`
	} `json:"flamebearer"`
	LeftTicks  pyroInt `json:"leftTicks"`
	RightTicks pyroInt `json:"rightTicks"`
}

// profileDiffQuery is one side of a diff.
type profileDiffQuery struct {
	selector string
	from, to time.Time
}

// renderDiff asks Pyroscope for the merged tree of two selections of one profile type.
func (p *pyroscopeAPI) renderDiff(ctx context.Context, profileType string, left, right profileDiffQuery, maxNodes int) (*pyroDiffJSON, error) {
	q := url.Values{
		"leftQuery":  {profileType + left.selector},
		"leftFrom":   {strconv.FormatInt(left.from.Unix(), 10)},
		"leftUntil":  {strconv.FormatInt(left.to.Unix(), 10)},
		"rightQuery": {profileType + right.selector},
		"rightFrom":  {strconv.FormatInt(right.from.Unix(), 10)},
		"rightUntil": {strconv.FormatInt(right.to.Unix(), 10)},
		"format":     {"json"},
		"max-nodes":  {strconv.Itoa(maxNodes)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/pyroscope/render-diff?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	applyProxyAuth(req, p.headers, p.token)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close() //nolint:errcheck
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("pyroscope render-diff returned HTTP %d: %s", resp.StatusCode, truncateStr(string(raw)))
	}
	var out pyroDiffJSON
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("pyroscope render-diff: unexpected response: %w", err)
	}
	return &out, nil
}

// diffNode is one node of the merged tree.
type diffNode struct {
	name             int
	level            int
	left, leftSelf   int64
	right, rightSelf int64
	start, end       int64 // on both sides together: left offset + right offset
	children         []int
	hasParent        bool
}

// buildDiffTree turns the double-format levels into nodes with children. A node's parent is
// the node one level up whose span contains it, on both sides together (each side nests, so
// the sum does). Nodes with no time on either side are dropped.
func buildDiffTree(levels [][]pyroInt, names int) []diffNode {
	var nodes []diffNode
	var prev []int
	for depth, v := range levels {
		var cur []int
		var xl, xr int64
		pi := 0
		for i := 0; i+6 < len(v); i += 7 {
			xl += int64(v[i])
			xr += int64(v[i+3])
			tl, sl, tr, sr, n := int64(v[i+1]), int64(v[i+2]), int64(v[i+4]), int64(v[i+5]), int(v[i+6])
			start := xl + xr
			xl += tl
			xr += tr
			if n < 0 || n >= names || tl+tr <= 0 {
				continue
			}
			node := diffNode{name: n, level: depth, left: tl, leftSelf: sl, right: tr, rightSelf: sr, start: start, end: start + tl + tr}
			idx := len(nodes)
			for pi < len(prev) && nodes[prev[pi]].end <= start {
				pi++
			}
			if depth > 0 && pi < len(prev) && nodes[prev[pi]].start <= start {
				nodes[prev[pi]].children = append(nodes[prev[pi]].children, idx)
				node.hasParent = true
			}
			nodes = append(nodes, node)
			cur = append(cur, idx)
		}
		prev = cur
	}
	return nodes
}

// diffResult is the merged tree reduced to what the response carries.
type diffResult struct {
	tree                    ProfileDiffTree
	beforeTotal, afterTotal int64
	beforeIdle, afterIdle   int64
	funcs                   []ProfileFunctionChange
}

// reduceDiff walks the merged tree depth first: the flame graph rows, each side's idle time,
// and per function its self and total time on both sides (a function's total skips nodes
// below another call of itself, so recursion counts once). The root ("total"), "other" and the
// idle frame are kept out of the functions. Pure, for tests.
func reduceDiff(d *pyroDiffJSON) diffResult {
	names := d.Flamebearer.Names
	nodes := buildDiffTree(d.Flamebearer.Levels, len(names))
	r := diffResult{tree: ProfileDiffTree{Names: names, Labels: []int{}, Levels: []int{}, Values: []int64{},
		Self: []int64{}, ValuesRight: []int64{}, SelfRight: []int64{}}}
	type acc struct{ selfL, selfR, totL, totR int64 }
	per := map[int]*acc{}
	onPath := map[int]int{}
	var walk func(i int)
	walk = func(i int) {
		n := &nodes[i]
		t := &r.tree
		t.Labels = append(t.Labels, n.name)
		t.Levels = append(t.Levels, n.level)
		t.Values = append(t.Values, n.left)
		t.Self = append(t.Self, n.leftSelf)
		t.ValuesRight = append(t.ValuesRight, n.right)
		t.SelfRight = append(t.SelfRight, n.rightSelf)
		if n.level == 0 {
			r.beforeTotal += n.left
			r.afterTotal += n.right
		} else {
			a := per[n.name]
			if a == nil {
				a = &acc{}
				per[n.name] = a
			}
			a.selfL += n.leftSelf
			a.selfR += n.rightSelf
			if onPath[n.name] == 0 {
				a.totL += n.left
				a.totR += n.right
			}
		}
		onPath[n.name]++
		for _, c := range n.children {
			walk(c)
		}
		onPath[n.name]--
	}
	for i := range nodes {
		if !nodes[i].hasParent && nodes[i].level == 0 {
			walk(i)
		}
	}
	for n, a := range per {
		name := names[n]
		switch {
		case name == "other" || name == "total":
			continue
		case isIdleFrame(name):
			r.beforeIdle += a.selfL
			r.afterIdle += a.selfR
			continue
		}
		fn, file := splitFrame(name)
		r.funcs = append(r.funcs, ProfileFunctionChange{Name: name, Function: fn, File: file,
			SelfBefore: a.selfL, SelfAfter: a.selfR, TotalBefore: a.totL, TotalAfter: a.totR})
	}
	return r
}

// shareDelta is how much a function's self share of the busy time moved.
func shareDelta(f ProfileFunctionChange, busyBefore, busyAfter int64) float64 {
	share := func(v, total int64) float64 {
		if total <= 0 {
			return 0
		}
		return float64(v) / float64(total)
	}
	return share(f.SelfAfter, busyAfter) - share(f.SelfBefore, busyBefore)
}

// rankFunctionChanges picks the functions whose self share of the busy time grew (slower) and
// shrank (faster) clearly, biggest move first. Pure, for tests.
func rankFunctionChanges(funcs []ProfileFunctionChange, busyBefore, busyAfter int64) (slower, faster []ProfileFunctionChange) {
	slower, faster = []ProfileFunctionChange{}, []ProfileFunctionChange{}
	if busyBefore <= 0 || busyAfter <= 0 {
		return slower, faster
	}
	type scored struct {
		f ProfileFunctionChange
		d float64
	}
	var up, down []scored
	for _, f := range funcs {
		d := shareDelta(f, busyBefore, busyAfter)
		before := float64(f.SelfBefore) / float64(busyBefore)
		after := float64(f.SelfAfter) / float64(busyAfter)
		rel := 1.0
		if m := max(before, after); m > 0 {
			rel = math.Abs(d) / m
		}
		if math.Abs(d) < profileDiffMinShareDelta || (math.Abs(d) < profileDiffBigShareDelta && rel < profileDiffMinRelative) {
			continue
		}
		if d > 0 {
			up = append(up, scored{f, d})
		} else {
			down = append(down, scored{f, -d})
		}
	}
	for _, list := range [][]scored{up, down} {
		sort.Slice(list, func(i, j int) bool {
			if list[i].d != list[j].d {
				return list[i].d > list[j].d
			}
			return list[i].f.Name < list[j].f.Name
		})
	}
	for i := 0; i < len(up) && i < profileDiffSlower; i++ {
		slower = append(slower, up[i].f)
	}
	for i := 0; i < len(down) && i < profileDiffFaster; i++ {
		faster = append(faster, down[i].f)
	}
	return slower, faster
}

// profileDiffInput is what one comparison covers.
type profileDiffInput struct {
	target      profileTarget // service and namespace; the versions go per side
	version     string        // after the deploy
	previous    string        // before it, "" when unknown
	at          time.Time
	window      time.Duration
	profileType string
}

// profileDiff compares the windows before and after a deploy: the profile type (CPU unless
// asked), whether each side can be narrowed to its version, then one render-diff.
func profileDiff(ctx context.Context, api *pyroscopeAPI, in profileDiffInput) (ProfileDiffResponse, error) {
	resp := emptyProfileDiff("")
	resp.Available = true
	before := profileDiffQuery{from: in.at.Add(-in.window), to: in.at}
	after := profileDiffQuery{from: in.at, to: in.at.Add(in.window)}
	resp.Before = ProfileDiffSide{From: before.from.UnixMilli(), To: before.to.UnixMilli()}
	resp.After = ProfileDiffSide{From: after.from.UnixMilli(), To: after.to.UnixMilli()}

	// The types and each side's versions at once; a service whose profiles carry no namespace
	// is asked again without it.
	var types, beforeVersions, afterVersions []string
	withNamespace := in.target.Namespace != ""
	for {
		sel := in.target.selector(withNamespace)
		var wg sync.WaitGroup
		var tErr, bErr, aErr error
		wg.Add(3)
		go func() {
			defer wg.Done()
			types, tErr = api.labelValues(ctx, "__profile_type__", sel, after.from, after.to)
		}()
		go func() {
			defer wg.Done()
			beforeVersions, bErr = api.labelValues(ctx, pyroVersionLabel, sel, before.from, before.to)
		}()
		go func() {
			defer wg.Done()
			afterVersions, aErr = api.labelValues(ctx, pyroVersionLabel, sel, after.from, after.to)
		}()
		wg.Wait()
		if tErr != nil {
			return resp, tErr
		}
		if bErr != nil || aErr != nil {
			beforeVersions, afterVersions = nil, nil // compare the windows as they are
		}
		if len(types) > 0 || !withNamespace {
			break
		}
		withNamespace = false
	}
	resp.ProfileTypes = append(resp.ProfileTypes, types...)
	if len(types) == 0 {
		resp.Note = "No profiles of this service after the deploy."
		return resp, nil
	}
	resp.ProfileType = preferredProfileType(types)
	if in.profileType != "" {
		resp.ProfileType = in.profileType
	}
	resp.Unit = profileUnit(resp.ProfileType)

	side := func(version string, present []string) string {
		t := in.target
		if version != "" && slices.Contains(present, version) {
			t.Version = version
		}
		return t.selector(withNamespace)
	}
	before.selector = side(in.previous, beforeVersions)
	after.selector = side(in.version, afterVersions)
	if in.previous != "" && slices.Contains(beforeVersions, in.previous) {
		resp.Before.Version = in.previous
	}
	if slices.Contains(afterVersions, in.version) {
		resp.After.Version = in.version
	}

	d, err := api.renderDiff(ctx, resp.ProfileType, before, after, profileDiffMaxNodes)
	if err != nil {
		return resp, err
	}
	r := reduceDiff(d)
	resp.Before.Total, resp.After.Total = r.beforeTotal, r.afterTotal
	resp.Before.Idle, resp.After.Idle = r.beforeIdle, r.afterIdle
	resp.Before.Busy, resp.After.Busy = r.beforeTotal-r.beforeIdle, r.afterTotal-r.afterIdle
	switch {
	case r.beforeTotal == 0 && r.afterTotal == 0:
		resp.Note = "No samples of this profile type on either side of the deploy."
		return resp, nil
	case r.beforeTotal == 0:
		resp.Note = "No samples of this profile type before the deploy, so there is nothing to compare with."
	case r.afterTotal == 0:
		resp.Note = "No samples of this profile type after the deploy yet."
	}
	resp.Slower, resp.Faster = rankFunctionChanges(r.funcs, resp.Before.Busy, resp.After.Busy)
	resp.Tree = &r.tree
	return resp, nil
}

// clampProfileDiffWindow keeps the window between two minutes and a day, ending by now.
func clampProfileDiffWindow(at time.Time, w time.Duration, now time.Time) (time.Duration, bool) {
	if w > profileDiffMaxWindow {
		w = profileDiffMaxWindow
	}
	if since := now.Sub(at); since < w {
		w = since
	}
	w = w.Truncate(time.Minute)
	return w, w >= profileDiffMinWindow
}

// handleProfileDiff serves
// GET /services/{namespace}/{service}/profiles/diff?version=&previous=&deployedAt=&window=&profileType=
// deployedAt is unix seconds, window seconds (default an hour, at most a day).
func (a *App) handleProfileDiff(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	q := req.URL.Query()
	version := strings.TrimSpace(q.Get("version"))
	previous := strings.TrimSpace(q.Get("previous"))
	if version == "" || len(version) > 256 || len(previous) > 256 {
		http.Error(w, `{"error":"version is required"}`, http.StatusBadRequest)
		return
	}
	atSec, err := strconv.ParseInt(q.Get("deployedAt"), 10, 64)
	if err != nil || atSec <= 0 {
		http.Error(w, `{"error":"deployedAt is required"}`, http.StatusBadRequest)
		return
	}
	in := profileDiffInput{
		target: profileTarget{Service: service, Namespace: namespace},
		// A version that is not a plain label value only leaves its side the whole window.
		version:  queries.MustSanitizeLabel(version),
		previous: queries.MustSanitizeLabel(previous),
		at:       time.Unix(atSec, 0),
	}
	if pt := q.Get("profileType"); pt != "" {
		if !validProfileType(pt) {
			http.Error(w, `{"error":"invalid profileType"}`, http.StatusBadRequest)
			return
		}
		in.profileType = pt
	}
	window, ok := clampProfileDiffWindow(in.at, parseDurationParam(req, "window", compareDefaultWindow), time.Now())
	if !ok {
		writeJSON(w, emptyProfileDiff("The deploy is too recent: profiles arrive about once a minute. Try again in a few minutes."))
		return
	}
	in.window = window

	uid := a.pyroscopeUID(ctx)
	if uid == "" {
		writeJSON(w, emptyProfileDiff("No profiling datasource (Pyroscope) was found."))
		return
	}
	api := newPyroscopeAPI(a.proxyURL(uid), req.Header, a.resolveServiceToken(req.Context()), nil)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("profilediff", orgID, uid, namespace, service, version, previous,
		strconv.FormatInt(atSec, 10), strconv.FormatInt(int64(window.Seconds()), 10), in.profileType)
	a.writeCached(ctx, w, ck, "comparing the profiles failed", func(ctx context.Context) (any, error) {
		qctx, cancel := context.WithTimeout(ctx, pyroAPITimeout)
		defer cancel()
		resp, err := profileDiff(qctx, api, in)
		if err != nil {
			log.DefaultLogger.Warn("profile diff failed", "service", service, "error", err)
			return nil, errors.New("pyroscope query failed")
		}
		return resp, nil
	})
}
