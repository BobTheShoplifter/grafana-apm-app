package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// A merged tree in render-diff's double format, before (left) and after (right) a deploy:
//
//	total                 100 | 200
//	├─ handle              60 | 160   (self 10 | 20)
//	│  ├─ parse            30 | 120   (self 30 | 120)   more expensive
//	│  └─ handle           20 |  20   (self 20 | 20)    recursion: counted once in handle's total
//	├─ (idle)              25 |  10
//	├─ other                5 |   0
//	└─ lib encode          10 |  30   (self 10 | 20)
//	   └─ newfn             0 |  10   (self 0 | 10)     only after
//
// Busy time: 75 before, 190 after.
const testDiff = `{"flamebearer":{
  "names":["total","handle","parse","/srv/node_modules/.pnpm/lib@1.0.0/node_modules/lib/index.js:encode:12",":(idle):0","other","./src/new.ts:newfn:7"],
  "levels":[
    [0,100,0, 0,200,0, 0],
    [0,60,10, 0,160,20, 1,  0,25,25, 0,10,10, 4,  0,5,5, 0,0,0, 5,  0,10,10, 0,30,20, 3],
    [0,30,30, 0,120,120, 2,  0,20,20, 0,20,20, 1,  40,0,0, 30,10,10, 6]
  ],
  "numTicks":300,"maxSelf":120},
  "leftTicks":100,"rightTicks":200,"metadata":{"format":"double"}}`

func decodeTestDiff(t *testing.T) *pyroDiffJSON {
	t.Helper()
	var d pyroDiffJSON
	if err := json.Unmarshal([]byte(testDiff), &d); err != nil {
		t.Fatal(err)
	}
	return &d
}

func TestReduceDiffBuildsTheMergedTreeDepthFirst(t *testing.T) {
	r := reduceDiff(decodeTestDiff(t))
	tr := r.tree
	var rows []string
	for i, l := range tr.Labels {
		rows = append(rows, strings.Repeat(" ", tr.Levels[i])+tr.Names[l])
	}
	want := []string{"total", " handle", "  parse", "  handle", " :(idle):0", " other", " " + tr.Names[3], "  ./src/new.ts:newfn:7"}
	if strings.Join(rows, "|") != strings.Join(want, "|") {
		t.Fatalf("rows = %q\nwant %q", rows, want)
	}
	if tr.Values[0] != 100 || tr.ValuesRight[0] != 200 || tr.Self[2] != 30 || tr.SelfRight[2] != 120 || tr.ValuesRight[7] != 10 {
		t.Errorf("values = %v / %v, self %v / %v", tr.Values, tr.ValuesRight, tr.Self, tr.SelfRight)
	}
	if r.beforeTotal != 100 || r.afterTotal != 200 || r.beforeIdle != 25 || r.afterIdle != 10 {
		t.Errorf("totals %d/%d idle %d/%d", r.beforeTotal, r.afterTotal, r.beforeIdle, r.afterIdle)
	}
	got := map[string]ProfileFunctionChange{}
	for _, f := range r.funcs {
		got[f.Function] = f
	}
	if len(got) != 4 {
		t.Fatalf("functions = %+v (want no total, other or idle)", r.funcs)
	}
	if h := got["handle"]; h.SelfBefore != 30 || h.SelfAfter != 40 || h.TotalBefore != 60 || h.TotalAfter != 160 {
		t.Errorf("handle = %+v (recursion counted once)", h)
	}
	if e := got["encode"]; e.File != "lib/index.js:12" || e.TotalAfter != 30 || e.SelfAfter != 20 {
		t.Errorf("encode = %+v", e)
	}
}

