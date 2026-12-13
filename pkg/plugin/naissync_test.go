package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// naisSyncFixture wires a fake nais GraphQL API and the mock annotations API
// into an App and runs one sync pass.
func naisSyncFixture(t *testing.T, deploymentsJSON string) (*mockAnnotationsAPI, func() error) {
	t.Helper()
	nais := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(deploymentsJSON))
	}))
	t.Cleanup(nais.Close)

	mock := &mockAnnotationsAPI{}
	grafana := mock.server(t)
	t.Cleanup(grafana.Close)

	app := &App{
		grafanaURL:   grafana.URL,
		healthClient: &http.Client{Timeout: 5 * time.Second},
		settings:     queries.PluginSettings{NaisAPIURL: nais.URL},
	}
	return mock, func() error {
		_, err := app.syncNaisDeployments(context.Background(), "tok", time.Time{})
		return err
	}
}

const oneDeployment = `{"data":{"deployments":{"nodes":[{
  "id":"dep-1","createdAt":"2026-07-03T10:00:00Z","environmentName":"prod-gcp",
  "commitSha":"abc1234def","triggerUrl":"https://github.com/x/y/actions/runs/1","teamSlug":"team-a",
  "resources":{"nodes":[{"kind":"Application","name":"my-app"}]},
  "statuses":{"nodes":[{"state":"SUCCESS"}]}
},{
  "id":"dep-2","createdAt":"2026-07-03T11:00:00Z","environmentName":"prod-gcp",
  "commitSha":"ffff0000","triggerUrl":"","teamSlug":"team-a",
  "resources":{"nodes":[{"kind":"Application","name":"other-app"}]},
  "statuses":{"nodes":[{"state":"FAILURE"}]}
}]}}}`

func TestNaisSyncWritesDeployAnnotation(t *testing.T) {
	mock, sync := naisSyncFixture(t, oneDeployment)
	if err := sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(mock.anns) != 1 {
		t.Fatalf("expected 1 annotation (FAILURE deploy skipped), got %d", len(mock.anns))
	}
	ann := mock.anns[0]
	tags := strings.Join(ann.Tags, ",")
	for _, want := range []string{"nais-apm:deploy", "service:my-app", "namespace:team-a", "env:prod-gcp", "version:abc1234def", "deploy-id:dep-1"} {
		if !strings.Contains(tags, want) {
			t.Errorf("missing tag %q in %v", want, ann.Tags)
		}
	}
	if !strings.Contains(ann.Text, "my-app abc1234") || !strings.Contains(ann.Text, "actions/runs/1") {
		t.Errorf("unexpected text %q", ann.Text)
	}
	wantMs := time.Date(2026, 7, 3, 10, 0, 0, 0, time.UTC).UnixMilli()
	if ann.Time != wantMs {
		t.Errorf("annotation time = %d, want deploy createdAt %d", ann.Time, wantMs)
	}
}

func TestNaisSyncIsIdempotent(t *testing.T) {
	mock, sync := naisSyncFixture(t, oneDeployment)
	if err := sync(); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if err := sync(); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if len(mock.anns) != 1 {
		t.Errorf("second sync duplicated the annotation: %d", len(mock.anns))
	}
}

func TestNaisSyncSurfacesGraphQLErrors(t *testing.T) {
	_, sync := naisSyncFixture(t, `{"errors":[{"message":"unauthorized"}]}`)
	if err := sync(); err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Errorf("expected unauthorized error, got %v", err)
	}
}

// deployMarker builds a nais-apm:deploy annotation aged daysAgo days, in the
// default team-a namespace.
func deployMarker(id int64, service, env string, daysAgo int) grafanaAnnotation {
	return deployMarkerAt(id, "team-a", service, env, time.Now().AddDate(0, 0, -daysAgo).UnixMilli())
}

func deployMarkerAt(id int64, namespace, service, env string, timeMs int64) grafanaAnnotation {
	return grafanaAnnotation{
		ID:   id,
		Time: timeMs,
		Text: "Deployed " + service,
		Tags: []string{
			deployAnnotationTag,
			"service:" + service,
			"namespace:" + namespace,
			"env:" + env,
			"version:v" + strconv.FormatInt(id, 10),
		},
	}
}

