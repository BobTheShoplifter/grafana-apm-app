package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"math"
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

func handlerSeries(labels map[string]string, v float64) queries.PromResult {
	return queries.PromResult{Metric: labels, Value: queries.NewPromValue(0, strconv.FormatFloat(v, 'g', -1, 64))}
}

func callSeries(typ, controller, handler, outcome string, v float64) queries.PromResult {
	return handlerSeries(map[string]string{"type": typ, "controller": controller, "handler": handler, "outcome": outcome}, v)
}

// cumulativeBuckets turns per-bucket counts (in the instrumentation's bounds) into the
// cumulative series of one handler.
func cumulativeBuckets(typ, controller, handler string, per map[string]float64) []queries.PromResult {
	bounds := []string{"0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1.0", "2.5", "5.0", "10.0", "30.0", "60.0", "300.0", "+Inf"}
	var out []queries.PromResult
	var c float64
	for _, le := range bounds {
		c += per[le]
		out = append(out, handlerSeries(map[string]string{"type": typ, "controller": controller, "handler": handler, "le": le}, c))
	}
	return out
}

func TestHandlerName(t *testing.T) {
	for _, tc := range []struct{ controller, handler, want string }{
		{"ReportScheduler", "runOnce", "ReportScheduler.runOnce"},
		{"OrderEventsListener", "bound ", "OrderEventsListener"},
		{"OrderEventsListener", "bound handleOrder", "OrderEventsListener.handleOrder"},
		{"", "tick", "tick"},
		{"Gateway", "", "Gateway"},
		{" Gateway ", " onMessage ", "Gateway.onMessage"},
	} {
		if got := handlerName(tc.controller, tc.handler); got != tc.want {
			t.Errorf("handlerName(%q, %q) = %q, want %q", tc.controller, tc.handler, got, tc.want)
		}
	}
}

func TestBuildHandlerRows(t *testing.T) {
	calls := []queries.PromResult{
		callSeries("cron", "PriceCacheService", "refreshPrices", "success", 720),
		callSeries("ws", "ChatGateway", "sendMessage", "success", 900),
		callSeries("ws", "ChatGateway", "sendMessage", "rejected", 60),
		callSeries("ws", "ChatGateway", "sendMessage", "error", 40),
		callSeries("event", "WebhookConsumer", "startConsumer", "success", 0), // started once, before the window: hidden
		callSeries("cron", "Reaper", "sweep", "success", 0),                   // a cron that stopped firing: kept
		callSeries("rmq", "OrderEventsListener", "bound ", "success", 10.002255),
	}
	buckets := append(
		cumulativeBuckets("cron", "PriceCacheService", "refreshPrices", map[string]float64{"0.01": 360, "0.025": 360}),
		cumulativeBuckets("ws", "ChatGateway", "sendMessage", map[string]float64{"0.005": 500, "0.05": 400, "400": 0, "+Inf": 100})...,
	)
	// A bucket series of a handler without calls is ignored.
	buckets = append(buckets, cumulativeBuckets("queue", "Ghost", "run", map[string]float64{"0.1": 5})...)

	rows := buildHandlerRows(calls, buckets, 3600)
	if len(rows) != 4 {
		t.Fatalf("want 4 rows, got %d: %+v", len(rows), rows)
	}
	order := []string{"ChatGateway.sendMessage", "PriceCacheService.refreshPrices", "OrderEventsListener", "Reaper.sweep"}
	for i, name := range order {
		if rows[i].Name != name {
			t.Errorf("row %d = %q, want %q (busiest first)", i, rows[i].Name, name)
		}
	}

	ws := rows[0]
	if ws.Type != "ws" || ws.Controller != "ChatGateway" || ws.Handler != "sendMessage" {
		t.Errorf("ws row identity = %+v", ws)
	}
	if ws.Calls != 1000 || ws.Errors != 40 || ws.Rejected != 60 {
		t.Errorf("calls/errors/rejected = %v/%v/%v, want 1000/40/60", ws.Calls, ws.Errors, ws.Rejected)
	}
	if ws.ErrorRate != 4 {
		t.Errorf("error rate = %v, want 4 (errors only, not rejected)", ws.ErrorRate)
	}
	if math.Abs(ws.Rate-1000.0/3600) > 1e-6 {
		t.Errorf("rate = %v, want %v", ws.Rate, 1000.0/3600)
	}
	// 1000 calls: 500 ≤5ms, 400 in (25ms, 50ms], 100 past 300s.
	if ws.P50Ms != 5 {
		t.Errorf("p50 = %v, want 5 (the 500th call is at the first bucket's bound)", ws.P50Ms)
	}
	if ws.P95Ms != 300000 || ws.P99Ms != 300000 || ws.LatencyCapMs != 300000 {
		t.Errorf("p95/p99/cap = %v/%v/%v, want the highest finite bound 300000 ms", ws.P95Ms, ws.P99Ms, ws.LatencyCapMs)
	}

	cron := rows[1]
	if cron.ErrorRate != 0 || cron.Errors != 0 {
		t.Errorf("cron errors = %+v", cron)
	}
	// 720 calls: 360 in (5ms, 10ms], 360 in (10ms, 25ms]; the median is the 10ms bound.
	if cron.P50Ms != 10 {
		t.Errorf("cron p50 = %v, want 10", cron.P50Ms)
	}
	if want := 10 + 15*(0.9); math.Abs(cron.P95Ms-want) > 1e-6 {
		t.Errorf("cron p95 = %v, want %v (linear in the bucket, as histogram_quantile)", cron.P95Ms, want)
	}

	rmq := rows[2]
	if rmq.Calls != 10 {
		t.Errorf("rmq calls = %v, want 10 (increase() noise rounded off)", rmq.Calls)
	}
	if rmq.P95Ms != 0 || rmq.LatencyCapMs != 0 {
		t.Errorf("no histogram: no percentiles, got %+v", rmq)
	}

	idle := rows[3]
	if idle.Calls != 0 || idle.Rate != 0 || idle.ErrorRate != 0 || idle.P50Ms != 0 {
		t.Errorf("an idle cron is listed with zeros, got %+v", idle)
	}
}

