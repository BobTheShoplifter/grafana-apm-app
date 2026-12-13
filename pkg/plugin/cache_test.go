package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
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

// The request that starts shared work may go away (a reload) while others wait on it: the work
// must not see its cancellation, and must not leave a cut-short answer behind.
func TestGetOrComputeRunsDetachedFromTheCaller(t *testing.T) {
	c := newResponseCache()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	compute := func(ctx context.Context) (any, error) {
		calls++
		if ctx.Err() != nil {
			return EndpointDetailResponse{Mode: "unavailable"}, nil
		}
		return EndpointDetailResponse{Mode: "traceql"}, nil
	}
	data, err := c.getOrCompute(cancelled, "k", compute)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"mode":"traceql"`) {
		t.Fatalf("compute saw the caller's cancellation: %s", data)
	}
	if _, err := c.getOrCompute(context.Background(), "k", compute); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("the detached answer should be kept (computed %d times)", calls)
	}
}

func TestGetOrComputeDoesNotKeepWorkThatRanOutOfTime(t *testing.T) {
	c := newResponseCache()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	calls := 0
	compute := func(context.Context) (any, error) {
		calls++
		return EndpointDetailResponse{Mode: "traceql"}, nil
	}
	_, _ = c.getOrCompute(ctx, "k", compute)
	_, _ = c.getOrCompute(context.Background(), "k", compute)
	if calls != 2 {
		t.Errorf("an answer computed past its deadline was kept (computed %d times)", calls)
	}
}

func TestDetachedContextKeepsValuesAndTheEarlierDeadline(t *testing.T) {
	type key struct{}
	parent, cancel := context.WithTimeout(context.WithValue(context.Background(), key{}, "v"), time.Minute)
	cancel()
	ctx, stop := detachedContext(parent)
	defer stop()
	if ctx.Err() != nil {
		t.Fatal("the parent's cancellation reached the detached context")
	}
	if ctx.Value(key{}) != "v" {
		t.Error("values are lost")
	}
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > time.Minute {
		t.Errorf("deadline = %v, %v; want the parent's", d, ok)
	}
	ctx2, stop2 := detachedContext(context.Background())
	defer stop2()
	if d, ok := ctx2.Deadline(); !ok || time.Until(d) > sharedWorkTimeout {
		t.Errorf("no deadline: %v, %v", d, ok)
	}
}

// A follower waiting on a memo's fetch must not get the leader's cancellation.
func TestSpanMetricsMemoLeaderCancelDoesNotReachFollowers(t *testing.T) {
	m := &spanMetricsMemo{entries: map[string]*spanMetricsMemoEntry{}}
	leaderCtx, cancel := context.WithCancel(context.Background())
	started, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = m.do(leaderCtx, "k", func(ctx context.Context) ([]queries.PromResult, error) {
			close(started)
			<-release
			return []queries.PromResult{{}}, ctx.Err()
		})
	}()
	<-started
	var got []queries.PromResult
	var ferr error
	go func() {
		defer wg.Done()
		got, ferr = m.do(context.Background(), "k", func(context.Context) ([]queries.PromResult, error) {
			return nil, errors.New("the follower should wait for the leader's fetch")
		})
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	close(release)
	wg.Wait()
	if ferr != nil || len(got) != 1 {
		t.Errorf("follower got %v, %v; want the leader's answer", got, ferr)
	}
}

func TestChangeMemoLeaderCancelDoesNotReachFollowers(t *testing.T) {
	m := newChangeMemo[int]()
	leaderCtx, cancel := context.WithCancel(context.Background())
	started, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = m.do(leaderCtx, "k", time.Minute, func(ctx context.Context) (int, error) {
			close(started)
			<-release
			return 42, ctx.Err()
		})
	}()
	<-started
	var got int
	var ferr error
	go func() {
		defer wg.Done()
		got, ferr = m.do(context.Background(), "k", time.Minute, func(context.Context) (int, error) {
			return 0, errors.New("the follower should wait for the leader's fetch")
		})
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	close(release)
	wg.Wait()
	if ferr != nil || got != 42 {
		t.Errorf("follower got %v, %v; want 42", got, ferr)
	}
	if v, ok := m.get("k"); !ok || v != 42 {
		t.Errorf("the answer is not kept: %v, %v", v, ok)
	}
}

// A reload cancels the request that computes the endpoint page: the next request must get
// Tempo's answer, not a cached "unavailable".
func TestEndpointDetailCancelledRequestDoesNotPoisonTheCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"series":[{"labels":[],"value":42}]}`)
	}))
	defer srv.Close()
	app := endpointDetailTestApp(srv.URL)
	to := time.Now()
	from := to.Add(-time.Hour)

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	app.handleEndpointDetail(httptest.NewRecorder(), endpointDetailRequest(cctx, from, to))

	w := httptest.NewRecorder()
	app.handleEndpointDetail(w, endpointDetailRequest(context.Background(), from, to))
	if strings.Contains(w.Body.String(), `"mode":"unavailable"`) {
		t.Errorf("a cancelled request's failure was served to the next one: %s", w.Body.String())
	}
}

// endpointDetailTestApp reads traces from a fake Tempo behind grafanaURL, and no metrics store.
func endpointDetailTestApp(grafanaURL string) *App {
	return &App{
		otelCfg:    otelconfig.Default(),
		respCache:  newResponseCache(),
		grafanaURL: grafanaURL,
		settings:   queries.PluginSettings{TracesDataSource: queries.EnvAwareDataSource{UID: "tempo"}},
	}
}

func endpointDetailRequest(ctx context.Context, from, to time.Time) *http.Request {
	u := fmt.Sprintf("/services/ns/svc/endpoint?name=%s&tracesUid=tempo&from=%d&to=%d",
		url.QueryEscape("GET /x"), from.Unix(), to.Unix())
	req := httptest.NewRequest(http.MethodGet, u, nil).WithContext(ctx)
	req.SetPathValue("namespace", "ns")
	req.SetPathValue("service", "svc")
	return req
}

// Every Tempo query failing is a failure, not an answer: it is not cached.
func TestEndpointDetailTempoOutageIsNotCached(t *testing.T) {
	var mu sync.Mutex
	healthy := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ok := healthy
		mu.Unlock()
		if !ok {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"series":[{"labels":[],"value":42}]}`)
	}))
	defer srv.Close()
	app := endpointDetailTestApp(srv.URL)
	to := time.Now()
	from := to.Add(-time.Hour)

	app.handleEndpointDetail(httptest.NewRecorder(), endpointDetailRequest(context.Background(), from, to))
	mu.Lock()
	healthy = true
	mu.Unlock()
	w := httptest.NewRecorder()
	app.handleEndpointDetail(w, endpointDetailRequest(context.Background(), from, to))
	if w.Header().Get("X-Cache") == "HIT" || strings.Contains(w.Body.String(), `"mode":"unavailable"`) {
		t.Errorf("the outage was cached: X-Cache=%q %s", w.Header().Get("X-Cache"), w.Body.String())
	}
}
