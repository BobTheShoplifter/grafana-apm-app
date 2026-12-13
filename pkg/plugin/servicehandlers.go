package plugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Jobs and handlers: a service's entry points other than HTTP (cron jobs, WebSocket message
// handlers, microservice and RabbitMQ consumers, event listeners, queue processors), from the
// counters the NestJS instrumentation exports next to the nodejs_* runtime metrics (same
// scrape, so the same app/namespace/environment labels):
//
//	nestjs_handler_calls_total{type, controller, handler, outcome}                     counter
//	nestjs_handler_duration_seconds_bucket{type, controller, handler, outcome, le}     histogram
//	nestjs_exceptions_total{type, exception, expected}                                 counter
//
// type is cron, ws, rpc, rmq, event or queue (http too, for the exceptions); outcome is
// success, rejected (an expected client error) or error. The counters count every call, so
// they also cover work that is deliberately not traced (a broadcast every few seconds), whose
// rate, latency and errors exist nowhere else.
//
// The window is read like the database pages' totals (dbWindowQuery): one instant query over
// the window up to six hours, hour or day steps the query frontend caches beyond, anchored
// (exact counts) when the metrics store takes it.

const (
	handlerCallsMetric      = "nestjs_handler_calls_total"
	handlerDurationBuckets  = "nestjs_handler_duration_seconds_bucket"
	handlerExceptionsMetric = "nestjs_exceptions_total"

	handlerOutcomeError    = "error"
	handlerOutcomeRejected = "rejected"

	// maxHandlerExceptions caps the exception types listed per handler type.
	maxHandlerExceptions = 5
	// maxHandlerToolRows caps the handlers the service_overview tool lists.
	maxHandlerToolRows = 15
	// maxHandlerToolChars caps the handlers' part of the service_overview tool's answer.
	maxHandlerToolChars = 2500
)

// HandlerRow is one entry point: a (type, controller, handler) over the window.
type HandlerRow struct {
	Type       string `json:"type"`
	Controller string `json:"controller"`
	Handler    string `json:"handler"`
	// Name is "Controller.handler" for display (handlerName).
	Name string `json:"name"`
	// Calls in the window, every outcome.
	Calls float64 `json:"calls"`
	// Rate is calls per second over the window.
	Rate float64 `json:"rate"`
	// Errors are the calls with outcome="error"; Rejected those with outcome="rejected"
	// (expected client errors), not counted as errors.
	Errors   float64 `json:"errors"`
	Rejected float64 `json:"rejected"`
	// ErrorRate is Errors as a percentage of Calls.
	ErrorRate float64 `json:"errorRate"`
	// P50Ms, P95Ms, P99Ms from the duration histogram over the window (histogram_quantile's
	// interpolation). 0 without calls or without the histogram.
	P50Ms float64 `json:"p50Ms"`
	P95Ms float64 `json:"p95Ms"`
	P99Ms float64 `json:"p99Ms"`
	// LatencyCapMs is the histogram's highest finite bucket: a percentile there means at least.
	LatencyCapMs float64 `json:"latencyCapMs,omitempty"`
}

// HandlerException is an exception type thrown by one type of handler in the window. The
// metric has no controller or handler label, so exceptions are per handler type.
type HandlerException struct {
	Type      string `json:"type"`
	Exception string `json:"exception"`
	// Expected says the instrumentation counts it as an expected client error.
	Expected bool    `json:"expected"`
	Count    float64 `json:"count"`
}

// ServiceHandlersResponse is GET /services/{namespace}/{service}/handlers. Handlers is empty
// when the service exports no nestjs_handler_* series in the window.
type ServiceHandlersResponse struct {
	Handlers   []HandlerRow       `json:"handlers"`
	Exceptions []HandlerException `json:"exceptions"`
	// WindowSeconds is the time the counts cover (the rates' denominator).
	WindowSeconds float64 `json:"windowSeconds"`
	// Incomplete names the parts the metrics store did not answer (latency, exceptions).
	Incomplete []string `json:"incomplete,omitempty"`
}

func (r ServiceHandlersResponse) uncacheable() bool { return len(r.Incomplete) > 0 }