func TestBuildHandlerExceptions(t *testing.T) {
	ex := func(typ, name, expected string, v float64) queries.PromResult {
		return handlerSeries(map[string]string{"type": typ, "exception": name, "expected": expected}, v)
	}
	res := []queries.PromResult{
		ex("cron", "TimeoutError", "false", 3),
		ex("cron", "QueryFailedError", "false", 12.0004),
		ex("cron", "NotReally", "false", 0.2), // increase() noise
		ex("rmq", "ValidationError", "true", 4),
	}
	for i := 0; i < 7; i++ {
		res = append(res, ex("ws", "WsError"+strconv.Itoa(i), "false", float64(10+i)))
	}
	got := buildHandlerExceptions(res)
	var cron, rmq, ws []HandlerException
	for _, e := range got {
		switch e.Type {
		case "cron":
			cron = append(cron, e)
		case "rmq":
			rmq = append(rmq, e)
		case "ws":
			ws = append(ws, e)
		}
	}
	if len(cron) != 2 || cron[0].Exception != "QueryFailedError" || cron[0].Count != 12 || cron[1].Exception != "TimeoutError" {
		t.Errorf("cron exceptions = %+v, want QueryFailedError 12 then TimeoutError, without the noise", cron)
	}
	if len(rmq) != 1 || !rmq[0].Expected {
		t.Errorf("rmq exceptions = %+v, want one expected", rmq)
	}
	if len(ws) != maxHandlerExceptions || ws[0].Exception != "WsError6" {
		t.Errorf("ws exceptions = %+v, want the top %d, most first", ws, maxHandlerExceptions)
	}
}

// handlerProm answers the handler queries by metric and records them.
type handlerProm struct {
	mu      sync.Mutex
	instant []string
	ranges  []string
	steps   []time.Duration
	calls   []queries.PromResult
	buckets []queries.PromResult
	errs    map[string]error // by metric
}