// pruneFixture serves the given annotations (oldest first) and runs one sweep.
func pruneFixture(t *testing.T, anns []grafanaAnnotation) (*mockAnnotationsAPI, int) {
	t.Helper()
	mock := &mockAnnotationsAPI{anns: anns}
	grafana := mock.server(t)
	t.Cleanup(grafana.Close)
	app := &App{grafanaURL: grafana.URL, healthClient: &http.Client{Timeout: 5 * time.Second}}
	deleted, failed, err := app.pruneDeployAnnotations(context.Background())
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if failed != 0 {
		t.Fatalf("prune reported %d failed deletes", failed)
	}
	return mock, deleted
}

func remainingIDs(mock *mockAnnotationsAPI) []int64 {
	ids := make([]int64, 0, len(mock.anns))
	for _, ann := range mock.anns {
		ids = append(ids, ann.ID)
	}
	slices.Sort(ids)
	return ids
}

func TestPruneDeploysKeepsRecentAndNewestPerService(t *testing.T) {
	// Oldest first. app-a churns inside and outside the window; app-b has
	// nothing recent at all, so its newest marker must survive as the anchor.
	mock, deleted := pruneFixture(t, []grafanaAnnotation{
		deployMarker(1, "app-a", "prod", 400),
		deployMarker(2, "app-a", "prod", 300),
		deployMarker(3, "app-b", "prod", 250), // only app-b marker left
		deployMarker(4, "app-a", "prod", 200),
		deployMarker(5, "app-a", "prod", 10), // inside retention
		deployMarker(6, "app-a", "prod", 1),  // inside retention
	})
	if deleted != 3 {
		t.Errorf("deleted = %d, want 3", deleted)
	}
	got := remainingIDs(mock)
	want := []int64{3, 5, 6}
	if len(got) != len(want) {
		t.Fatalf("remaining = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("remaining = %v, want %v", got, want)
		}
	}
}

func TestPruneDeploysAnchorsPerEnvironment(t *testing.T) {
	// Same service, two envs: each env keeps its own newest marker.
	mock, deleted := pruneFixture(t, []grafanaAnnotation{
		deployMarker(1, "app-a", "dev", 400),
		deployMarker(2, "app-a", "prod", 380),
		deployMarker(3, "app-a", "dev", 200),
		deployMarker(4, "app-a", "prod", 150),
	})
	if deleted != 2 {
		t.Errorf("deleted = %d, want 2 (one stale marker per env)", deleted)
	}
	got := remainingIDs(mock)
	if len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Errorf("remaining = %v, want the newest dev and prod markers [3 4]", got)
	}
}

func TestPruneDeploysLeavesEverythingInsideRetention(t *testing.T) {
	mock, deleted := pruneFixture(t, []grafanaAnnotation{
		deployMarker(1, "app-a", "prod", 89),
		deployMarker(2, "app-a", "prod", 5),
		deployMarker(3, "app-a", "prod", 0),
	})
	if deleted != 0 {
		t.Errorf("deleted = %d, want 0 — all markers are inside the %s window", deleted, deployRetention)
	}
	if len(mock.anns) != 3 {
		t.Errorf("remaining = %d, want 3", len(mock.anns))
	}
}

func TestPruneDeploysNeverTouchesTriageAnnotations(t *testing.T) {
	// A stale triage event carrying both tags must survive: the triage event
	// log is keep-all, and this is a delete path.
	stale := deployMarker(1, "app-a", "prod", 400)
	stale.Tags = append(stale.Tags, triageTag)
	mock, deleted := pruneFixture(t, []grafanaAnnotation{
		deployMarker(2, "app-a", "prod", 500), // stale, not the anchor
		stale,
		deployMarker(3, "app-a", "prod", 300), // newest: the anchor
	})
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1 (only the plain stale marker)", deleted)
	}
	got := remainingIDs(mock)
	if len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Errorf("remaining = %v, want the triage-tagged event and the anchor [1 3]", got)
	}
}

func TestPruneDeploysKeepsAnAnchorPerNamespace(t *testing.T) {
	// Two teams shipping an app of the same name into the same environment:
	// each namespace must keep its own anchor.
	old := time.Now().AddDate(0, 0, -400).UnixMilli()
	mock, deleted := pruneFixture(t, []grafanaAnnotation{
		deployMarkerAt(1, "team-a", "backend", "prod", old),
		deployMarkerAt(2, "team-b", "backend", "prod", old+1000),
		deployMarkerAt(3, "team-a", "backend", "prod", old+2000),
		deployMarkerAt(4, "team-b", "backend", "prod", old+3000),
	})
	if deleted != 2 {
		t.Errorf("deleted = %d, want 2 (one stale marker per namespace)", deleted)
	}
	got := remainingIDs(mock)
	if len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Errorf("remaining = %v, want each namespace's newest marker [3 4]", got)
	}
}

