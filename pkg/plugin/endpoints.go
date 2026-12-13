package plugin

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// httpMethods recognized when parsing span_name like "GET /path".
var httpMethods = map[string]bool{
	"GET": true, "POST": true, "PUT": true, "DELETE": true,
	"PATCH": true, "HEAD": true, "OPTIONS": true, "CONNECT": true, "TRACE": true,
}

// parseHTTPSpanName extracts the HTTP method and route from a span_name
// like "GET /some/path". Also handles bare methods like "GET".
// Returns (method, route) or ("", spanName) if no HTTP method is found.
func parseHTTPSpanName(name string) (method, route string) {
	if idx := strings.IndexByte(name, ' '); idx > 0 && idx < 10 {
		candidate := name[:idx]
		if httpMethods[candidate] {
			return candidate, strings.TrimSpace(name[idx+1:])
		}
	}
	// Bare HTTP method with no path (e.g., "GET")
	if httpMethods[name] {
		return name, ""
	}
	return "", name
}

func (a *App) handleEndpoints(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	environment := parseEnvironment(req)

	if !requireServiceParam(w, service) {
		return
	}

	from, to := parseTimeRange(req)

	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("endpoints", orgID, roundedUnix(from), roundedUnix(to), computeRangeStr(from, to), namespace, service, environment)
	a.writeCached(ctx, w, ck, "querying endpoints failed", func(ctx context.Context) (any, error) {
		caps := a.cachedOrDetectCapabilities(ctx)
		if !caps.SpanMetrics.Detected {
			return queries.EndpointGroups{}, nil
		}
		return endpointsAnswer{a.queryEndpoints(ctx, caps, namespace, service, environment, from, to)}, nil
	})
}

// endpointsAnswer is the endpoints payload: one with something unknown (Incomplete) is served but
// not cached. A query that failed on an empty group leaves nothing unknown, so that one is kept.
type endpointsAnswer struct{ queries.EndpointGroups }

func (r endpointsAnswer) uncacheable() bool { return len(r.Incomplete) > 0 }

