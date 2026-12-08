package plugin

import (
	"context"
	"math"
	"net/url"
	"sort"
	"strconv"
	"time"
)

// A slowest-first trace list shows the slowest requests in the window, not the slowest of a
// sample of recent ones. Tempo's search cannot order by duration, so the list bounds duration
// instead. It starts at the window's p99 and steps down (p95, p90, then no bound) until a
// search finds enough requests. While a search comes back full (cut short by its limit), it
// raises the bound to the slowest requests found, until one search returns every request over
// the bound: the slowest of those are then the slowest in the window.

const (
	// slowestCandidates is how many requests each bounded search returns. The list keeps the
	// slowest endpointTraceRows of them.
	slowestCandidates = 100
	// slowestRaises caps how often the bound is raised. After that the list shows the slowest
	// requests found (SlowestSearch.Complete is false).
	slowestRaises = 4
)

// SlowestSearch says how a slowest-first list was found.
type SlowestSearch struct {
	// OverMs is the duration bound of the last search (0 when it had none).
	OverMs float64 `json:"overMs"`
	// Complete is true when that search returned every request over OverMs, so the rows are
	// the slowest in the window. It is false when the search limit cut it short: the rows are
	// then the slowest of the newest requests over OverMs.
	Complete bool `json:"complete"`
}

// traceOrder is which requests a trace list shows: the newest (the zero value) or the slowest.
type traceOrder struct {
	slowest bool
	// p99 is the window's p99 the page already knows (0 when it does not).
	p99 time.Duration
}

// parseTraceOrder reads order=slowest and minMs, the window's p99 in ms when the page knows it.
func parseTraceOrder(q url.Values) traceOrder {
	if q.Get("order") != "slowest" {
		return traceOrder{}
	}
	o := traceOrder{slowest: true}
	// NaN and Inf fail one of the comparisons; a day is longer than any request bound.
	if ms, err := strconv.ParseFloat(q.Get("minMs"), 64); err == nil && ms > 0 && ms < float64(24*time.Hour/time.Millisecond) {
		o.p99 = time.Duration(math.Round(ms * float64(time.Millisecond))).Truncate(time.Microsecond)
	}
	return o
}

// key is the order's part of a cache key.
func (o traceOrder) key() string {
	if !o.slowest {
		return ""
	}
	return "slowest:" + strconv.FormatInt(o.p99.Microseconds(), 10)
}

// durationBound is the TraceQL condition keeping requests longer than d (at least d when
// inclusive), in whole microseconds; "" for no bound.
func durationBound(d time.Duration, inclusive bool) string {
	if d <= 0 {
		return ""
	}
	op := " > "
	if inclusive {
		op = " >= "
	}
	return " && span:duration" + op + strconv.FormatInt(d.Microseconds(), 10) + "us"
}

// windowQuantiles is the p99, p95 and p90 of the requests ep matches in [from, to], highest
// first, to the microsecond. It is nil when Tempo cannot say.
func windowQuantiles(ctx context.Context, api *tempoAPI, ep string, from, to time.Time) []time.Duration {
	series, err := api.metricsInstant(ctx, "{"+ep+"} | quantile_over_time(span:duration, .99, .95, .9)", from, to)
	if err != nil {
		return nil
	}
	byP := map[string]float64{}
	for _, s := range series {
		byP[s.Labels["p"]] = finite(s.Value)
	}
	var out []time.Duration
	for _, p := range []string{"0.99", "0.95", "0.9"} {
		if v := byP[p]; v > 0 {
			out = append(out, time.Duration(math.Round(v*float64(time.Second))).Truncate(time.Microsecond))
		}
	}
	return out
}