func TestPruneDeploysPagesPastTheFirstPage(t *testing.T) {
	// A full page of in-window markers must not stall the sweep: the stale
	// tail lives entirely below the first page's window.
	old := time.Now().AddDate(0, 0, -200).UnixMilli()
	recent := time.Now().AddDate(0, 0, -1).UnixMilli()
	var anns []grafanaAnnotation
	var id int64
	for i := 0; i < 600; i++ { // oldest first: stale tail
		id++
		anns = append(anns, deployMarkerAt(id, "team-a", "app-a", "prod", old+int64(i)*60_000))
	}
	for i := 0; i < deployPruneLimit+200; i++ { // a full page of in-window markers
		id++
		anns = append(anns, deployMarkerAt(id, "team-a", "app-a", "prod", recent+int64(i)*60_000))
	}
	mock, deleted := pruneFixture(t, anns)
	if deleted != 600 {
		t.Fatalf("deleted = %d, want 600 — the stale tail sits below page one", deleted)
	}
	if len(mock.anns) != deployPruneLimit+200 {
		t.Errorf("remaining = %d, want the %d in-window markers", len(mock.anns), deployPruneLimit+200)
	}
}

func TestPrunableDeploysSkipsUnidentifiableMarkers(t *testing.T) {
	anchored, _ := deployPruneKey([]string{"service:app-a", "namespace:team-a", "env:prod"})
	keep := map[string]bool{anchored: true}
	old := time.Now().AddDate(0, 0, -400).UnixMilli()
	cutoff := time.Now().Add(-deployRetention).UnixMilli()
	full := []string{deployAnnotationTag, "service:app-a", "namespace:team-a", "env:prod"}
	ids := prunableDeploys([]grafanaAnnotation{
		{ID: 0, Time: old, Tags: full},                                            // no id
		{ID: 7, Time: old, Tags: []string{"service:app-a", "namespace:team-a"}},   // not a deploy marker
		{ID: 8, Time: old, Tags: []string{deployAnnotationTag, "service:app-a"}},  // no namespace
		{ID: 9, Time: old, Tags: []string{deployAnnotationTag, "namespace:team"}}, // no service
		{ID: 10, Time: old, Tags: full},                                           // prunable
	}, cutoff, keep)
	if len(ids) != 1 || ids[0] != 10 {
		t.Errorf("prunable ids = %v, want [10]", ids)
	}
}

func TestPruneBackoffDelaysRetryAfterFailure(t *testing.T) {
	now := time.Now()
	// The sweep runs when time.Since(lastPrune) >= deployPruneEvery. After a
	// failure it must not run again on the next 60s tick, but must not wait a
	// full day either.
	lastPrune := nextPruneAnchor(now, errors.New("grafana down"))
	if due := now.Sub(lastPrune); due >= deployPruneEvery {
		t.Errorf("a failed sweep re-runs immediately (%s elapsed, interval %s)", due, deployPruneEvery)
	}
	nextTick := now.Add(naisSyncInterval)
	if nextTick.Sub(lastPrune) >= deployPruneEvery {
		t.Errorf("a failed sweep re-runs on the very next tick — no backoff")
	}
	afterBackoff := now.Add(deployPruneRetry)
	if afterBackoff.Sub(lastPrune) < deployPruneEvery {
		t.Errorf("a failed sweep never retries after %s", deployPruneRetry)
	}
	if got := nextPruneAnchor(now, nil); !got.Equal(now) {
		t.Errorf("successful sweep anchor = %v, want now (%v)", got, now)
	}
}