func (a *App) queryEndpoints(
	ctx context.Context,
	caps queries.Capabilities,
	namespace, service, environment string,
	from, to time.Time,
) queries.EndpointGroups {
	logger := log.DefaultLogger.With("handler", "endpoints")
	callsMetric := caps.SpanMetrics.CallsMetric
	durationUnit := caps.SpanMetrics.DurationUnit
	durationBucket := caps.SpanMetrics.DurationMetric

	rangeStr := computeRangeStr(from, to)

	baseFilter := a.otelCfg.ServiceFilter(service, namespace)
	if environment != "" {
		baseFilter += ", " + envMatcher(a.otelCfg.Labels.DeploymentEnv, environment)
	}
	// A span is gRPC when it carries the gRPC service: the "grpc" category's rule, which also
	// tells which inbound endpoints are gRPC methods.
	rpc := fmt.Sprintf(`, %s!=""`, a.otelCfg.Labels.RPCService)
	server := baseFilter + fmt.Sprintf(`, %s="%s"`, a.otelCfg.Labels.SpanKind, a.otelCfg.SpanKinds.Server)

	categories := []endpointCategory{
		{
			// Every inbound endpoint, HTTP or gRPC: Protocol says which, where it is known.
			name:       "http",
			filter:     server,
			groupBy:    a.otelCfg.Labels.SpanName,
			grpcFilter: server + rpc,
			keyExtract: func(r queries.PromResult) queries.EndpointSummary {
				name := r.Metric[a.otelCfg.Labels.SpanName]
				method, route := parseHTTPSpanName(name)
				protocol := ""
				if method != "" {
					protocol = protocolHTTP
				}
				return queries.EndpointSummary{
					SpanName:   name,
					HTTPMethod: method,
					HTTPRoute:  route,
					Protocol:   protocol,
				}
			},
		},
		{
			// The gRPC methods the service calls; the ones it serves are inbound endpoints.
			name:    "grpc",
			filter:  baseFilter + rpc + fmt.Sprintf(`, %s="%s"`, a.otelCfg.Labels.SpanKind, a.otelCfg.SpanKinds.Client),
			groupBy: a.otelCfg.Labels.RPCService + ", " + a.otelCfg.Labels.RPCMethod,
			keyExtract: func(r queries.PromResult) queries.EndpointSummary {
				return queries.EndpointSummary{
					SpanName:   r.Metric[a.otelCfg.Labels.RPCService] + "/" + r.Metric[a.otelCfg.Labels.RPCMethod],
					RPCService: r.Metric[a.otelCfg.Labels.RPCService],
					RPCMethod:  r.Metric[a.otelCfg.Labels.RPCMethod],
				}
			},
		},
		{
			name:    "database",
			filter:  baseFilter + fmt.Sprintf(`, %s!=""`, a.otelCfg.Labels.DBSystem),
			groupBy: a.otelCfg.Labels.DBSystem + ", " + a.otelCfg.Labels.SpanName,
			keyExtract: func(r queries.PromResult) queries.EndpointSummary {
				return queries.EndpointSummary{
					SpanName: r.Metric[a.otelCfg.Labels.SpanName],
					DBSystem: r.Metric[a.otelCfg.Labels.DBSystem],
				}
			},
		},
		{
			name:    "messaging",
			filter:  baseFilter + fmt.Sprintf(`, %s=~"%s|%s"`, a.otelCfg.Labels.SpanKind, a.otelCfg.SpanKinds.Consumer, a.otelCfg.SpanKinds.Producer),
			groupBy: a.otelCfg.Labels.SpanName + ", " + a.otelCfg.Labels.SpanKind,
			keyExtract: func(r queries.PromResult) queries.EndpointSummary {
				kind := "Consumer"
				if r.Metric[a.otelCfg.Labels.SpanKind] == a.otelCfg.SpanKinds.Producer {
					kind = "Producer"
				}
				return queries.EndpointSummary{
					SpanName:      r.Metric[a.otelCfg.Labels.SpanName],
					MessagingKind: kind,
				}
			},
		},
		{
			name:    "internal",
			filter:  baseFilter + fmt.Sprintf(`, %s="%s"`, a.otelCfg.Labels.SpanKind, a.otelCfg.SpanKinds.Internal),
			groupBy: a.otelCfg.Labels.SpanName,
			keyExtract: func(r queries.PromResult) queries.EndpointSummary {
				return queries.EndpointSummary{
					SpanName: r.Metric[a.otelCfg.Labels.SpanName],
				}
			},
		},
		{
			// Outbound CLIENT spans by span name, database calls aside (they have their own
			// section). gRPC calls are here too, by span name, besides the gRPC section's methods.
			name:    "client",
			filter:  baseFilter + fmt.Sprintf(`, %s="%s", %s=""`, a.otelCfg.Labels.SpanKind, a.otelCfg.SpanKinds.Client, a.otelCfg.Labels.DBSystem),
			groupBy: a.otelCfg.Labels.SpanName,
			keyExtract: func(r queries.PromResult) queries.EndpointSummary {
				name := r.Metric[a.otelCfg.Labels.SpanName]
				method, route := parseHTTPSpanName(name)
				return queries.EndpointSummary{
					SpanName:   name,
					HTTPMethod: method,
					HTTPRoute:  route,
				}
			},
		},
	}

	groups := queries.EndpointGroups{
		DurationUnit: durationUnit,
		HTTP:         []queries.EndpointSummary{},
		GRPC:         []queries.EndpointSummary{},
		Database:     []queries.EndpointSummary{},
		Messaging:    []queries.EndpointSummary{},
		Internal:     []queries.EndpointSummary{},
		Client:       []queries.EndpointSummary{},
	}

	type categoryResult struct {
		name       string
		endpoints  []queries.EndpointSummary
		failedJobs []string
	}

	var wg sync.WaitGroup
	ch := make(chan categoryResult, len(categories))

	for _, cat := range categories {
		wg.Add(1)
		go func(c endpointCategory) {
			defer wg.Done()
			eps, failedJobs := a.queryEndpointCategory(ctx, logger, c, callsMetric, durationBucket, rangeStr, durationUnit, to)
			ch <- categoryResult{name: c.name, endpoints: eps, failedJobs: failedJobs}
		}(cat)
	}

	go func() {
		wg.Wait()
		close(ch)
	}()

	for r := range ch {
		eps := r.endpoints
		if r.name == "http" || r.name == "client" {
			eps = filterNoisyEndpoints(eps)
		}
		if endpointGroupIncomplete(r.failedJobs, len(eps)) {
			groups.Incomplete = append(groups.Incomplete, r.name)
		}
		switch r.name {
		case "http":
			groups.HTTP = eps
		case "grpc":
			groups.GRPC = eps
		case "database":
			groups.Database = eps
		case "messaging":
			groups.Messaging = eps
		case "internal":
			groups.Internal = eps
		case "client":
			groups.Client = eps
		}
	}
	sort.Strings(groups.Incomplete)

	return groups
}

