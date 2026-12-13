package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// tempoAPI talks to Tempo's own HTTP API (/api/metrics/query, /api/metrics/query_range,
// /api/search) through Grafana's datasource proxy. The native JSON is simpler to read than
// /api/ds/query frames and carries what frames drop: exemplars, typed attribute values and
// the spans of each search result.
type tempoAPI struct {
	base    string
	headers http.Header
	token   string
	client  *http.Client
	// maxBody caps an answer's size (tempoMaxBody when 0).
	maxBody int64
}

const (
	tempoAPITimeout = 45 * time.Second
	// tempoMaxBody is the largest answer read; a larger one is an error.
	tempoMaxBody = 32 << 20
)

func (a *App) newTempoAPI(ctx context.Context, headers http.Header, uid string) *tempoAPI {
	base := a.proxyURL(uid)
	if base == "" {
		return nil
	}
	return &tempoAPI{
		base:    base,
		headers: headers,
		token:   a.resolveServiceToken(ctx),
		client:  &http.Client{Timeout: tempoAPITimeout, Transport: queries.RedirectBlockingTransport(nil)},
	}
}

func (t *tempoAPI) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	applyProxyAuth(req, t.headers, t.token)
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	// The rest of a body is drained so the connection is reused, but not past the cap: draining
	// an oversized answer would hold the connection, and the caller's concurrency slot, until
	// the client timeout.
	drain := true
	defer func() {
		if drain {
			_, _ = io.Copy(io.Discard, resp.Body)
		}
		resp.Body.Close() //nolint:errcheck
	}()
	limit := t.maxBody
	if limit <= 0 {
		limit = tempoMaxBody
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		drain = false
		return nil, err
	}
	if int64(len(body)) > limit {
		drain = false
		return nil, fmt.Errorf("tempo %s answered more than %d bytes", path, limit)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("tempo %s returned HTTP %d: %s", path, resp.StatusCode, truncateStr(string(body)))
	}
	return body, nil
}

// tempoValue is an OTLP AnyValue as Tempo renders it in JSON: int64 values arrive as strings.
type tempoValue struct {
	StringValue *string      `json:"stringValue,omitempty"`
	IntValue    *json.Number `json:"intValue,omitempty"`
	DoubleValue *float64     `json:"doubleValue,omitempty"`
	BoolValue   *bool        `json:"boolValue,omitempty"`
}

func (v tempoValue) String() string {
	switch {
	case v.StringValue != nil:
		return *v.StringValue
	case v.IntValue != nil:
		return v.IntValue.String()
	case v.DoubleValue != nil:
		return strconv.FormatFloat(*v.DoubleValue, 'f', -1, 64)
	case v.BoolValue != nil:
		return strconv.FormatBool(*v.BoolValue)
	}
	return ""
}

type tempoKV struct {
	Key   string     `json:"key"`
	Value tempoValue `json:"value"`
}

// kvMap turns Tempo's label list into a map. Tempo labels a missing group-by attribute
// "nil"; that becomes "" so callers test one thing.
func kvMap(kvs []tempoKV) map[string]string {
	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		v := kv.Value.String()
		if v == "nil" {
			v = ""
		}
		m[kv.Key] = v
	}
	return m
}

// tmPoint is one bucket of a TraceQL metrics range series. Value is NaN-free: Tempo
// omits the value of an empty bucket, which reads as 0 here.
type tmPoint struct {
	TimeMs int64
	Value  float64
}

type tmExemplar struct {
	TimeMs  int64
	Value   float64
	TraceID string
	SpanID  string
}

type tmSeries struct {
	Labels    map[string]string
	Points    []tmPoint
	Exemplars []tmExemplar
	// Value is the result of an instant query.
	Value float64
}