func TestPrunableDeploysTiebreaksEqualTimestampsByID(t *testing.T) {
	// The HA sync writes same-epoch duplicates by design, and Grafana orders
	// by epoch alone — so replicas can see the twins in either order. Both
	// must anchor on the same one, or they delete each other's.
	old := time.Now().AddDate(0, 0, -400).UnixMilli()
	twins := []grafanaAnnotation{
		deployMarkerAt(11, "team-a", "app-a", "prod", old),
		deployMarkerAt(12, "team-a", "app-a", "prod", old),
		deployMarkerAt(13, "team-a", "app-a", "prod", old),
	}
	cutoff := time.Now().Add(-deployRetention).UnixMilli()
	forward := prunableDeploys(twins, cutoff, map[string]bool{})
	reversed := prunableDeploys([]grafanaAnnotation{twins[2], twins[0], twins[1]}, cutoff, map[string]bool{})
	if len(forward) != 2 || forward[0] != 12 || forward[1] != 13 {
		t.Fatalf("prunable ids = %v, want the two higher ids [12 13]", forward)
	}
	if !slices.Equal(forward, reversed) {
		t.Errorf("delete set depends on arrival order: %v vs %v", forward, reversed)
	}
}

// Each settings save replaces the instance: Dispose must stop its poller, or every save leaves
// one more syncing with the old token.
func TestNaisPollerStopsOnDispose(t *testing.T) {
	t.Setenv("GF_PLUGIN_INTERNAL_GRAFANA_URL", "http://127.0.0.1:1")
	settings := backend.AppInstanceSettings{
		JSONData:                []byte(`{"naisApiUrl":"https://console.example/graphql"}`),
		DecryptedSecureJSONData: map[string]string{"naisApiToken": "token"},
	}
	var apps []*App
	for i := 0; i < 5; i++ {
		inst, err := NewApp(context.Background(), settings)
		if err != nil {
			t.Fatal(err)
		}
		apps = append(apps, inst.(*App))
	}
	running := runtime.NumGoroutine()
	for _, a := range apps {
		if a.stopNaisSync == nil {
			t.Fatal("the poller did not start")
		}
		a.Dispose()
	}
	deadline := time.Now().Add(2 * time.Second)
	for running-runtime.NumGoroutine() < len(apps) {
		if time.Now().After(deadline) {
			t.Fatalf("pollers still running after Dispose: %d goroutines, %d before", runtime.NumGoroutine(), running)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// naisPage renders one page of the deployments connection: ids with their creation times
// (newest first), and the next cursor ("" for the last page).
func naisPage(next string, deploys ...[2]string) string {
	var nodes []string
	for _, d := range deploys {
		nodes = append(nodes, `{"id":"`+d[0]+`","createdAt":"`+d[1]+`","environmentName":"prod","commitSha":"abc1234",`+
			`"teamSlug":"team-a","resources":{"nodes":[{"kind":"Application","name":"app-`+d[0]+`"}]},"statuses":{"nodes":[{"state":"SUCCESS"}]}}`)
	}
	return `{"data":{"deployments":{"pageInfo":{"hasNextPage":` + strconv.FormatBool(next != "") + `,"endCursor":"` + next + `"},` +
		`"nodes":[` + strings.Join(nodes, ",") + `]}}}`
}

// More deploys than a page between two passes: the pass pages back to the previous one's newest
// deploy instead of syncing only the newest page.
func TestNaisSyncPagesBackToThePreviousPass(t *testing.T) {
	pages := map[string]string{
		"":   naisPage("c1", [2]string{"d6", "2026-07-03T10:06:00Z"}, [2]string{"d5", "2026-07-03T10:05:00Z"}),
		"c1": naisPage("c2", [2]string{"d4", "2026-07-03T10:04:00Z"}, [2]string{"d3", "2026-07-03T10:03:00Z"}),
		"c2": naisPage("c3", [2]string{"d2", "2026-07-03T10:02:00Z"}, [2]string{"d1", "2026-07-03T10:01:00Z"}),
		"c3": naisPage("", [2]string{"d0", "2026-07-03T10:00:00Z"}),
	}
	var mu sync.Mutex
	var asked []string
	nais := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables struct {
				After string `json:"after"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		asked = append(asked, req.Variables.After)
		mu.Unlock()
		_, _ = w.Write([]byte(pages[req.Variables.After]))
	}))
	defer nais.Close()
	mock := &mockAnnotationsAPI{}
	grafana := mock.server(t)
	defer grafana.Close()
	app := &App{grafanaURL: grafana.URL, healthClient: &http.Client{Timeout: 5 * time.Second},
		settings: queries.PluginSettings{NaisAPIURL: nais.URL}}

	// The previous pass read up to d2.
	through, err := app.syncNaisDeployments(context.Background(), "tok", time.Date(2026, 7, 3, 10, 2, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 7, 3, 10, 6, 0, 0, time.UTC); !through.Equal(want) {
		t.Errorf("through = %v, want %v", through, want)
	}
	mu.Lock()
	if strings.Join(asked, ",") != ",c1,c2" {
		t.Errorf("pages asked = %q, want the first three", asked)
	}
	mu.Unlock()
	var ids []string
	for _, ann := range mock.anns {
		for _, tag := range ann.Tags {
			if strings.HasPrefix(tag, "deploy-id:") {
				ids = append(ids, strings.TrimPrefix(tag, "deploy-id:"))
			}
		}
	}
	slices.Sort(ids)
	if strings.Join(ids, ",") != "d1,d2,d3,d4,d5,d6" {
		t.Errorf("synced %v", ids)
	}
}

// An API without the cursor argument refuses the paged query: the newest page is still synced.
func TestNaisSyncFallsBackToTheNewestPage(t *testing.T) {
	nais := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Query, "$after") {
			_, _ = w.Write([]byte(`{"errors":[{"message":"Unknown argument \"after\""}]}`))
			return
		}
		_, _ = w.Write([]byte(oneDeployment))
	}))
	defer nais.Close()
	mock := &mockAnnotationsAPI{}
	grafana := mock.server(t)
	defer grafana.Close()
	app := &App{grafanaURL: grafana.URL, healthClient: &http.Client{Timeout: 5 * time.Second},
		settings: queries.PluginSettings{NaisAPIURL: nais.URL}}
	if _, err := app.syncNaisDeployments(context.Background(), "tok", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if len(mock.anns) != 1 {
		t.Errorf("synced %d annotations, want 1", len(mock.anns))
	}
}

// naisPagesServer serves pages of the deployments connection by cursor; fail(cursor) answers
// a page with a 502 instead.
func naisPagesServer(t *testing.T, pages map[string]string, fail func(cursor string) bool) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	nais := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables struct {
				After string `json:"after"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		asked = append(asked, req.Variables.After)
		mu.Unlock()
		if fail != nil && fail(req.Variables.After) {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(pages[req.Variables.After]))
	}))
	t.Cleanup(nais.Close)
	return nais, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
}

// syncedDeployIDs lists the deploy ids the annotations carry, sorted.
func syncedDeployIDs(mock *mockAnnotationsAPI) string {
	var ids []string
	for _, ann := range mock.anns {
		for _, tag := range ann.Tags {
			if strings.HasPrefix(tag, "deploy-id:") {
				ids = append(ids, strings.TrimPrefix(tag, "deploy-id:"))
			}
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, ",")
}

var sixDeployPages = map[string]string{
	"":   naisPage("c1", [2]string{"d6", "2026-07-03T10:06:00Z"}, [2]string{"d5", "2026-07-03T10:05:00Z"}),
	"c1": naisPage("c2", [2]string{"d4", "2026-07-03T10:04:00Z"}, [2]string{"d3", "2026-07-03T10:03:00Z"}),
	"c2": naisPage("c3", [2]string{"d2", "2026-07-03T10:02:00Z"}, [2]string{"d1", "2026-07-03T10:01:00Z"}),
	"c3": naisPage("", [2]string{"d0", "2026-07-03T10:00:00Z"}),
}

// A page that fails partway through paging back leaves the older deploys unsynced: the
// watermark stays, and the next pass pages back over them.
func TestNaisSyncKeepsTheWatermarkWhenAPageFails(t *testing.T) {
	var broken sync.Mutex
	down := true
	nais, _ := naisPagesServer(t, sixDeployPages, func(cursor string) bool {
		broken.Lock()
		defer broken.Unlock()
		return down && cursor == "c1"
	})
	mock := &mockAnnotationsAPI{}
	grafana := mock.server(t)
	defer grafana.Close()
	app := &App{grafanaURL: grafana.URL, healthClient: &http.Client{Timeout: 5 * time.Second},
		settings: queries.PluginSettings{NaisAPIURL: nais.URL}}
	watermark := time.Date(2026, 7, 3, 10, 2, 0, 0, time.UTC)

	through, err := app.syncNaisDeployments(context.Background(), "tok", watermark)
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Errorf("err = %v, want the failed page's 502", err)
	}
	if !through.Equal(watermark) {
		t.Errorf("through = %v, want the old watermark %v", through, watermark)
	}
	if got := syncedDeployIDs(mock); got != "d5,d6" {
		t.Errorf("synced %s, want the first page's deploys", got)
	}

	broken.Lock()
	down = false
	broken.Unlock()
	through, err = app.syncNaisDeployments(context.Background(), "tok", through)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 7, 3, 10, 6, 0, 0, time.UTC); !through.Equal(want) {
		t.Errorf("through = %v, want %v", through, want)
	}
	if got := syncedDeployIDs(mock); got != "d1,d2,d3,d4,d5,d6" {
		t.Errorf("synced %s after the retry", got)
	}
}