// slowestEndpointTraces lists the slowest requests ep matches in [from, to], slowest first,
// with the same rows and latency breakdown as the newest list. p99 is the window's p99 when
// the page knows it (0 when it does not, and the search asks Tempo).
func slowestEndpointTraces(ctx context.Context, api *tempoAPI, s endpointSelectors, ep string, from, to time.Time, p99 time.Duration) ([]EndpointTraceRow, SlowestSearch, error) {
	// most_recent makes a full answer the newest requests over the bound. The breakdown search
	// below relies on that to cover the same requests.
	find := func(over time.Duration, inclusive bool) ([]tempoTrace, error) {
		q := "{" + ep + durationBound(over, inclusive) + "} | select(" + traceRowSelect + ") with (most_recent=true)"
		return api.search(ctx, q, from, to, slowestCandidates, 3)
	}

	// Step down until a search finds enough requests. A lower bound finds a superset of what a
	// higher one found, so each search replaces the one before.
	var steps []time.Duration
	if p99 > 0 {
		steps = append(steps, p99)
	}
	asked := false
	var found []tempoTrace
	var over time.Duration
	for i := 0; ; i++ {
		if i == len(steps) {
			if asked {
				break
			}
			asked = true
			for _, q := range windowQuantiles(ctx, api, ep, from, to) {
				if len(steps) == 0 || q < steps[len(steps)-1] {
					steps = append(steps, q)
				}
			}
			steps = append(steps, 0)
		}
		next, err := find(steps[i], false)
		if err != nil {
			if found == nil {
				return nil, SlowestSearch{}, err
			}
			break
		}
		found, over = next, steps[i]
		if len(found) >= endpointTraceRows {
			break
		}
	}

	// Raise the bound to the slowest requests found while a search comes back full.
	complete := len(found) < slowestCandidates
	for r := 0; !complete && r < slowestRaises; r++ {
		roots := slowestRoots(found)
		if len(roots) < endpointTraceRows {
			break
		}
		nth := roots[endpointTraceRows-1].span.Duration.Truncate(time.Microsecond)
		if nth <= over {
			break // as many requests tie at the bound as the search returns
		}
		next, err := find(nth, true)
		if err != nil {
			break
		}
		found, over = next, nth
		complete = len(found) < slowestCandidates
	}

	info := SlowestSearch{OverMs: float64(over) / float64(time.Millisecond), Complete: complete}
	roots := slowestRoots(found)
	if len(roots) > endpointTraceRows {
		roots = roots[:endpointTraceRows]
	}
	if len(roots) == 0 {
		return []EndpointTraceRow{}, info, nil
	}

	// The breakdown: the newest requests at least as slow as the last row, with their calls.
	// Every newer request that slow is in found, and so in the list, so the newest k are the
	// rows (k counts the ones found that slow, ties included).
	least := roots[len(roots)-1].span.Duration.Truncate(time.Microsecond)
	k := 0
	for _, r := range slowestRoots(found) {
		if r.span.Duration >= least {
			k++
		}
	}
	q := "{" + ep + durationBound(least, true) + "} &>> " + s.outbound("") + " | select(" + traceRowSelect + ") with (most_recent=true)"
	withCalls, err := api.search(ctx, q, from, to, k, endpointTraceSpans)
	if err != nil {
		withCalls = nil
	}
	return traceRows(roots, withCalls), info, nil
}

// traceRoot is one request: its trace and its request span.
type traceRoot struct {
	traceID string
	span    tempoSpan
}

// slowestRoots is each request of a search once, at its longest request span, slowest first
// (newest first among equals). Pure, for tests.
func slowestRoots(traces []tempoTrace) []traceRoot {
	out := make([]traceRoot, 0, len(traces))
	for _, tr := range traces {
		var best *tempoSpan
		for i := range tr.Spans {
			sp := &tr.Spans[i]
			if k := sp.Attrs["kind"]; k != "server" && k != "consumer" {
				continue
			}
			if best == nil || sp.Duration > best.Duration {
				best = sp
			}
		}
		if best == nil {
			best = endpointSpanOf(tr)
		}
		if best != nil {
			out = append(out, traceRoot{traceID: tr.TraceID, span: *best})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].span.Duration != out[j].span.Duration {
			return out[i].span.Duration > out[j].span.Duration
		}
		return out[i].span.StartMs > out[j].span.StartMs
	})
	return out
}

// traceRows builds each request's row from its request span and the outbound calls the calls
// search returned for its trace (none when the trace is missing from it).
func traceRows(roots []traceRoot, withCalls []tempoTrace) []EndpointTraceRow {
	calls := map[string]tempoTrace{}
	for _, tr := range withCalls {
		calls[tr.TraceID] = tr
	}
	rows := make([]EndpointTraceRow, 0, len(roots))
	for _, r := range roots {
		var outbound []tempoSpan
		if full, ok := calls[r.traceID]; ok {
			for _, sp := range full.Spans {
				if sp.SpanID != r.span.SpanID && (sp.Attrs["kind"] == "client" || sp.Attrs["kind"] == "producer") && within(r.span, sp) {
					outbound = append(outbound, sp)
				}
			}
		}
		rows = append(rows, buildTraceRow(r.traceID, r.span, outbound))
	}
	return rows
}
