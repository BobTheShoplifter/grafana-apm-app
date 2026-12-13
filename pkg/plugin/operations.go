package plugin

import (
	"context"
	"net/http"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

func (a *App) handleOperations(w http.ResponseWriter, req *http.Request) {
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
	ck := cacheKey("operations", orgID, roundedUnix(from), roundedUnix(to), namespace, service, environment)
	a.writeCached(ctx, w, ck, "querying operations failed", func(ctx context.Context) (any, error) {
		caps := a.cachedOrDetectCapabilities(ctx)
		if !caps.SpanMetrics.Detected {
			return []queries.OperationSummary{}, nil
		}
		return a.queryOperations(ctx, caps, namespace, service, environment, from, to), nil
	})
}

func (a *App) queryOperations(
	ctx context.Context,
	caps queries.Capabilities,
	namespace, service, environment string,
	from, to time.Time,
) []queries.OperationSummary {
	logger := log.DefaultLogger.With("handler", "operations")
	callsMetric := caps.SpanMetrics.CallsMetric
	durationUnit := caps.SpanMetrics.DurationUnit
	durationBucket := caps.SpanMetrics.DurationMetric

	// Over the selected window (as the endpoints table), not the last 5 minutes before `to`.
	rangeStr := computeRangeStr(from, to)

	// Build label filter
	labelFilter := a.otelCfg.ServiceFilter(service, namespace)
	if environment != "" {
		labelFilter += ", " + envMatcher(a.otelCfg.Labels.DeploymentEnv, environment)
	}

	groupBy := a.otelCfg.Labels.SpanName + ", " + a.otelCfg.Labels.SpanKind
	rateQuery := otelconfig.Rate(callsMetric, labelFilter, groupBy, rangeStr)
	errorQuery := otelconfig.Rate(callsMetric, a.otelCfg.ErrorFilter(labelFilter), groupBy, rangeStr)
	p50Query := otelconfig.Quantile(0.50, durationBucket, labelFilter, groupBy, a.otelCfg.Labels.Le, rangeStr)
	p95Query := otelconfig.Quantile(0.95, durationBucket, labelFilter, groupBy, a.otelCfg.Labels.Le, rangeStr)
	p99Query := otelconfig.Quantile(0.99, durationBucket, labelFilter, groupBy, a.otelCfg.Labels.Le, rangeStr)

	resultMap := a.runInstantQueries(ctx, to, []QueryJob{
		{"rate", rateQuery},
		{"error", errorQuery},
		{"p50", p50Query},
		{"p95", p95Query},
		{"p99", p99Query},
	}, logger)

	type opKey struct {
		spanName string
		spanKind string
	}

	opsMap := make(map[opKey]*queries.OperationSummary)
	getOrCreate := func(r queries.PromResult) *queries.OperationSummary {
		k := opKey{
			spanName: r.Metric[a.otelCfg.Labels.SpanName],
			spanKind: r.Metric[a.otelCfg.Labels.SpanKind],
		}
		if o, ok := opsMap[k]; ok {
			return o
		}
		o := &queries.OperationSummary{
			SpanName:     k.spanName,
			SpanKind:     a.otelCfg.FormatSpanKind(k.spanKind),
			SpanKindRaw:  k.spanKind,
			DurationUnit: durationUnit,
		}
		opsMap[k] = o
		return o
	}

	// The error rate divides by the unrounded rate (the rounded one is only for display).
	rawRate := make(map[*queries.OperationSummary]float64)
	for _, r := range resultMap["rate"] {
		o := getOrCreate(r)
		rawRate[o] = r.Value.Float()
		o.Rate = roundTo(rawRate[o], 3)
	}

	for _, r := range resultMap["error"] {
		o := getOrCreate(r)
		o.ErrorRate = calculateErrorRate(r.Value.Float(), rawRate[o])
	}

	for _, r := range resultMap["p50"] {
		o := getOrCreate(r)
		v := r.Value.Float()
		if isValidMetricValue(v) {
			o.P50Duration = roundTo(v, 2)
		}
	}
	for _, r := range resultMap["p95"] {
		o := getOrCreate(r)
		v := r.Value.Float()
		if isValidMetricValue(v) {
			o.P95Duration = roundTo(v, 2)
		}
	}
	for _, r := range resultMap["p99"] {
		o := getOrCreate(r)
		v := r.Value.Float()
		if isValidMetricValue(v) {
			o.P99Duration = roundTo(v, 2)
		}
	}

	ops := make([]queries.OperationSummary, 0, len(opsMap))
	for _, o := range opsMap {
		ops = append(ops, *o)
	}
	return ops
}
