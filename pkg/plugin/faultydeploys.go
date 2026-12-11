package plugin

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Faulty deploys: a service version that started serving within the last hour (it served nothing
// in the hour before that) and fails far more of its requests than the service did before it,
// from span metrics by service.version over every request. One query answers it for every
// service, so the service list can mark them. The same check backs a metric alert rule
// (ServiceDeployFaulty); the thresholds below match it.

const (
	faultyWindow   = 10 * time.Minute // the new version's errors are read over this
	faultyMinCalls = 10               // requests the new version needs in the window
	faultyMinRatio = 0.05             // the new version fails at least this share
	faultyFactor   = 3                // and this many times what the service failed before it
	faultySlack    = 0.01             // plus this, so a service that never failed needs a real jump
)

// FaultyDeploy is a version that looks like it broke its service.
type FaultyDeploy struct {
	Service     string `json:"service"`
	Namespace   string `json:"namespace"`
	Environment string `json:"environment,omitempty"`
	Version     string `json:"version"`
	// ErrorRate is the share of the version's requests that failed in the last 10 minutes, and
	// BeforeRate the service's in the hour before the version started (percent).
	ErrorRate  float64 `json:"errorRate"`
	BeforeRate float64 `json:"beforeRate"`
	Requests   float64 `json:"requests"`
}

// FaultyDeploysResponse is GET /faulty-deploys.
type FaultyDeploysResponse struct {
	Deploys []FaultyDeploy `json:"deploys"`
	// At is when it was evaluated (unix seconds).
	At int64 `json:"at"`
}

func (r FaultyDeploysResponse) uncacheable() bool { return false }

// handleFaultyDeploys serves GET /faulty-deploys?environment=&to=
func (a *App) handleFaultyDeploys(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	env := parseEnvironment(req)
	_, to := parseTimeRange(req)
	// Within a minute of now the answer is now's: the list is a current state.
	if time.Since(to) < time.Minute {
		to = time.Now().Truncate(time.Minute)
	}
	orgID := req.Header.Get("X-Grafana-Org-Id")
	ck := cacheKey("faulty-deploys", orgID, roundedUnix(to), env)
	a.writeCached(w, ck, "querying faulty deploys failed", func() (any, error) {
		client := a.prom(ctx)
		if client == nil {
			return FaultyDeploysResponse{Deploys: []FaultyDeploy{}, At: to.Unix()}, nil
		}
		return a.faultyDeploys(ctx, client, a.cachedOrDetectCapabilities(ctx).SpanMetrics.CallsMetric, env, to)
	})
}

// faultyQueries builds the check and the before-the-version error share. Pure.
func (a *App) faultyQueries(callsMetric, env string) (check, before string) {
	l := a.otelCfg.Labels
	svcBy := strings.Join(nonEmpty(l.ServiceName, l.ServiceNamespace, l.DeploymentEnv), ", ")
	by := svcBy + ", " + l.ServiceVersion
	sel := matchers(fmt.Sprintf(`%s="%s"`, l.SpanKind, a.otelCfg.SpanKinds.Server), envMatcher(l.DeploymentEnv, env))
	errSel := matchers(sel, fmt.Sprintf(`%s="%s"`, l.StatusCode, a.otelCfg.StatusCodes.Error))
	w := promDuration(faultyWindow)
	all := func(rangeOffset string) string { return fmt.Sprintf("%s{%s}[%s]", callsMetric, sel, rangeOffset) }
	errs := func(rangeOffset string) string { return fmt.Sprintf("%s{%s}[%s]", callsMetric, errSel, rangeOffset) }
	// A service without a single error in that hour has no error series: count it as zero, or
	// the comparison below finds no match and a healthy service could never be flagged.
	before = fmt.Sprintf("(sum by (%[1]s) (rate(%[2]s offset 1h)) or sum by (%[1]s) (rate(%[3]s offset 1h)) * 0) / sum by (%[1]s) (rate(%[3]s offset 1h))",
		svcBy, errs("1h"), all("1h"))
	check = fmt.Sprintf(
		"((sum by (%[1]s) (rate(%[3]s)) / sum by (%[1]s) (rate(%[4]s))) > %[6]g "+
			"and on (%[1]s) sum by (%[1]s) (increase(%[4]s)) >= %[7]d) "+
			"> on (%[2]s) group_left () (%[8]g * (%[5]s) + %[9]g) "+
			"unless on (%[1]s) sum by (%[1]s) (increase(%[10]s offset 1h)) > 0",
		by, svcBy, errs(w), all(w), before, faultyMinRatio, faultyMinCalls, float64(faultyFactor), faultySlack, all("1h"))
	return check, before
}

func nonEmpty(xs ...string) []string {
	out := xs[:0:0]
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

func (a *App) faultyDeploys(ctx context.Context, prom *queries.PrometheusClient, callsMetric, env string, at time.Time) (FaultyDeploysResponse, error) {
	resp := FaultyDeploysResponse{Deploys: []FaultyDeploy{}, At: at.Unix()}
	if callsMetric == "" {
		return resp, nil
	}
	check, before := a.faultyQueries(callsMetric, env)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	found, err := prom.InstantQuery(ctx, check, at)
	if err != nil {
		return resp, err
	}
	if len(found) == 0 {
		return resp, nil
	}
	l := a.otelCfg.Labels
	key := func(m map[string]string) string {
		return m[l.ServiceName] + "\x00" + m[l.ServiceNamespace] + "\x00" + m[l.DeploymentEnv]
	}
	beforeBy := map[string]float64{}
	if rows, err := prom.InstantQuery(ctx, before, at); err == nil {
		for _, r := range rows {
			beforeBy[key(r.Metric)] = safeFloat(r.Value.Float())
		}
	}
	calls := map[string]float64{}
	callsQ := fmt.Sprintf("sum by (%s, %s, %s, %s) (increase(%s{%s}[%s]))", l.ServiceName, l.ServiceNamespace,
		l.DeploymentEnv, l.ServiceVersion, callsMetric,
		matchers(fmt.Sprintf(`%s="%s"`, l.SpanKind, a.otelCfg.SpanKinds.Server), envMatcher(l.DeploymentEnv, env)),
		promDuration(faultyWindow))
	if rows, err := prom.InstantQuery(ctx, callsQ, at); err == nil {
		for _, r := range rows {
			calls[key(r.Metric)+"\x00"+r.Metric[l.ServiceVersion]] = safeFloat(r.Value.Float())
		}
	}
	for _, r := range found {
		m := r.Metric
		resp.Deploys = append(resp.Deploys, FaultyDeploy{
			Service: m[l.ServiceName], Namespace: m[l.ServiceNamespace], Environment: m[l.DeploymentEnv],
			Version:    m[l.ServiceVersion],
			ErrorRate:  roundTo(safeFloat(r.Value.Float())*100, 2),
			BeforeRate: roundTo(beforeBy[key(m)]*100, 2),
			Requests:   roundTo(calls[key(m)+"\x00"+m[l.ServiceVersion]], 0),
		})
	}
	sort.Slice(resp.Deploys, func(i, j int) bool { return resp.Deploys[i].ErrorRate > resp.Deploys[j].ErrorRate })
	return resp, nil
}

func hasDeploy(changes []ChangeEvent) bool {
	for _, c := range changes {
		if c.Kind == changeKindDeploy && c.Scope == changeScopeService {
			return true
		}
	}
	return false
}

// markFaultyDeploy marks the service's deploy that rolled out its faulty version: the newest
// deploy of that version, else the newest deploy in the hour before at (the check only flags a
// version that started serving in that hour; span metrics and image tags can name versions
// differently). Changes are oldest first. Pure apart from editing changes.
func markFaultyDeploy(changes []ChangeEvent, found []FaultyDeploy, t changeTarget, at time.Time) {
	var f *FaultyDeploy
	for i := range found {
		if found[i].Service == t.service && (t.namespace == "" || found[i].Namespace == "" || found[i].Namespace == t.namespace) {
			f = &found[i]
			break
		}
	}
	if f == nil {
		return
	}
	pick := -1
	for i := len(changes) - 1; i >= 0; i-- {
		c := changes[i]
		if c.Kind != changeKindDeploy || c.Scope != changeScopeService {
			continue
		}
		if c.Version == f.Version {
			pick = i
			break
		}
		if pick < 0 && c.Time >= at.Add(-time.Hour).Unix() {
			pick = i
		}
	}
	if pick < 0 {
		return
	}
	c := &changes[pick]
	c.Faulty = f
	c.Severity = changeSeverityCritical
	c.Detail = strings.TrimSpace(c.Detail + fmt.Sprintf(" Faulty: version %s fails %.1f%% of its requests in the last 10 minutes (%.0f requests), against %.1f%% for the service before it.",
		f.Version, f.ErrorRate, f.Requests, f.BeforeRate))
}