func TestRankFunctionChanges(t *testing.T) {
	r := reduceDiff(decodeTestDiff(t))
	slower, faster := rankFunctionChanges(r.funcs, 75, 190)
	names := func(fs []ProfileFunctionChange) string {
		var out []string
		for _, f := range fs {
			out = append(out, f.Function)
		}
		return strings.Join(out, ",")
	}
	if names(slower) != "parse,newfn" || names(faster) != "handle,encode" {
		t.Errorf("slower %s, faster %s", names(slower), names(faster))
	}
	// Twice the load everywhere is not slower code.
	same := []ProfileFunctionChange{{Name: "a", Function: "a", SelfBefore: 10, SelfAfter: 20}, {Name: "b", Function: "b", SelfBefore: 90, SelfAfter: 180}}
	if s, f := rankFunctionChanges(same, 100, 200); len(s) != 0 || len(f) != 0 {
		t.Errorf("proportional growth ranked: %v %v", s, f)
	}
	// A small relative move of a big function is noise; a big one is not.
	small := []ProfileFunctionChange{{Name: "a", Function: "a", SelfBefore: 300, SelfAfter: 310}}
	if s, _ := rankFunctionChanges(small, 1000, 1000); len(s) != 0 {
		t.Errorf("a 1 point move of a 30%% function ranked: %v", s)
	}
	if s, f := rankFunctionChanges(same, 0, 200); len(s) != 0 || len(f) != 0 {
		t.Error("nothing before: nothing to rank")
	}
}

func TestClampProfileDiffWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cases := []struct {
		at   time.Time
		w    time.Duration
		want time.Duration
		ok   bool
	}{
		{now.Add(-3 * time.Hour), time.Hour, time.Hour, true},
		{now.Add(-90 * time.Second), time.Hour, time.Minute, false},
		{now.Add(-30*time.Minute - 20*time.Second), time.Hour, 30 * time.Minute, true},
		{now.Add(-72 * time.Hour), 48 * time.Hour, 24 * time.Hour, true},
	}
	for _, c := range cases {
		got, ok := clampProfileDiffWindow(c.at, c.w, now)
		if got != c.want || ok != c.ok {
			t.Errorf("clamp(%s, %s) = %s %v, want %s %v", now.Sub(c.at), c.w, got, ok, c.want, c.ok)
		}
	}
}