func (p *handlerProm) answer(q string) ([]queries.PromResult, error) {
	for metric, err := range p.errs {
		if strings.Contains(q, metric+"{") {
			return nil, err
		}
	}
	switch {
	case strings.Contains(q, handlerCallsMetric+"{"):
		return p.calls, nil
	case strings.Contains(q, handlerDurationBuckets+"{"):
		return p.buckets, nil
	}
	return nil, nil
}

func (p *handlerProm) InstantQuery(_ context.Context, q string, _ time.Time) ([]queries.PromResult, error) {
	p.mu.Lock()
	p.instant = append(p.instant, q)
	p.mu.Unlock()
	return p.answer(q)
}

func (p *handlerProm) RangeQuery(_ context.Context, q string, start, end time.Time, step time.Duration) ([]queries.PromResult, error) {
	p.mu.Lock()
	p.ranges = append(p.ranges, q)
	p.steps = append(p.steps, step)
	p.mu.Unlock()
	res, err := p.answer(q)
	if err != nil {
		return nil, err
	}
	// Spread each instant value over the steps: the steps add up to n times the value.
	var out []queries.PromResult
	for _, r := range res {
		var vals []queries.PromValue
		for t := start; !t.After(end); t = t.Add(step) {
			vals = append(vals, queries.NewPromValue(float64(t.Unix()), strconv.FormatFloat(r.Value.Float(), 'g', -1, 64)))
		}
		out = append(out, queries.PromResult{Metric: r.Metric, Values: vals})
	}
	return out, nil
}