// An annotation that is not written, by an API error or by the pass's timeout running out
// partway, keeps the watermark: the next pass writes it.
func TestNaisSyncKeepsTheWatermarkWhenAnAnnotationIsNotWritten(t *testing.T) {
	watermark := time.Date(2026, 7, 3, 10, 2, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		failing func(posts int, body string, cancel context.CancelFunc) bool
	}{
		{"api error", func(_ int, body string, _ context.CancelFunc) bool {
			return strings.Contains(body, "deploy-id:d4")
		}},
		{"timeout", func(posts int, _ string, cancel context.CancelFunc) bool {
			if posts == 2 {
				cancel() // the pass's deadline runs out during the second write
				return true
			}
			return false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nais, _ := naisPagesServer(t, sixDeployPages, nil)
			mock := &mockAnnotationsAPI{}
			inner := mock.server(t)
			defer inner.Close()
			var (
				mu     sync.Mutex
				posts  int
				broken = true
			)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			grafana := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					body, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(body))
					mu.Lock()
					posts++
					fail := broken && tc.failing(posts, string(body), cancel)
					mu.Unlock()
					if fail {
						http.Error(w, "database is locked", http.StatusInternalServerError)
						return
					}
				}
				inner.Config.Handler.ServeHTTP(w, r)
			}))
			defer grafana.Close()
			app := &App{grafanaURL: grafana.URL, healthClient: &http.Client{Timeout: 5 * time.Second},
				settings: queries.PluginSettings{NaisAPIURL: nais.URL}}

			through, err := app.syncNaisDeployments(ctx, "tok", watermark)
			if err == nil {
				t.Error("a pass that left a deploy unwritten reported no error")
			}
			if !through.Equal(watermark) {
				t.Errorf("through = %v, want the old watermark %v", through, watermark)
			}
			if got := syncedDeployIDs(mock); got == "d1,d2,d3,d4,d5,d6" {
				t.Fatalf("every deploy was written: the failure was not exercised")
			}

			mu.Lock()
			broken = false
			mu.Unlock()
			through, err = app.syncNaisDeployments(context.Background(), "tok", through)
			if err != nil {
				t.Fatal(err)
			}
			if want := time.Date(2026, 7, 3, 10, 6, 0, 0, time.UTC); !through.Equal(want) {
				t.Errorf("through = %v, want %v", through, want)
			}
			if got := syncedDeployIDs(mock); got != "d1,d2,d3,d4,d5,d6" {
				t.Errorf("synced %s after the retry", got)
			}
		})
	}
}

