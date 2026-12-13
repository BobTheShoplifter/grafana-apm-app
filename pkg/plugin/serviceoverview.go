package plugin

import (
	"context"
	"net/http"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// The service overview: the endpoint page's numbers for every request a service answers
// (all its server and consumer spans together), plus a table of its endpoints. Same queries
// and payload as the endpoint page (endpointdetail.go), from every span in the window,
// except the error groups: the Backend tab's errors section (errortracking.go) has its own.
// Windows spanMetricsWindow allows read span metrics instead (longrange.go): every window of
// five minutes or more when the metrics store counts exactly per step.

// handleServiceOverview serves GET /services/{namespace}/{service}/overview?from=&to=&tracesUid=&environment=
func (a *App) handleServiceOverview(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, emptyEndpointDetail(service, "service", "traces datasource not configured"))
		return
	}
	env := parseEnvironment(req)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("serviceoverview", orgID, roundedUnix(from), roundedUnix(to), namespace, service, tracesUID, env)
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying service overview failed", func(ctx context.Context) (any, error) {
		return a.queryServiceOverview(ctx, headers, tracesUID, detailTarget{namespace: namespace, service: service, env: env}, from, to), nil
	})
}

func (a *App) queryServiceOverview(ctx context.Context, headers http.Header, tracesUID string, t detailTarget, from, to time.Time) EndpointDetailResponse {
	logger := log.DefaultLogger.With("handler", "service-overview", "service", t.service)
	src, ok := a.detailSourcesFor(ctx, headers, tracesUID)
	if !ok {
		return emptyEndpointDetail(t.service, "service", "traces datasource not configured")
	}
	return a.detail(ctx, src, t, detailScope{service: true}, from, to, logger)
}

// handleServiceOverviewTraces serves GET /services/{namespace}/{service}/overview/traces?from=&to=&tracesUid=&status=&order=&minMs=
func (a *App) handleServiceOverviewTraces(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	from, to := parseTimeRange(req)
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if tracesUID == "" || !a.settings.TracesDataSource.Allows(tracesUID) {
		writeJSON(w, EndpointTracesResponse{Mode: "unavailable", Note: "traces datasource not configured", Points: []EndpointTracePoint{}, Traces: []EndpointTraceRow{}})
		return
	}
	status := req.URL.Query().Get("status")
	if status != "error" && status != "ok" {
		status = ""
	}
	order := parseTraceOrder(req.URL.Query())
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("serviceoverviewtraces", orgID, roundedUnix(from), roundedUnix(to), namespace, service, tracesUID, status, order.key())
	headers := req.Header
	a.writeCached(ctx, w, ck, "querying service traces failed", func(ctx context.Context) (any, error) {
		logger := log.DefaultLogger.With("handler", "service-overview-traces", "service", service)
		api := a.newTempoAPI(ctx, headers, tracesUID)
		if api == nil {
			return EndpointTracesResponse{Mode: "unavailable", Note: "traces datasource not configured", Points: []EndpointTracePoint{}, Traces: []EndpointTraceRow{}}, nil
		}
		tctx, cancel := context.WithTimeout(ctx, endpointTracesLimit)
		defer cancel()
		return a.traceList(tctx, api, a.serviceSelectors(namespace, service), status, order, from, to, logger), nil
	})
}