type tempoMetricsJSON struct {
	Series []struct {
		Labels  []tempoKV `json:"labels"`
		Samples []struct {
			TimestampMs json.Number `json:"timestampMs"`
			Value       float64     `json:"value"`
		} `json:"samples"`
		Exemplars []struct {
			Labels      []tempoKV   `json:"labels"`
			Value       float64     `json:"value"`
			TimestampMs json.Number `json:"timestampMs"`
		} `json:"exemplars"`
		Value float64 `json:"value"`
	} `json:"series"`
}

func parseTempoMetrics(body []byte) ([]tmSeries, error) {
	var raw tempoMetricsJSON
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	out := make([]tmSeries, 0, len(raw.Series))
	for _, s := range raw.Series {
		ts := tmSeries{Labels: kvMap(s.Labels), Value: s.Value}
		for _, p := range s.Samples {
			ms, _ := p.TimestampMs.Int64()
			ts.Points = append(ts.Points, tmPoint{TimeMs: ms, Value: p.Value})
		}
		for _, e := range s.Exemplars {
			ms, _ := e.TimestampMs.Int64()
			l := kvMap(e.Labels)
			ts.Exemplars = append(ts.Exemplars, tmExemplar{TimeMs: ms, Value: e.Value, TraceID: l["trace:id"], SpanID: l["span:id"]})
		}
		out = append(out, ts)
	}
	return out, nil
}

// tempoMaxRange is Tempo's default limit on a query's time range (the query frontend's
// max_duration, 168h): a longer range is refused with HTTP 400.
const tempoMaxRange = 168 * time.Hour

// clampTempoRange moves from forward so [from, to] stays under tempoMaxRange even after Tempo
// widens it to whole steps (start down, end up): from lands on a step boundary at least two
// steps inside the limit. A range already inside it is left alone. Pure.
func clampTempoRange(from, to time.Time, step time.Duration) time.Time {
	if step <= 0 {
		step = time.Minute
	}
	earliest := to.Add(-tempoMaxRange + 2*step)
	if !from.Before(earliest) {
		return from
	}
	s := int64(step)
	return time.Unix(0, (earliest.UnixNano()+s-1)/s*s)
}

// metricsRange runs a TraceQL metrics query over [from, to] in buckets of step (from clamped by
// clampTempoRange).
func (t *tempoAPI) metricsRange(ctx context.Context, query string, from, to time.Time, step time.Duration) ([]tmSeries, error) {
	from = clampTempoRange(from, to, step)
	body, err := t.get(ctx, "/api/metrics/query_range", url.Values{
		"q":     {query},
		"start": {strconv.FormatInt(from.Unix(), 10)},
		"end":   {strconv.FormatInt(to.Unix(), 10)},
		"step":  {fmt.Sprintf("%ds", int(step.Seconds()))},
	})
	if err != nil {
		return nil, err
	}
	return parseTempoMetrics(body)
}

// metricsInstant runs a TraceQL metrics query as one value per series over [from, to]:
// a count_over_time is the count in the whole window, a quantile_over_time the exact
// quantile of every span in it.
func (t *tempoAPI) metricsInstant(ctx context.Context, query string, from, to time.Time) ([]tmSeries, error) {
	from = clampTempoRange(from, to, time.Minute)
	body, err := t.get(ctx, "/api/metrics/query", url.Values{
		"q":     {query},
		"start": {strconv.FormatInt(from.Unix(), 10)},
		"end":   {strconv.FormatInt(to.Unix(), 10)},
	})
	if err != nil {
		return nil, err
	}
	return parseTempoMetrics(body)
}

// tempoSpan is one span of a search result. Attributes hold every select()ed value, with
// intrinsics under their bare names ("status", "kind", "statusMessage") and resource or
// span attributes without their scope ("service.name", "db.system").
type tempoSpan struct {
	SpanID   string
	Name     string
	StartMs  float64
	Duration time.Duration
	Attrs    map[string]string
}

type tempoTrace struct {
	TraceID         string
	RootServiceName string
	RootTraceName   string
	StartMs         float64
	Spans           []tempoSpan
}