// A backlog deeper than the page cap still moves the watermark to the newest deploy: a pass
// can't page past the cap, so holding it would re-read the same pages every minute.
func TestNaisSyncAdvancesAtThePageCap(t *testing.T) {
	pages := map[string]string{}
	start := time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC)
	for i := range naisSyncMaxPages + 2 {
		cursor, next := "", "c"+strconv.Itoa(i+1)
		if i > 0 {
			cursor = "c" + strconv.Itoa(i)
		}
		at := start.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		pages[cursor] = naisPage(next, [2]string{"p" + strconv.Itoa(i), at})
	}
	nais, asked := naisPagesServer(t, pages, nil)
	mock := &mockAnnotationsAPI{}
	grafana := mock.server(t)
	defer grafana.Close()
	app := &App{grafanaURL: grafana.URL, healthClient: &http.Client{Timeout: 5 * time.Second},
		settings: queries.PluginSettings{NaisAPIURL: nais.URL}}

	through, err := app.syncNaisDeployments(context.Background(), "tok", start.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !through.Equal(start) {
		t.Errorf("through = %v, want the newest deploy %v", through, start)
	}
	if n := len(asked()); n != naisSyncMaxPages {
		t.Errorf("read %d pages, want the cap %d", n, naisSyncMaxPages)
	}
}
