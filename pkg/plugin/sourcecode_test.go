package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func TestNormalizeRepoURL(t *testing.T) {
	cases := map[string]string{
		"https://github.com/example/orders":             "https://github.com/example/orders",
		"https://github.com/example/orders.git":         "https://github.com/example/orders",
		"https://github.com/example/orders/":            "https://github.com/example/orders",
		"git@github.com:example/orders.git":             "https://github.com/example/orders",
		"ssh://git@gitlab.example.com/group/sub/orders": "https://gitlab.example.com/group/sub/orders",
		"git+https://github.com/example/orders.git":     "https://github.com/example/orders",
		"github.com/example/orders":                     "https://github.com/example/orders",
		"https://GitHub.com/example/orders":             "https://github.com/example/orders",
		"https://user:secret@github.com/example/x":      "https://github.com/example/x",
		"http://gitlab.internal.example/team/orders":    "http://gitlab.internal.example/team/orders",
		"https://github.com/example":                    "",
		"javascript:alert(1)":                           "",
		"https://github.com/example/orders?x=1":         "",
		"https://github.com/example/../orders":          "",
		"https://github.com/example/<b>":                "",
		"ftp://github.com/example/orders":               "",
		"orders":                                        "",
		"":                                              "",
	}
	for in, want := range cases {
		if got := normalizeRepoURL(in); got != want {
			t.Errorf("normalizeRepoURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCommitsFromTheData(t *testing.T) {
	for in, want := range map[string]string{
		testSHA:                 testSHA,
		"ABCDEF1":               "abcdef1",
		"57fd58b40":             "57fd58b40",
		"main":                  "",
		"v1.2.3":                "",
		"refs/heads/main":       "",
		"abc12":                 "",
		strings.Repeat("a", 65): "",
	} {
		if got := explicitCommit(in); got != want {
			t.Errorf("explicitCommit(%q) = %q, want %q", in, got, want)
		}
	}
	// A version is a commit only when it is a full sha: a shorter hex string may be an image
	// digest's prefix.
	for in, want := range map[string]string{
		testSHA:                            testSHA,
		"sha-" + testSHA:                   testSHA,
		"sha-0123456789ab":                 "",
		"sha256:" + testSHA + testSHA[:24]: "",
		"0123456":                          "",
		"1.42.0":                           "",
	} {
		if got := versionCommit(in); got != want {
			t.Errorf("versionCommit(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveCodeVersion(t *testing.T) {
	settings := queries.SourceCodeSettings{
		RepositoryTemplate: "https://github.com/example/{service}",
		Repositories: map[string]queries.SourceRepository{
			"shop/cart": {URL: "https://gitlab.com/example/shop", Path: "/services/cart/"},
			"billing":   {URL: "https://bitbucket.org/example/billing"},
		},
	}
	cases := []struct {
		name               string
		version, ns, svc   string
		facts              codeFacts
		settings           queries.SourceCodeSettings
		repo, commit, root string
		provider, source   string
		missing            string
	}{
		{name: "vcs attributes win", version: "1.4.0", ns: "shop", svc: "orders",
			facts:    codeFacts{VCSRevision: "ABCDEF0123", VCSRepository: "git@github.com:example/orders-api.git", ProfileRef: testSHA},
			settings: settings, repo: "https://github.com/example/orders-api", commit: "abcdef0123", provider: "github", source: "vcs"},
		{name: "vcs commit, settings repository", version: "1.4.0", ns: "shop", svc: "orders",
			facts:    codeFacts{VCSRevision: testSHA},
			settings: settings, repo: "https://github.com/example/orders", commit: testSHA, provider: "github", source: "vcs"},
		{name: "profile labels", version: "1.4.0", ns: "", svc: "orders",
			facts:    codeFacts{ProfileRef: "57fd58b40", ProfileRepository: "https://github.com/example/profiled", ProfileRoot: "cmd/orders"},
			settings: queries.SourceCodeSettings{}, repo: "https://github.com/example/profiled", commit: "57fd58b40", root: "cmd/orders", provider: "github", source: "profiles"},
		{name: "a branch is not a commit", version: "1.4.0", ns: "", svc: "orders",
			facts:    codeFacts{ProfileRef: "main", ProfileRepository: "https://github.com/example/profiled"},
			settings: settings, missing: "not a commit sha"},
		{name: "version is the commit, per-service gitlab with a path", version: testSHA, ns: "shop", svc: "cart",
			settings: settings, repo: "https://gitlab.com/example/shop", commit: testSHA, root: "services/cart", provider: "gitlab", source: "version"},
		{name: "an image digest is not a commit", version: "sha256:" + testSHA + testSHA[:24], ns: "shop", svc: "orders",
			settings: settings, missing: "image digest"},
		{name: "a digest prefix is not a commit", version: "sha-0123456789ab", ns: "shop", svc: "orders",
			settings: settings, missing: "image digest"},
		{name: "no repository anywhere", version: testSHA, ns: "shop", svc: "orders",
			settings: queries.SourceCodeSettings{}, missing: "names no repository"},
		{name: "only GitHub and GitLab", version: testSHA, ns: "shop", svc: "billing",
			settings: settings, missing: "GitHub and GitLab"},
		{name: "no version", version: "", ns: "shop", svc: "orders", settings: settings, missing: "no service.version"},
	}
	for _, c := range cases {
		got := resolveCodeVersion(c.version, c.ns, c.svc, c.facts, c.settings)
		if got.Version != c.version || got.Repository != c.repo || got.Commit != c.commit || got.RootPath != c.root ||
			got.Provider != c.provider || got.Source != c.source || !strings.Contains(got.Missing, c.missing) || (c.missing == "") != (got.Missing == "") {
			t.Errorf("%s: got %+v", c.name, got)
		}
	}
}

func TestParseCodeVersions(t *testing.T) {
	q := url.Values{"version": {" v1 ", "v2", "v1", "", strings.Repeat("x", 300), "v3", "v4", "v5", "v6", "v7", "v8", "v9", "v10", "v11"}}
	got := parseCodeVersions(q)
	if len(got) != maxCodeVersions || got[0] != "v1" || got[1] != "v2" || got[2] != "v3" {
		t.Errorf("versions = %v", got)
	}
}

// fakeCodeBackends answers Tempo's search with one span of the version carrying vcs.*
// attributes when vcs is set, and Pyroscope's label queries with the source-code labels when
// labels is set.
func fakeCodeBackends(t *testing.T, vcs bool, labels bool) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		calls = append(calls, r.URL.Path+" "+req.Name+" "+r.URL.Query().Get("q"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/uid/tempo/api/search"):
			attrs := `[]`
			if vcs {
				attrs = `[{"key":"vcs.ref.head.revision","value":{"stringValue":"` + testSHA + `"}},` +
					`{"key":"vcs.repository.url.full","value":{"stringValue":"https://github.com/example/orders"}}]`
			}
			_, _ = w.Write([]byte(`{"traces":[{"traceID":"abc","spanSets":[{"spans":[{"spanID":"01","attributes":` + attrs + `}]}]}]}`))
		case strings.HasSuffix(r.URL.Path, "/LabelNames"):
			if labels {
				_, _ = w.Write([]byte(`{"names":["service_name","service_git_ref","service_repository"]}`))
			} else {
				_, _ = w.Write([]byte(`{"names":["service_name"]}`))
			}
		case strings.HasSuffix(r.URL.Path, "/LabelValues") && req.Name == "service_git_ref":
			_, _ = w.Write([]byte(`{"names":["57fd58b40"]}`))
		case strings.HasSuffix(r.URL.Path, "/LabelValues") && req.Name == "service_repository":
			_, _ = w.Write([]byte(`{"names":["https://github.com/example/profiled"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// freshCodeFactCaches gives a test its own code-fact caches. They are package globals, so a
// repeated (-count) or reordered (-shuffle) run would otherwise read an earlier run's answers.
func freshCodeFactCaches(t *testing.T) {
	t.Helper()
	cache, misses := codeFactsCache, codeFactsMisses
	codeFactsCache, codeFactsMisses = newTTLCache(24*time.Hour), newTTLCache(codeMissTTL)
	t.Cleanup(func() { codeFactsCache, codeFactsMisses = cache, misses })
}

func newCodeTestApp(t *testing.T, vcs, labels bool, settings queries.SourceCodeSettings) (*App, *[]string) {
	t.Helper()
	freshCodeFactCaches(t)
	srv, calls := fakeCodeBackends(t, vcs, labels)
	app := &App{
		otelCfg:      otelconfig.Default(),
		respCache:    newResponseCache(),
		healthClient: &http.Client{Timeout: 5 * time.Second},
		grafanaURL:   srv.URL,
		settings: queries.PluginSettings{
			TracesDataSource: queries.EnvAwareDataSource{UID: "tempo"},
			SourceCode:       settings,
		},
	}
	caps := defaultCaps()
	caps.Pyroscope = queries.PyroscopeCapability{Available: true, UID: "pyro"}
	app.capCache = &cachedCapabilities{caps: caps, fetchedAt: time.Now()}
	return app, calls
}

func callSourceCode(app *App, service, query string) SourceCodeResponse {
	req := httptest.NewRequest(http.MethodGet, "/services/shop/"+service+"/code?"+query, nil)
	req.SetPathValue("namespace", "shop")
	req.SetPathValue("service", service)
	req.Header.Set("X-Grafana-Org-Id", "1")
	rec := httptest.NewRecorder()
	app.handleSourceCode(rec, req)
	var resp SourceCodeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return resp
}

func TestHandleSourceCodeFromSpansThenCached(t *testing.T) {
	app, calls := newCodeTestApp(t, true, false, queries.SourceCodeSettings{})
	now := time.Now().Unix()
	q := "version=1.4.0&version=sha256:abc&tracesUid=tempo&from=" + itoa(now-3600) + "&to=" + itoa(now)
	resp := callSourceCode(app, "orders-vcs", q)
	if len(resp.Versions) != 2 {
		t.Fatalf("resp = %+v", resp)
	}
	v := resp.Versions[0]
	if v.Commit != testSHA || v.Repository != "https://github.com/example/orders" || v.Source != "vcs" || v.Provider != "github" {
		t.Errorf("1.4.0 = %+v", v)
	}
	search := ""
	for _, c := range *calls {
		if strings.Contains(c, "/api/search") && strings.Contains(c, `"1.4.0"`) {
			search = c
		}
	}
	if !strings.Contains(search, `resource.service.version="1.4.0"`) || !strings.Contains(search, "select(resource.vcs.ref.head.revision, resource.vcs.repository.url.full)") ||
		!strings.Contains(search, `resource.service.name="orders-vcs"`) {
		t.Errorf("search = %q", search)
	}
	// A version's commit never changes: the next page asks nothing again.
	n := len(*calls)
	app.respCache = newResponseCache()
	again := callSourceCode(app, "orders-vcs", q)
	if again.Versions[0].Commit != testSHA || len(*calls) != n {
		t.Errorf("not cached: %d calls after %d, %+v", len(*calls), n, again)
	}
}

func TestHandleSourceCodeFromProfileLabels(t *testing.T) {
	app, calls := newCodeTestApp(t, false, true, queries.SourceCodeSettings{})
	now := time.Now().Unix()
	resp := callSourceCode(app, "orders-prof", "version=2.0.0&tracesUid=tempo&from="+itoa(now-7*86400)+"&to="+itoa(now))
	if len(resp.Versions) != 1 || resp.Versions[0].Commit != "57fd58b40" || resp.Versions[0].Source != "profiles" ||
		resp.Versions[0].Repository != "https://github.com/example/profiled" {
		t.Fatalf("resp = %+v", resp)
	}
	for _, c := range *calls {
		if strings.Contains(c, "LabelValues") && !strings.Contains(c, "service_") {
			t.Errorf("unexpected call %q", c)
		}
	}
}

func TestHandleSourceCodeSettingsAndBadRequests(t *testing.T) {
	app, calls := newCodeTestApp(t, false, false, queries.SourceCodeSettings{RepositoryTemplate: "https://github.com/example/{service}"})
	now := time.Now().Unix()
	resp := callSourceCode(app, "orders-set", "version="+testSHA+"&from="+itoa(now-3600)+"&to="+itoa(now))
	if len(resp.Versions) != 1 || resp.Versions[0].Source != "version" || resp.Versions[0].Repository != "https://github.com/example/orders-set" {
		t.Fatalf("resp = %+v", resp)
	}
	for _, c := range *calls {
		if strings.Contains(c, "/api/search") {
			t.Errorf("no tracesUid, yet Tempo was asked: %q", c)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/services/shop/orders/code", nil)
	req.SetPathValue("namespace", "shop")
	req.SetPathValue("service", "orders")
	rec := httptest.NewRecorder()
	app.handleSourceCode(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("no version: code %d", rec.Code)
	}
}

func TestCodeFactsFailureIsNotCached(t *testing.T) {
	freshCodeFactCaches(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	l := codeLookup{
		scope: "down|" + t.Name(), svcSel: `resource.service.name="x"`, service: "x",
		tempo: &tempoAPI{base: srv.URL, client: srv.Client()},
		pyro:  newPyroscopeAPI(srv.URL, http.Header{}, "", srv.Client()),
		from:  time.Now().Add(-time.Hour), to: time.Now(),
	}
	if _, err := codeFactsFor(context.Background(), l, "v1"); err == nil {
		t.Fatal("both down should fail")
	}
	if _, ok := codeFactsMisses.get(codeFactsMissKey(l, "v1")); ok {
		t.Error("a failed lookup was remembered as 'nothing'")
	}
}

// A version that ran before the window's last day is not found in a long window: that answer
// of "nothing" holds for that window only, and a window over the day it ran finds it.
func TestCodeFactsMissIsKeptForItsWindowOnly(t *testing.T) {
	freshCodeFactCaches(t)
	ranAt := time.Now().Add(-3 * 24 * time.Hour)
	var mu sync.Mutex
	var searched [][2]int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
		end, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
		mu.Lock()
		searched = append(searched, [2]int64{start, end})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if start > ranAt.Unix() || end < ranAt.Unix() {
			_, _ = w.Write([]byte(`{"traces":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"traces":[{"traceID":"abc","spanSets":[{"spans":[{"spanID":"01","attributes":[` +
			`{"key":"vcs.ref.head.revision","value":{"stringValue":"` + testSHA + `"}}]}]}]}]}`))
	}))
	t.Cleanup(srv.Close)
	lookup := func(from, to time.Time) codeLookup {
		return codeLookup{scope: "window|" + t.Name(), svcSel: `resource.service.name="x"`, service: "x",
			tempo: &tempoAPI{base: srv.URL, client: srv.Client()}, from: from, to: to}
	}
	week := lookup(time.Now().Add(-7*24*time.Hour), time.Now())
	if f, err := codeFactsFor(context.Background(), week, "v1"); err != nil || !f.empty() {
		t.Fatalf("the week's last day: %+v, %v", f, err)
	}
	if f, _ := codeFactsFor(context.Background(), week, "v1"); !f.empty() || len(searched) != 1 {
		t.Errorf("the miss is kept for the same window: %d searches", len(searched))
	}
	day := lookup(ranAt.Add(-time.Hour), ranAt.Add(time.Hour))
	if f, err := codeFactsFor(context.Background(), day, "v1"); err != nil || f.VCSRevision != testSHA {
		t.Errorf("the window over the day it ran: %+v, %v (searched %v)", f, err, searched)
	}
}