// handleServiceHandlers serves GET /services/{namespace}/{service}/handlers?from=&to=&environment=
func (a *App) handleServiceHandlers(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	env := parseEnvironment(req)
	from, to := parseTimeRange(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("handlers", orgID, roundedUnix(from), roundedUnix(to), namespace, service, env)
	a.writeCached(ctx, w, ck, "querying the service's jobs and handlers failed", func(ctx context.Context) (any, error) {
		client := a.prom(ctx)
		if client == nil {
			return emptyHandlersResponse(from, to), nil
		}
		return a.serviceHandlers(ctx, client, a.cachedOrDetectCapabilities(ctx), namespace, service, env, from, to)
	})
}

// handlerFilter selects a service's handler series: the runtime metrics' filter (same scrape)
// and the environment.
func (a *App) handlerFilter(service, namespace, env string) string {
	f := a.otelCfg.RuntimeFilter(service, namespace)
	if m := envMatcher(a.otelCfg.Labels.DeploymentEnv, env); m != "" {
		f += ", " + m
	}
	return f
}

func emptyHandlersResponse(from, to time.Time) ServiceHandlersResponse {
	return ServiceHandlersResponse{Handlers: []HandlerRow{}, Exceptions: []HandlerException{},
		WindowSeconds: math.Max(60, math.Round(to.Sub(from).Seconds()))}
}

// handlerWindowSeconds is how much of [from, to] the window query counts: the whole window
// (at least a minute, as promWindow) when it is read in one instant query, else the plan's
// steps and partial ends.
func handlerWindowSeconds(caps queries.Capabilities, from, to time.Time) float64 {
	if plan, stepped := dbWindowPlan(caps, from, to); stepped {
		return plan.coveredSeconds()
	}
	return math.Max(60, math.Round(to.Sub(from).Seconds()))
}

// handlerWindowExpr sums metric{sel} increases over a window w by the labels in by.
func handlerWindowExpr(by, metric, sel string, anchored bool) func(w string) string {
	return func(w string) string {
		return fmt.Sprintf("sum by (%s) (%s)", by, windowFn("increase", metric, "{"+sel+"}", w, anchored))
	}
}

// serviceHandlers reads a service's handlers over [from, to]: the calls first (a service
// without the metric costs one query), then the latency histogram and the exceptions.
func (a *App) serviceHandlers(ctx context.Context, prom promQuerier, caps queries.Capabilities, namespace, service, env string, from, to time.Time) (ServiceHandlersResponse, error) {
	resp := emptyHandlersResponse(from, to)
	resp.WindowSeconds = handlerWindowSeconds(caps, from, to)
	sel := a.handlerFilter(service, namespace, env)
	anchored := caps.SpanMetrics.Anchored

	calls, err := dbWindowQuery(ctx, prom, handlerWindowExpr("type, controller, handler, outcome", handlerCallsMetric, sel, anchored), sumAll, caps, from, to)
	if err != nil {
		return ServiceHandlersResponse{}, fmt.Errorf("handler calls: %w", err)
	}
	if len(calls) == 0 {
		return resp, nil
	}

	var (
		buckets, exceptions []queries.PromResult
		bErr, eErr          error
		wg                  sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		buckets, bErr = dbWindowQuery(ctx, prom, handlerWindowExpr("type, controller, handler, le", handlerDurationBuckets, sel, anchored), sumAll, caps, from, to)
	}()
	go func() {
		defer wg.Done()
		exceptions, eErr = dbWindowQuery(ctx, prom, handlerWindowExpr("type, exception, expected", handlerExceptionsMetric, sel+`, type!="http"`, anchored), sumAll, caps, from, to)
	}()
	wg.Wait()
	if bErr != nil {
		resp.Incomplete = append(resp.Incomplete, "latency")
	}
	if eErr != nil {
		resp.Incomplete = append(resp.Incomplete, "exceptions")
	}
	resp.Handlers = buildHandlerRows(calls, buckets, resp.WindowSeconds)
	resp.Exceptions = buildHandlerExceptions(exceptions)
	return resp, nil
}

type handlerKey struct{ typ, controller, handler string }

func handlerKeyOf(m map[string]string) handlerKey {
	return handlerKey{m["type"], m["controller"], m["handler"]}
}

// handlerName is how a handler reads: "Controller.handler". A bound function's name
// ("bound tick", or "bound " for an anonymous one) loses the prefix; an empty side is left out.
func handlerName(controller, handler string) string {
	h := strings.TrimSpace(handler)
	if h == "bound" {
		h = ""
	} else if rest, ok := strings.CutPrefix(h, "bound "); ok {
		h = strings.TrimSpace(rest)
	}
	c := strings.TrimSpace(controller)
	switch {
	case c == "":
		return h
	case h == "":
		return c
	}
	return c + "." + h
}

// buildHandlerRows turns the window's calls (by outcome) and latency buckets into one row per
// handler, busiest first. Every handler with a calls series is listed, idle ones too (a cron
// job that stopped firing reads 0). Pure.
func buildHandlerRows(calls, buckets []queries.PromResult, windowSeconds float64) []HandlerRow {
	rows := map[handlerKey]*HandlerRow{}
	for _, r := range calls {
		k := handlerKeyOf(r.Metric)
		row, ok := rows[k]
		if !ok {
			row = &HandlerRow{Type: k.typ, Controller: k.controller, Handler: k.handler, Name: handlerName(k.controller, k.handler)}
			rows[k] = row
		}
		v := math.Max(0, safeFloat(r.Value.Float()))
		row.Calls += v
		switch r.Metric["outcome"] {
		case handlerOutcomeError:
			row.Errors += v
		case handlerOutcomeRejected:
			row.Rejected += v
		}
	}
	hists := map[handlerKey][]promBucket{}
	for _, r := range buckets {
		k := handlerKeyOf(r.Metric)
		if rows[k] == nil {
			continue
		}
		le, ok := parseLe(r.Metric["le"])
		if !ok {
			continue
		}
		hists[k] = append(hists[k], promBucket{le: le, count: math.Max(0, safeFloat(r.Value.Float()))})
	}

	out := make([]HandlerRow, 0, len(rows))
	for k, row := range rows {
		// An idle handler is normal (an event nobody emitted, a consumer run once at startup),
		// except a cron job: one with no calls in the window may have stopped firing.
		if row.Calls <= 0 && row.Type != "cron" {
			continue
		}
		if row.Calls > 0 {
			row.ErrorRate = roundTo(row.Errors/row.Calls*100, 2)
		}
		if windowSeconds > 0 {
			row.Rate = roundTo(row.Calls/windowSeconds, 6)
		}
		if bs := mergeBuckets(hists[k]); len(bs) > 0 && row.Calls > 0 {
			row.P50Ms = roundTo(promHistogramQuantile(0.5, bs)*1000, 3)
			row.P95Ms = roundTo(promHistogramQuantile(0.95, bs)*1000, 3)
			row.P99Ms = roundTo(promHistogramQuantile(0.99, bs)*1000, 3)
			row.LatencyCapMs = highestFiniteLe(bs) * 1000
		}
		row.Calls, row.Errors, row.Rejected = roundTo(row.Calls, 2), roundTo(row.Errors, 2), roundTo(row.Rejected, 2)
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Calls != out[j].Calls {
			return out[i].Calls > out[j].Calls
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// parseLe reads a bucket bound ("0.005", "10.0", "+Inf").
func parseLe(s string) (float64, bool) {
	le, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(le) {
		return 0, false
	}
	return le, true
}

// mergeBuckets adds up buckets with the same bound ("10" and "10.0" from two exporters).
func mergeBuckets(in []promBucket) []promBucket {
	by := map[float64]float64{}
	for _, b := range in {
		by[b.le] += b.count
	}
	out := make([]promBucket, 0, len(by))
	for le, c := range by {
		out = append(out, promBucket{le: le, count: c})
	}
	return out
}

func highestFiniteLe(bs []promBucket) float64 {
	var hi float64
	for _, b := range bs {
		if !math.IsInf(b.le, 1) && b.le > hi {
			hi = b.le
		}
	}
	return hi
}

// buildHandlerExceptions lists the exception types thrown in the window per handler type,
// most first, maxHandlerExceptions per type. Types with none thrown in the window are left
// out. Pure.
func buildHandlerExceptions(res []queries.PromResult) []HandlerException {
	all := make([]HandlerException, 0, len(res))
	for _, r := range res {
		n := roundTo(safeFloat(r.Value.Float()), 2)
		if n < 0.5 {
			continue
		}
		all = append(all, HandlerException{Type: r.Metric["type"], Exception: r.Metric["exception"],
			Expected: r.Metric["expected"] == "true", Count: n})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Type != all[j].Type {
			return all[i].Type < all[j].Type
		}
		if all[i].Count != all[j].Count {
			return all[i].Count > all[j].Count
		}
		return all[i].Exception < all[j].Exception
	})
	out := make([]HandlerException, 0, len(all))
	perType := map[string]int{}
	for _, e := range all {
		if perType[e.Type] >= maxHandlerExceptions {
			continue
		}
		perType[e.Type]++
		out = append(out, e)
	}
	return out
}

// handlerTypeLabels are the handler types as the UI names them.
var handlerTypeLabels = map[string]string{
	"cron":  "Cron",
	"ws":    "WebSocket",
	"rpc":   "RPC",
	"rmq":   "RabbitMQ",
	"event": "Event",
	"queue": "Queue",
}

func handlerTypeLabel(t string) string {
	if l, ok := handlerTypeLabels[t]; ok {
		return l
	}
	if t == "" {
		return "Other"
	}
	return t
}

// ---------------------------------------------------------------------------
// For the AI investigation (service_overview)
// ---------------------------------------------------------------------------

// handlersToolNote is the service_overview description's part about the handlers.
const handlersToolNote = " Also its jobs and handlers other than HTTP (cron jobs, WebSocket, RPC, RabbitMQ, event and " +
	"queue handlers) from the service's own counters, which count every call, traced or not: calls, error rate and " +
	"p50/p95/p99 per handler, and the exceptions they threw."

// startServiceHandlers reads the service's handlers in the background, next to the tool's own
// queries; the returned func waits for them and renders them as text ("" when the service has
// none, or there is no metrics store).
func (a *App) startServiceHandlers(ctx context.Context, prom promQuerier, namespace, service, env string, start, end time.Time) func() string {
	if prom == nil || service == "" {
		return func() string { return "" }
	}
	done := make(chan string, 1)
	go func() {
		caps := a.cachedOrDetectCapabilities(ctx)
		resp, err := a.serviceHandlers(ctx, prom, caps, namespace, service, env, start, end)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				done <- "Jobs and handlers: the metrics store did not answer (unknown, not zero).\n"
				return
			}
			done <- ""
			return
		}
		done <- formatServiceHandlers(resp)
	}()
	return func() string { return <-done }
}

// withServiceHandlers puts the handlers after the overview's headline, where the tool
// result's truncation does not reach them (they are short: maxHandlerToolChars).
func withServiceHandlers(detail, handlers string) string {
	if handlers == "" {
		return detail
	}
	if i := strings.Index(detail, "\n\n"); i >= 0 {
		return detail[:i+1] + "\n" + handlers + detail[i+1:]
	}
	return detail + "\n" + handlers
}

// formatServiceHandlers renders the handlers compactly for the model. Pure.
func formatServiceHandlers(r ServiceHandlersResponse) string {
	if len(r.Handlers) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Jobs and handlers other than HTTP (nestjs_handler_* counters: every call, traced or not), %d in the window, busiest first:\n", len(r.Handlers))
	for i, h := range r.Handlers {
		if i == maxHandlerToolRows {
			fmt.Fprintf(&b, "- and %d more\n", len(r.Handlers)-i)
			break
		}
		fmt.Fprintf(&b, "- %s %s: %s calls (%s)", handlerTypeLabel(h.Type), h.Name, fmtNum(math.Round(h.Calls)), fmtPerTime(h.Rate))
		if h.Calls > 0 {
			fmt.Fprintf(&b, ", errors %s (%s)", fmtNum(math.Round(h.Errors)), fmtPct(h.ErrorRate))
			if h.Rejected >= 0.5 {
				fmt.Fprintf(&b, ", rejected %s", fmtNum(math.Round(h.Rejected)))
			}
			if h.P95Ms > 0 || h.P99Ms > 0 {
				fmt.Fprintf(&b, ", p50 %s p95 %s p99 %s", fmtCappedMs(h.P50Ms, h.LatencyCapMs), fmtCappedMs(h.P95Ms, h.LatencyCapMs), fmtCappedMs(h.P99Ms, h.LatencyCapMs))
			}
		}
		b.WriteString("\n")
	}
	if len(r.Exceptions) > 0 {
		b.WriteString("Exceptions thrown by them, per handler type (the counter has no handler label): ")
		for i, e := range r.Exceptions {
			if i > 0 {
				b.WriteString("; ")
			}
			fmt.Fprintf(&b, "%s %s %s", handlerTypeLabel(e.Type), e.Exception, fmtNum(math.Round(e.Count)))
			if e.Expected {
				b.WriteString(" (expected)")
			}
		}
		b.WriteString("\n")
	}
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "INCOMPLETE: no answer for the handlers' %s; those read 0 but are unknown.\n", strings.Join(r.Incomplete, " and "))
	}
	return truncate(b.String(), maxHandlerToolChars)
}

// fmtPerTime is a rate per second, per minute or per hour, whichever reads above 0.1.
func fmtPerTime(perSec float64) string {
	switch {
	case perSec <= 0:
		return "none"
	case perSec >= 0.1:
		return fmt.Sprintf("%.3g/s", perSec)
	case perSec*60 >= 0.1:
		return fmt.Sprintf("%.3g/min", perSec*60)
	}
	return fmt.Sprintf("%.3g/h", perSec*3600)
}

func fmtCappedMs(ms, capMs float64) string {
	if capMs > 0 && ms >= capMs {
		return "≥" + fmtMs(capMs)
	}
	return fmtMs(ms)
}