func TestServiceHandlersQueries(t *testing.T) {
	app := &App{otelCfg: otelconfig.Default()}
	env := app.otelCfg.Labels.DeploymentEnv
	to := time.Unix(1_700_000_000, 0)
	from := to.Add(-time.Hour)
	caps := queries.Capabilities{SpanMetrics: queries.SpanMetricsCapability{Anchored: true}}

	t.Run("a service without the metrics costs one query", func(t *testing.T) {
		p := &handlerProm{}
		resp, err := app.serviceHandlers(context.Background(), p, caps, "shop", "api", "prod-eu", from, to)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Handlers) != 0 || resp.Handlers == nil || resp.Exceptions == nil {
			t.Errorf("want empty (not null) lists, got %+v", resp)
		}
		if len(p.instant) != 1 || len(p.ranges) != 0 {
			t.Fatalf("want one instant query, got %v / %v", p.instant, p.ranges)
		}
		want := `sum by (type, controller, handler, outcome) (increase(nestjs_handler_calls_total{app="api", namespace="shop", ` + env + `="prod-eu"}[3600s] anchored))`
		if p.instant[0] != want {
			t.Errorf("calls query =\n%s\nwant\n%s", p.instant[0], want)
		}
		if resp.WindowSeconds != 3600 {
			t.Errorf("window = %v, want 3600", resp.WindowSeconds)
		}
	})

	t.Run("latency and exceptions follow the calls", func(t *testing.T) {
		p := &handlerProm{
			calls:   []queries.PromResult{callSeries("cron", "Scheduler", "tick", "success", 60)},
			buckets: cumulativeBuckets("cron", "Scheduler", "tick", map[string]float64{"0.05": 60}),
		}
		resp, err := app.serviceHandlers(context.Background(), p, queries.Capabilities{}, "shop", "api", "a,b", from, to)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.instant) != 3 {
			t.Fatalf("want 3 queries, got %v", p.instant)
		}
		all := strings.Join(p.instant, "\n")
		for _, want := range []string{
			`sum by (type, controller, handler, le) (increase(nestjs_handler_duration_seconds_bucket{app="api", namespace="shop", ` + env + `=~"a|b"}[3600s]))`,
			`sum by (type, exception, expected) (increase(nestjs_exceptions_total{app="api", namespace="shop", ` + env + `=~"a|b", type!="http"}[3600s]))`,
		} {
			if !strings.Contains(all, want) {
				t.Errorf("missing query %s in\n%s", want, all)
			}
		}
		if strings.Contains(all, "anchored") {
			t.Error("no anchored modifier when the metrics store does not take it")
		}
		if len(resp.Handlers) != 1 || resp.Handlers[0].Calls != 60 || resp.Handlers[0].P50Ms <= 25 || resp.Handlers[0].P50Ms > 50 {
			t.Errorf("handlers = %+v", resp.Handlers)
		}
		if len(resp.Incomplete) != 0 || resp.uncacheable() {
			t.Errorf("complete answer, got incomplete %v", resp.Incomplete)
		}
	})

	t.Run("a failed latency query marks the answer incomplete", func(t *testing.T) {
		p := &handlerProm{
			calls: []queries.PromResult{callSeries("cron", "Scheduler", "tick", "success", 60)},
			errs:  map[string]error{handlerDurationBuckets: errors.New("boom")},
		}
		resp, err := app.serviceHandlers(context.Background(), p, caps, "", "api", "", from, to)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(resp.Incomplete, ",") != "latency" || !resp.uncacheable() {
			t.Errorf("incomplete = %v", resp.Incomplete)
		}
		if len(resp.Handlers) != 1 || resp.Handlers[0].P95Ms != 0 {
			t.Errorf("the calls still count: %+v", resp.Handlers)
		}
		if strings.Contains(p.instant[0], "namespace=") {
			t.Errorf("no namespace: any namespace, got %s", p.instant[0])
		}
	})

	t.Run("a failed calls query fails the answer", func(t *testing.T) {
		p := &handlerProm{errs: map[string]error{handlerCallsMetric: errors.New("boom")}}
		if _, err := app.serviceHandlers(context.Background(), p, caps, "shop", "api", "", from, to); err == nil {
			t.Error("want an error")
		}
	})

	t.Run("a long window is read in steps", func(t *testing.T) {
		p := &handlerProm{calls: []queries.PromResult{callSeries("cron", "Scheduler", "tick", "success", 10)}}
		lto := time.Unix(1_700_000_000, 0).Truncate(time.Hour)
		lfrom := lto.Add(-24 * time.Hour)
		resp, err := app.serviceHandlers(context.Background(), p, caps, "shop", "api", "", lfrom, lto)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.ranges) == 0 || p.steps[0] != time.Hour {
			t.Fatalf("want hourly range queries, got %v (steps %v)", p.ranges, p.steps)
		}
		if !strings.Contains(p.ranges[0], "[3600s] anchored") {
			t.Errorf("each step is an hour, anchored: %s", p.ranges[0])
		}
		if len(resp.Handlers) != 1 || resp.Handlers[0].Calls != 240 {
			t.Errorf("the steps add up: %+v", resp.Handlers)
		}
		if resp.WindowSeconds != 24*3600 {
			t.Errorf("window = %v, want a day", resp.WindowSeconds)
		}
	})
}

func TestHandleServiceHandlers(t *testing.T) {
	srv, seen := queryCapturingPromServer(t, map[string][]queries.PromResult{
		handlerCallsMetric:     {callSeries("cron", "ReportScheduler", "runOnce", "success", 2880)},
		handlerDurationBuckets: cumulativeBuckets("cron", "ReportScheduler", "runOnce", map[string]float64{"0.1": 2880}),
	})
	defer srv.Close()
	app := newTestApp(t, srv.URL, queries.Capabilities{})

	req := httptest.NewRequest(http.MethodGet, "/services/shop/worker/handlers?from=1699996400&to=1700000000&environment=prod-eu", nil)
	req.SetPathValue("namespace", "shop")
	req.SetPathValue("service", "worker")
	w := httptest.NewRecorder()
	app.handleServiceHandlers(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var resp ServiceHandlersResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Handlers) != 1 {
		t.Fatalf("handlers = %+v", resp.Handlers)
	}
	h := resp.Handlers[0]
	if h.Name != "ReportScheduler.runOnce" || h.Type != "cron" || h.Calls != 2880 || h.Rate != 0.8 {
		t.Errorf("row = %+v", h)
	}
	if !strings.Contains((*seen)[0], `app="worker", namespace="shop", `+app.otelCfg.Labels.DeploymentEnv+`="prod-eu"`) {
		t.Errorf("service filter: %s", (*seen)[0])
	}
	for _, key := range []string{`"handlers"`, `"exceptions"`, `"windowSeconds"`, `"p95Ms"`, `"errorRate"`} {
		if !strings.Contains(w.Body.String(), key) {
			t.Errorf("response lacks %s: %s", key, w.Body.String())
		}
	}

	post := httptest.NewRequest(http.MethodPost, "/services/shop/worker/handlers", nil)
	post.SetPathValue("namespace", "shop")
	post.SetPathValue("service", "worker")
	pw := httptest.NewRecorder()
	app.handleServiceHandlers(pw, post)
	if pw.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status %d, want 405", pw.Code)
	}
}