// fakePyroscopeDiff answers the label queries and render-diff. versions are the
// service_version values of every window.
func fakePyroscopeDiff(t *testing.T, versions string) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+" "+req.Name+" "+r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/LabelValues") && req.Name == "__profile_type__":
			_, _ = w.Write([]byte(`{"names":["wall:cpu:nanoseconds:wall:nanoseconds","memory:inuse_space:bytes:inuse_space:bytes"]}`))
		case strings.HasSuffix(r.URL.Path, "/LabelValues") && req.Name == "service_version":
			_, _ = w.Write([]byte(versions))
		case strings.HasSuffix(r.URL.Path, "/pyroscope/render-diff") && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(testDiff))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestProfileDiffNarrowsEachSideToItsVersion(t *testing.T) {
	srv, calls := fakePyroscopeDiff(t, `{"names":["v1","v2"]}`)
	api := newPyroscopeAPI(srv.URL+"/api/datasources/proxy/uid/pyro", http.Header{}, "", nil)
	at := time.Unix(1_800_000_000, 0)
	resp, err := profileDiff(context.Background(), api, profileDiffInput{
		target: profileTarget{Service: "orders", Namespace: "shop"}, version: "v2", previous: "v1", at: at, window: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.ProfileType != "wall:cpu:nanoseconds:wall:nanoseconds" || resp.Unit != "nanoseconds" {
		t.Errorf("type %q unit %q", resp.ProfileType, resp.Unit)
	}
	if resp.Before.Version != "v1" || resp.After.Version != "v2" || resp.Before.Busy != 75 || resp.After.Busy != 190 {
		t.Errorf("sides = %+v / %+v", resp.Before, resp.After)
	}
	if resp.Before.To != at.UnixMilli() || resp.After.From != at.UnixMilli() || resp.After.To-resp.After.From != resp.Before.To-resp.Before.From {
		t.Errorf("windows = %+v / %+v", resp.Before, resp.After)
	}
	if len(resp.Slower) != 2 || resp.Slower[0].Function != "parse" || resp.Tree == nil || len(resp.Tree.Labels) != 8 {
		t.Errorf("slower = %+v tree %v", resp.Slower, resp.Tree)
	}
	var diffCall string
	for _, c := range *calls {
		if strings.Contains(c, "render-diff") {
			diffCall = c
		}
	}
	q, _ := url.ParseQuery(diffCall[strings.LastIndex(diffCall, " ")+1:])
	if !strings.Contains(q.Get("leftQuery"), `service_version="v1"`) || !strings.Contains(q.Get("rightQuery"), `service_version="v2"`) ||
		!strings.HasPrefix(q.Get("rightQuery"), "wall:cpu:nanoseconds:wall:nanoseconds{") || q.Get("rightFrom") != "1800000000" ||
		q.Get("leftFrom") != "1799996400" || q.Get("max-nodes") != "4096" {
		t.Errorf("render-diff query = %v", q)
	}
}

func TestProfileDiffWithoutVersionLabelComparesWindows(t *testing.T) {
	srv, calls := fakePyroscopeDiff(t, `{}`)
	api := newPyroscopeAPI(srv.URL+"/api/datasources/proxy/uid/pyro", http.Header{}, "", nil)
	resp, err := profileDiff(context.Background(), api, profileDiffInput{
		target: profileTarget{Service: "orders"}, version: "v2", previous: "v1", at: time.Unix(1_800_000_000, 0), window: 30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Before.Version != "" || resp.After.Version != "" {
		t.Errorf("sides narrowed without the label: %+v / %+v", resp.Before, resp.After)
	}
	if strings.Contains(strings.Join(*calls, "\n"), "service_version%3D") {
		t.Errorf("version filter sent: %v", *calls)
	}
}

func newProfileDiffTestApp(t *testing.T, versions string) *App {
	t.Helper()
	srv, _ := fakePyroscopeDiff(t, versions)
	app := &App{
		otelCfg:      otelconfig.Default(),
		respCache:    newResponseCache(),
		healthClient: &http.Client{Timeout: 5 * time.Second},
		grafanaURL:   srv.URL,
		settings:     queries.PluginSettings{TracesDataSource: queries.EnvAwareDataSource{UID: "tempo"}},
	}
	caps := defaultCaps()
	caps.Pyroscope = queries.PyroscopeCapability{Available: true, UID: "pyro"}
	app.capCache = &cachedCapabilities{caps: caps, fetchedAt: time.Now()}
	return app
}

func TestHandleProfileDiff(t *testing.T) {
	app := newProfileDiffTestApp(t, `{"names":["v1","v2"]}`)
	call := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/services/shop/orders/profiles/diff?"+query, nil)
		req.SetPathValue("namespace", "shop")
		req.SetPathValue("service", "orders")
		rec := httptest.NewRecorder()
		app.handleProfileDiff(rec, req)
		return rec
	}
	at := time.Now().Add(-3 * time.Hour).Unix()
	rec := call("version=v2&previous=v1&window=3600&deployedAt=" + itoa(at))
	var resp ProfileDiffResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("code %d body %s", rec.Code, rec.Body.String())
	}
	if !resp.Available || resp.Tree == nil || resp.After.To-resp.After.From != 3600_000 {
		t.Errorf("resp = %+v", resp)
	}
	for _, bad := range []string{"deployedAt=" + itoa(at), "version=v2", "version=v2&deployedAt=x", "version=v2&deployedAt=" + itoa(at) + `&profileType=cpu"}`} {
		if rec := call(bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: code %d", bad, rec.Code)
		}
	}
	rec = call("version=v2&deployedAt=" + itoa(time.Now().Add(-30*time.Second).Unix()))
	resp = ProfileDiffResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Available || !strings.Contains(resp.Note, "too recent") {
		t.Errorf("a fresh deploy: %+v", resp)
	}
}

func TestProfileDiffTool(t *testing.T) {
	app := newProfileDiffTestApp(t, `{"names":["v1","v2"]}`)
	var events []sentEvent
	inv := newTestInvestigation(app, &scriptedModel{}, &events)
	at := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	out, err := runProfileDiffTool(context.Background(), inv, json.RawMessage(`{"deployed_at":"`+at+`","version":"v2","previous_version":"v1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Got more expensive", "parse: 40.00% -> 63.16%", `version "v2" only`, "Got cheaper", "newfn (./src/new.ts:7)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := runProfileDiffTool(context.Background(), inv, json.RawMessage(`{"deployed_at":"yesterday"}`)); err == nil {
		t.Error("a bad time should fail")
	}
}