// endpointGroupIncomplete reports whether a group's failed queries (failedJobs) leave something
// on screen unknown, so EndpointGroups.Incomplete names it: its rows, when the rate query that
// defines them failed, or columns of the rows it has (rows: how many it shows). An error,
// latency or gRPC-marker query that fails on a group with no rows leaves nothing missing: an
// HTTP-only service whose gRPC p99 got a 429 has no gRPC calls, not unknown ones.
func endpointGroupIncomplete(failedJobs []string, rows int) bool {
	return containsString(failedJobs, "rate") || (len(failedJobs) > 0 && rows > 0)
}

// endpointCategory is one group of the endpoints response: the spans its filter matches, one
// endpoint per groupBy value.
type endpointCategory struct {
	name       string
	filter     string
	groupBy    string
	keyExtract func(queries.PromResult) queries.EndpointSummary
	// grpcFilter, when set, marks the endpoints whose spans match it too as gRPC (Protocol).
	grpcFilter string
}

func (a *App) queryEndpointCategory(
	ctx context.Context,
	logger log.Logger,
	c endpointCategory,
	callsMetric, durationBucket, rangeStr, durationUnit string,
	at time.Time,
) (eps []queries.EndpointSummary, failedJobs []string) {
	filter, groupBy, keyExtract := c.filter, c.groupBy, c.keyExtract
	rateQ := otelconfig.Rate(callsMetric, filter, groupBy, rangeStr)
	errorQ := otelconfig.Rate(callsMetric, a.otelCfg.ErrorFilter(filter), groupBy, rangeStr)
	p50Q := otelconfig.Quantile(0.50, durationBucket, filter, groupBy, a.otelCfg.Labels.Le, rangeStr)
	p95Q := otelconfig.Quantile(0.95, durationBucket, filter, groupBy, a.otelCfg.Labels.Le, rangeStr)
	p99Q := otelconfig.Quantile(0.99, durationBucket, filter, groupBy, a.otelCfg.Labels.Le, rangeStr)

	jobs := []QueryJob{
		{"rate", rateQ},
		{"error", errorQ},
		{"p50", p50Q},
		{"p95", p95Q},
		{"p99", p99Q},
	}
	if c.grpcFilter != "" {
		jobs = append(jobs, QueryJob{"grpc", otelconfig.Rate(callsMetric, c.grpcFilter, groupBy, rangeStr)})
	}
	resultMap, failedJobs := a.runInstantQueriesChecked(ctx, at, jobs, logger)

	// Build endpoint map keyed by span name
	epsMap := make(map[string]*queries.EndpointSummary)
	getOrCreate := func(r queries.PromResult) *queries.EndpointSummary {
		base := keyExtract(r)
		key := base.SpanName
		if ep, ok := epsMap[key]; ok {
			return ep
		}
		base.DurationUnit = durationUnit
		epsMap[key] = &base
		return &base
	}

	// The error rate divides by the unrounded rate: a rate rounded to 3 decimals is off by up
	// to 30% at 0.0016 req/s, and 0 below 0.0005.
	rawRate := make(map[*queries.EndpointSummary]float64)
	for _, r := range resultMap["rate"] {
		ep := getOrCreate(r)
		rawRate[ep] = r.Value.Float()
		ep.Rate = roundTo(rawRate[ep], 3)
	}
	for _, r := range resultMap["error"] {
		ep := getOrCreate(r)
		ep.ErrorRate = calculateErrorRate(r.Value.Float(), rawRate[ep])
	}
	for _, r := range resultMap["p50"] {
		ep := getOrCreate(r)
		v := r.Value.Float()
		if isValidMetricValue(v) {
			ep.P50Duration = roundDuration(v, durationUnit)
		}
	}
	for _, r := range resultMap["p95"] {
		ep := getOrCreate(r)
		v := r.Value.Float()
		if isValidMetricValue(v) {
			ep.P95Duration = roundDuration(v, durationUnit)
		}
	}
	for _, r := range resultMap["p99"] {
		ep := getOrCreate(r)
		v := r.Value.Float()
		if isValidMetricValue(v) {
			ep.P99Duration = roundDuration(v, durationUnit)
		}
	}

	// gRPC methods, whatever their names look like.
	for _, r := range resultMap["grpc"] {
		if ep, ok := epsMap[keyExtract(r).SpanName]; ok {
			ep.Protocol = protocolGRPC
		}
	}

	eps = make([]queries.EndpointSummary, 0, len(epsMap))
	for _, ep := range epsMap {
		eps = append(eps, *ep)
	}
	return eps, failedJobs
}