func TestFormatServiceHandlers(t *testing.T) {
	if formatServiceHandlers(ServiceHandlersResponse{}) != "" {
		t.Error("no handlers: nothing to add")
	}
	r := ServiceHandlersResponse{
		Handlers: []HandlerRow{
			{Type: "ws", Name: "ChatGateway.sendMessage", Calls: 1000, Rate: 1000.0 / 3600, Errors: 40, Rejected: 60, ErrorRate: 4, P50Ms: 5, P95Ms: 300000, P99Ms: 300000, LatencyCapMs: 300000},
			{Type: "cron", Name: "Scheduler.tick", Calls: 24, Rate: 24.0 / 86400, P50Ms: 12, P95Ms: 20, P99Ms: 22, LatencyCapMs: 300000},
			{Type: "event", Name: "Consumer.startConsumer"},
		},
		Exceptions: []HandlerException{{Type: "ws", Exception: "TimeoutError", Count: 40}, {Type: "rmq", Exception: "ValidationError", Expected: true, Count: 4}},
		Incomplete: []string{"exceptions"},
	}
	out := formatServiceHandlers(r)
	for _, want := range []string{
		"3 in the window",
		"- WebSocket ChatGateway.sendMessage: 1000 calls (0.278/s), errors 40 (4.0%), rejected 60, p50 5.0ms p95 ≥300.00s p99 ≥300.00s",
		"- Cron Scheduler.tick: 24 calls (1/h), errors 0 (0.0%), p50 12.0ms p95 20.0ms p99 22.0ms",
		"- Event Consumer.startConsumer: 0 calls (none)\n",
		"WebSocket TimeoutError 40; RabbitMQ ValidationError 4 (expected)",
		"INCOMPLETE",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	many := ServiceHandlersResponse{}
	for i := 0; i < maxHandlerToolRows+3; i++ {
		many.Handlers = append(many.Handlers, HandlerRow{Type: "cron", Name: "S.t" + strconv.Itoa(i), Calls: 1, Rate: 1})
	}
	if out := formatServiceHandlers(many); !strings.Contains(out, "- and 3 more") || strings.Contains(out, "S.t15") {
		t.Errorf("capped at %d rows:\n%s", maxHandlerToolRows, out)
	}

	detail := "Service api, from every span.\nRequests 2000.\n\nEndpoints:\n- GET /\n"
	if got := withServiceHandlers(detail, "HANDLERS\n"); !strings.HasPrefix(got, "Service api, from every span.\nRequests 2000.\n\nHANDLERS\n\nEndpoints:") {
		t.Errorf("handlers go after the headline:\n%s", got)
	}
	if withServiceHandlers(detail, "") != detail {
		t.Error("nothing to add: unchanged")
	}
}

func TestServiceOverviewToolMentionsHandlers(t *testing.T) {
	d := investigationTools()["service_overview"].description
	if !strings.Contains(d, handlersToolNote) || !strings.HasSuffix(d, trafficShapeToolNote) {
		t.Errorf("service_overview description: %s", d)
	}
}

func TestServiceHandlersRouteRegistered(t *testing.T) {
	var app App
	for _, r := range app.routes() {
		if r.pattern == "/services/{namespace}/{service}/handlers" {
			return
		}
	}
	t.Error("the handlers route is not registered")
}