type tempoSearchJSON struct {
	Traces []struct {
		TraceID           string `json:"traceID"`
		RootServiceName   string `json:"rootServiceName"`
		RootTraceName     string `json:"rootTraceName"`
		StartTimeUnixNano string `json:"startTimeUnixNano"`
		SpanSet           *struct {
			Spans []tempoSearchSpanJSON `json:"spans"`
		} `json:"spanSet"`
		SpanSets []struct {
			Spans []tempoSearchSpanJSON `json:"spans"`
		} `json:"spanSets"`
	} `json:"traces"`
}

type tempoSearchSpanJSON struct {
	SpanID            string    `json:"spanID"`
	Name              string    `json:"name"`
	StartTimeUnixNano string    `json:"startTimeUnixNano"`
	DurationNanos     string    `json:"durationNanos"`
	Attributes        []tempoKV `json:"attributes"`
}

func nanosToMs(s string) float64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return float64(n) / 1e6
}

// parseTempoSearch flattens a search response. Tempo repeats the first span set under both
// `spanSet` and `spanSets`, so spans are deduplicated by ID within a trace.
func parseTempoSearch(body []byte) ([]tempoTrace, error) {
	var raw tempoSearchJSON
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	out := make([]tempoTrace, 0, len(raw.Traces))
	for _, tr := range raw.Traces {
		t := tempoTrace{
			TraceID:         padTraceID(tr.TraceID),
			RootServiceName: tr.RootServiceName,
			RootTraceName:   tr.RootTraceName,
			StartMs:         nanosToMs(tr.StartTimeUnixNano),
		}
		seen := map[string]bool{}
		add := func(spans []tempoSearchSpanJSON) {
			for _, s := range spans {
				if seen[s.SpanID] {
					continue
				}
				seen[s.SpanID] = true
				dur, _ := strconv.ParseInt(s.DurationNanos, 10, 64)
				attrs := kvMap(s.Attributes)
				name := s.Name
				if name == "" {
					name = attrs["name"]
				}
				t.Spans = append(t.Spans, tempoSpan{
					SpanID:   s.SpanID,
					Name:     name,
					StartMs:  nanosToMs(s.StartTimeUnixNano),
					Duration: time.Duration(dur),
					Attrs:    attrs,
				})
			}
		}
		if tr.SpanSet != nil {
			add(tr.SpanSet.Spans)
		}
		for _, ss := range tr.SpanSets {
			add(ss.Spans)
		}
		out = append(out, t)
	}
	return out, nil
}

// padTraceID restores the leading zeros Tempo's search drops from a 128-bit trace ID.
func padTraceID(id string) string {
	if n := len(id); n > 16 && n < 32 {
		return strings.Repeat("0", 32-n) + id
	}
	if n := len(id); n > 0 && n < 16 {
		return strings.Repeat("0", 16-n) + id
	}
	return id
}

// search runs one TraceQL search. spss caps the spans returned per span set.
func (t *tempoAPI) search(ctx context.Context, query string, from, to time.Time, limit, spss int) ([]tempoTrace, error) {
	from = clampTempoRange(from, to, time.Minute)
	body, err := t.get(ctx, "/api/search", url.Values{
		"q":     {query},
		"start": {strconv.FormatInt(from.Unix(), 10)},
		"end":   {strconv.FormatInt(to.Unix(), 10)},
		"limit": {strconv.Itoa(limit)},
		"spss":  {strconv.Itoa(spss)},
	})
	if err != nil {
		return nil, err
	}
	return parseTempoSearch(body)
}

// traceQLQuote renders s as a TraceQL string literal.
func traceQLQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
}

// metricsBuckets is how many points a range series gets over the window.
const metricsBuckets = 60

// metricsStep picks a bucket width giving about metricsBuckets points over [from, to],
// rounded up to a whole minute, at least one minute.
func metricsStep(from, to time.Time) time.Duration {
	step := to.Sub(from) / metricsBuckets
	if step < time.Minute {
		return time.Minute
	}
	return ((step + time.Minute - 1) / time.Minute) * time.Minute
}
