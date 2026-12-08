package plugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// A merged tree in flamebearer form (values as Connect's JSON sends int64s: strings):
//
//	total 100
//	├─ handle   60 (self 10)
//	│  ├─ parse   30 (self 30)
//	│  └─ handle  20 (self 20)   recursion: counted once in handle's total
//	├─ (idle)   25 (self 25)
//	├─ other     5 (self 5)
//	└─ app/node_modules/lib/index.js:encode:12  10 (self 10)
const testFlamegraph = `{"flamegraph":{
  "names":["total","handle","parse","/srv/node_modules/.pnpm/lib@1.0.0/node_modules/lib/index.js:encode:12",":(idle):0","other"],
  "levels":[
    {"values":["0","100","0","0"]},
    {"values":["0","60","10","1", "0","25","25","4", "0","5","5","5", "0","10","10","3"]},
    {"values":["0","30","30","2", "0","20","20","1"]}
  ],
  "total":"100","maxSelf":"30"}}`

func decodeTestFlamegraph(t *testing.T) *pyroFlamegraph {
	t.Helper()
	var out struct {
		Flamegraph *pyroFlamegraph `json:"flamegraph"`
	}
	if err := json.Unmarshal([]byte(testFlamegraph), &out); err != nil {
		t.Fatal(err)
	}
	return out.Flamegraph
}