// noisyPathSegments are framework-generated route segments that clutter the
// Server tab without providing actionable insight. Matched anywhere in the path.
var noisyPathSegments = []string{
	"/_next/",
	"/__next",
	"/_nuxt/",
	"/.well-known/",
	"/_app/",     // SvelteKit
	"/@vite/",    // Vite dev
	"/@fs/",      // Vite dev
	"/__webpack", // Webpack dev
}

// noisyPathPrefixes are matched only at the start of the path.
var noisyPathPrefixes = []string{
	"/static/",
	"/assets/",
	"/public/",
}

// noisyPathSuffixes are static-content file extensions that are not
// interesting API routes.
var noisyPathSuffixes = []string{
	".js", ".css", ".map",
	".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico", ".webp", ".avif",
	".woff", ".woff2", ".ttf", ".eot",
	".xml", ".txt", ".webmanifest",
}

// noisyExactPaths are specific well-known static paths to filter.
var noisyExactPaths = map[string]bool{
	"/manifest.json":     true,
	"/robots.txt":        true,
	"/favicon.ico":       true,
	"/sitemap.xml":       true,
	"/browserconfig.xml": true,
}

// isNoisyRoute checks if a route is a framework-generated static asset path.
func isNoisyRoute(route string) bool {
	r := strings.ToLower(route)
	if noisyExactPaths[r] {
		return true
	}
	for _, seg := range noisyPathSegments {
		if strings.Contains(r, seg) {
			return true
		}
	}
	for _, p := range noisyPathPrefixes {
		if strings.HasPrefix(r, p) {
			return true
		}
	}
	for _, s := range noisyPathSuffixes {
		if strings.HasSuffix(r, s) {
			return true
		}
	}
	return false
}

// filterNoisyEndpoints removes framework-generated static asset routes from
// HTTP endpoint lists so users see only their real API endpoints.
func filterNoisyEndpoints(eps []queries.EndpointSummary) []queries.EndpointSummary {
	out := make([]queries.EndpointSummary, 0, len(eps))
	for _, ep := range eps {
		route := ep.HTTPRoute
		if route == "" {
			route = ep.SpanName
		}
		if !isNoisyRoute(route) {
			out = append(out, ep)
		}
	}
	return out
}