func TestTopFunctionsSumsSelfAndTotalOncePerRecursion(t *testing.T) {
	h := topFunctions(decodeTestFlamegraph(t), 10)
	if h.Total != 100 || h.Idle != 25 || h.Truncated != 5 {
		t.Fatalf("total/idle/truncated = %d/%d/%d", h.Total, h.Idle, h.Truncated)
	}
	got := map[string][2]int64{}
	for _, f := range h.BySelf {
		got[f.Function] = [2]int64{f.Self, f.Total}
	}
	want := map[string][2]int64{"handle": {30, 60}, "parse": {30, 30}, "encode": {10, 10}}
	if len(got) != len(want) {
		t.Fatalf("functions = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	// Ties on self break by name; the total list leads with the caller.
	if h.BySelf[0].Function != "handle" || h.ByTotal[0].Function != "handle" {
		t.Errorf("order: self %v, total %v", h.BySelf, h.ByTotal)
	}
	if limited := topFunctions(decodeTestFlamegraph(t), 1); len(limited.BySelf) != 1 || len(limited.ByTotal) != 1 {
		t.Errorf("limit not applied: %+v", limited)
	}
}

func TestTopFunctionsFindsParentsAcrossOffsets(t *testing.T) {
	// Two roots' children sit at offsets: the second child of level 2 starts after a gap and
	// belongs to "b", not "a", so "b" calling itself is recursion and "a" is not.
	fg := &pyroFlamegraph{
		Names: []string{"total", "a", "b"},
		Levels: []struct {
			Values []pyroInt `json:"values"`
		}{
			{Values: []pyroInt{0, 10, 0, 0}},
			{Values: []pyroInt{0, 4, 4, 1, 0, 6, 0, 2}},
			{Values: []pyroInt{4, 6, 6, 2}},
		},
		Total: 10,
	}
	h := topFunctions(fg, 5)
	for _, f := range h.ByTotal {
		if f.Function == "b" && (f.Total != 6 || f.Self != 6) {
			t.Errorf("b = %+v, want total 6 self 6", f)
		}
		if f.Function == "a" && f.Total != 4 {
			t.Errorf("a = %+v, want total 4", f)
		}
	}
}

func TestSplitFrame(t *testing.T) {
	cases := []struct{ in, fn, file string }{
		{"/repo/node_modules/.pnpm/pkg@1.0.0/node_modules/pkg/dist/index.js:dedup:259", "dedup", "pkg/dist/index.js:259"},
		{"/app/dist/orders/service.js:createOrder:42", "createOrder", "/app/dist/orders/service.js:42"},
		{"node:internal/timers:processImmediate:525", "processImmediate", "node:internal/timers:525"},
		{":(idle):0", "(idle)", ""},
		{":Garbage Collection:0", "Garbage Collection", ""},
		{"github.com/acme/api/internal/db.(*Pool).Query", "github.com/acme/api/internal/db.(*Pool).Query", ""},
		{"runtime.mallocgc", "runtime.mallocgc", ""},
	}
	for _, c := range cases {
		fn, file := splitFrame(c.in)
		if fn != c.fn || file != c.file {
			t.Errorf("splitFrame(%q) = %q, %q; want %q, %q", c.in, fn, file, c.fn, c.file)
		}
	}
}

func TestPreferredProfileTypeAndLabels(t *testing.T) {
	node := []string{"memory:inuse_space:bytes:inuse_space:bytes", "wall:cpu:nanoseconds:wall:nanoseconds", "wall:wall:nanoseconds:wall:nanoseconds"}
	if got := preferredProfileType(node); got != "wall:cpu:nanoseconds:wall:nanoseconds" {
		t.Errorf("node = %q", got)
	}
	golang := []string{"goroutines:goroutine:count:goroutine:count", "memory:alloc_space:bytes:space:bytes", "process_cpu:cpu:nanoseconds:cpu:nanoseconds"}
	if got := preferredProfileType(golang); got != "process_cpu:cpu:nanoseconds:cpu:nanoseconds" {
		t.Errorf("go = %q", got)
	}
	// A Node service that an eBPF profiler also covers: its own wall profile names the code.
	nodeWithEBPF := []string{"memory:inuse_space:bytes:inuse_space:bytes", "process_cpu:cpu:nanoseconds:cpu:nanoseconds", "wall:cpu:nanoseconds:wall:nanoseconds"}
	if got := preferredProfileType(nodeWithEBPF); got != "wall:cpu:nanoseconds:wall:nanoseconds" {
		t.Errorf("node with eBPF = %q", got)
	}
	if got := preferredProfileType([]string{"memory:inuse_space:bytes:space:bytes"}); got != "memory:inuse_space:bytes:space:bytes" {
		t.Errorf("fallback = %q", got)
	}
	if profileTypeLabel("wall:cpu:nanoseconds:wall:nanoseconds") != "CPU time" || profileUnit("memory:inuse_space:bytes:space:bytes") != "bytes" {
		t.Error("labels")
	}
	if !validProfileType("wall:cpu:nanoseconds:wall:nanoseconds") || validProfileType(`wall:cpu"}`) || validProfileType("cpu") {
		t.Error("validProfileType")
	}
}

func TestProfileTargetSelector(t *testing.T) {
	tg := profileTarget{Service: "api", Namespace: "shop", Version: "v1.2", Pod: "api-7d9-x"}
	if got := tg.selector(true); got != `{service_name="api", service_namespace="shop", service_version="v1.2", pod="api-7d9-x"}` {
		t.Errorf("selector = %s", got)
	}
	if got := (profileTarget{Service: `a"b`}).selector(true); got != `{service_name="a\"b"}` {
		t.Errorf("escaping = %s", got)
	}
}

// fakePyroscope serves the Connect API behind a Grafana datasource proxy path. Profiles carry
// no namespace label, so a namespaced selector finds nothing.
func fakePyroscope(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+" "+string(body))
		mu.Unlock()
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "want a JSON POST", http.StatusBadRequest)
			return
		}
		var req struct {
			Name     string   `json:"name"`
			Matchers []string `json:"matchers"`
			Start    int64    `json:"start"`
			End      int64    `json:"end"`
		}
		_ = json.Unmarshal(body, &req)
		if req.Start < 1e12 || req.End < 1e12 {
			http.Error(w, "times must be epoch milliseconds", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/uid/pyro/querier.v1.QuerierService/LabelValues"):
			namespaced := len(req.Matchers) > 0 && strings.Contains(req.Matchers[0], "service_namespace")
			switch {
			case namespaced:
				_, _ = w.Write([]byte(`{}`))
			case req.Name == "__profile_type__":
				_, _ = w.Write([]byte(`{"names":["wall:wall:nanoseconds:wall:nanoseconds","wall:cpu:nanoseconds:wall:nanoseconds"]}`))
			case req.Name == "service_version":
				_, _ = w.Write([]byte(`{"names":["v2","v1"]}`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		case strings.HasSuffix(r.URL.Path, "/uid/pyro/querier.v1.QuerierService/SelectMergeStacktraces"):
			_, _ = w.Write([]byte(testFlamegraph))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func newProfilesTestApp(t *testing.T, withPyroscope bool) (*App, *[]string) {
	t.Helper()
	srv, calls := fakePyroscope(t)
	app := &App{
		otelCfg:      otelconfig.Default(),
		respCache:    newResponseCache(),
		healthClient: &http.Client{Timeout: 5 * time.Second},
		grafanaURL:   srv.URL,
		settings: queries.PluginSettings{
			MetricsDataSource: queries.EnvAwareDataSource{UID: "mimir"},
			TracesDataSource:  queries.EnvAwareDataSource{UID: "tempo"},
		},
	}
	caps := defaultCaps()
	if withPyroscope {
		caps.Pyroscope = queries.PyroscopeCapability{Available: true, UID: "pyro"}
	}
	app.capCache = &cachedCapabilities{caps: caps, fetchedAt: time.Now()}
	return app, calls
}

func TestProfileHotspotsFallsBackWithoutNamespace(t *testing.T) {
	app, calls := newProfilesTestApp(t, true)
	api := newPyroscopeAPI(app.proxyURL("pyro"), http.Header{}, "", nil)
	end := time.Now()
	resp, err := profileHotspots(context.Background(), api, profileTarget{Service: "api", Namespace: "shop"}, hotspotOptions{Limit: 5}, end.Add(-time.Hour), end)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ProfileType != "wall:cpu:nanoseconds:wall:nanoseconds" || resp.Unit != "nanoseconds" {
		t.Errorf("profile type = %q unit %q", resp.ProfileType, resp.Unit)
	}
	if resp.Selector != `{service_name="api"}` {
		t.Errorf("selector = %s, want the namespace dropped", resp.Selector)
	}
	if strings.Join(resp.Versions, ",") != "v1,v2" || len(resp.Functions) != 3 || resp.Idle != 25 {
		t.Errorf("resp = %+v", resp)
	}
	last := (*calls)[len(*calls)-1]
	if !strings.Contains(last, "SelectMergeStacktraces") || !strings.Contains(last, `"maxNodes":8192`) {
		t.Errorf("last call = %s", last)
	}
}

func TestHandleProfileHotspots(t *testing.T) {
	call := func(app *App, query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/services/shop/api/profiles/hotspots?"+query, nil)
		req.SetPathValue("namespace", "shop")
		req.SetPathValue("service", "api")
		rec := httptest.NewRecorder()
		app.handleProfileHotspots(rec, req)
		return rec
	}
	now := time.Now().Unix()
	window := "from=" + itoa(now-3600) + "&to=" + itoa(now)

	without, _ := newProfilesTestApp(t, false)
	rec := call(without, window)
	var resp ProfileHotspotsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Available || resp.Note == "" {
		t.Fatalf("no pyroscope: code %d body %s", rec.Code, rec.Body.String())
	}

	app, calls := newProfilesTestApp(t, true)
	rec = call(app, window+"&version=v1&profileType=wall:wall:nanoseconds:wall:nanoseconds&limit=2")
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d: %s", rec.Code, rec.Body.String())
	}
	resp = ProfileHotspotsResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.Available || resp.ProfileType != "wall:wall:nanoseconds:wall:nanoseconds" || len(resp.Functions) != 2 {
		t.Errorf("resp = %+v", resp)
	}
	if !strings.Contains(strings.Join(*calls, "\n"), `service_version=\"v1\"`) {
		t.Errorf("version filter not sent: %v", *calls)
	}

	if rec := call(app, window+`&profileType=cpu"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad profile type = %d", rec.Code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestProfileHotspotsTool(t *testing.T) {
	app, _ := newProfilesTestApp(t, true)
	var events []sentEvent
	inv := newTestInvestigation(app, &scriptedModel{}, &events)
	out, err := runProfileHotspotsTool(context.Background(), inv, json.RawMessage(`{"pod":"checkout-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`Profiles of "checkout", pod "checkout-1"`, "CPU time", "handle: self", "encode (lib/index.js:12)", "not one request", "idle"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := runProfileHotspotsTool(context.Background(), inv, json.RawMessage(`{"profile_type":"x"}`)); err == nil {
		t.Error("an invalid profile type should fail")
	}

	none, _ := newProfilesTestApp(t, false)
	inv = newTestInvestigation(none, &scriptedModel{}, &events)
	if _, err := runProfileHotspotsTool(context.Background(), inv, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "Pyroscope") {
		t.Errorf("err = %v, want no profiling datasource", err)
	}
}

func TestFormatProfileValue(t *testing.T) {
	for _, c := range []struct {
		v    int64
		unit string
		want string
	}{
		{2_500_000_000, "nanoseconds", "2.50s"},
		{12_300_000, "nanoseconds", "12.3ms"},
		{3 << 20, "bytes", "3.0MiB"},
		{42, "count", "42"},
	} {
		if got := formatProfileValue(c.v, c.unit); got != c.want {
			t.Errorf("formatProfileValue(%d, %s) = %s, want %s", c.v, c.unit, got, c.want)
		}
	}
}
