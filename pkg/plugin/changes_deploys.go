package plugin

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// Deploys: when a service's version changed. The primary source is the traces: the moment a
// version (resource attribute service.version) first serves requests, from one TraceQL metrics
// query by version. A service whose spans carry no version falls back to its workload's
// ReplicaSets (kube-state-metrics, ReplicaSets named <service>-<pod-template-hash>): a new
// ReplicaSet is a rollout, though without a version name.

// DeployEvent is one deploy of a service.
type DeployEvent struct {
	// Version is the version that started serving; empty for a ReplicaSet rollout.
	Version string `json:"version,omitempty"`
	// Previous is the version that served most requests just before.
	Previous string `json:"previous,omitempty"`
	// At is when the version first served a request (unix ms), to the query's step.
	At int64 `json:"at"`
	// Source is "version" (traces) or "replicaset" (kube-state-metrics).
	Source string `json:"source"`
}

// versionPresence is one version's requests over a range, from a by-version range query.
type versionPresence struct {
	Version  string
	FirstMs  int64
	LastMs   int64
	Requests float64
	// Points are the non-empty buckets, oldest first.
	Points []tmPoint
}

const (
	kubeReplicaSetCreated = "kube_replicaset_created"
	// tracesReach is how far back TraceQL metrics can look.
	tracesReach = 7 * 24 * time.Hour
)

// changeStep picks a bucket width giving at most about n buckets over d, in whole minutes.
func changeStep(d time.Duration, n int) time.Duration {
	if n <= 0 {
		n = 1
	}
	step := d / time.Duration(n)
	if step < time.Minute {
		return time.Minute
	}
	return ((step + time.Minute - 1) / time.Minute) * time.Minute
}

// versionTimelineQuery counts the requests a service answers by version.
func versionTimelineQuery(sel endpointSelectors) string {
	return "{" + sel.ep + "} | count_over_time() by (resource.service.version)"
}

// versionTimeline runs the by-version query over [from, to] in buckets of step.
func versionTimeline(ctx context.Context, api *tempoAPI, sel endpointSelectors, from, to time.Time, step time.Duration) ([]versionPresence, error) {
	series, err := api.metricsRange(ctx, versionTimelineQuery(sel), from, to, step)
	if err != nil {
		return nil, err
	}
	return versionPresences(series), nil
}

// versionPresences reads a by-version range result. A missing version reads "". Pure.
func versionPresences(series []tmSeries) []versionPresence {
	by := map[string]*versionPresence{}
	for _, s := range series {
		v := s.Labels["resource.service.version"]
		p, ok := by[v]
		if !ok {
			p = &versionPresence{Version: v}
			by[v] = p
		}
		for _, pt := range s.Points {
			val := finite(pt.Value)
			if val <= 0 {
				continue
			}
			if p.Requests == 0 || pt.TimeMs < p.FirstMs {
				p.FirstMs = pt.TimeMs
			}
			if pt.TimeMs > p.LastMs {
				p.LastMs = pt.TimeMs
			}
			p.Requests += val
			p.Points = append(p.Points, tmPoint{TimeMs: pt.TimeMs, Value: val})
		}
	}
	out := make([]versionPresence, 0, len(by))
	for _, p := range by {
		if p.Requests <= 0 {
			continue
		}
		sort.Slice(p.Points, func(i, j int) bool { return p.Points[i].TimeMs < p.Points[j].TimeMs })
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].FirstMs != out[j].FirstMs {
			return out[i].FirstMs < out[j].FirstMs
		}
		return out[i].Version < out[j].Version
	})
	return out
}

// tracesCoverageStart is the first bucket with any request: where the traces begin. 0 when
// there are none.
func tracesCoverageStart(ps []versionPresence) int64 {
	var first int64
	for _, p := range ps {
		if first == 0 || p.FirstMs < first {
			first = p.FirstMs
		}
	}
	return first
}

// hasVersions reports whether any request carried a version.
func hasVersions(ps []versionPresence) bool {
	for _, p := range ps {
		if p.Version != "" {
			return true
		}
	}
	return false
}

// requestsBetween sums a version's requests in buckets stamped in [from, to).
func (p versionPresence) requestsBetween(from, to int64) float64 {
	var n float64
	for _, pt := range p.Points {
		if pt.TimeMs >= from && pt.TimeMs < to {
			n += pt.Value
		}
	}
	return n
}

// busiestBetween is the version with the most requests in [from, to), other than skip.
func busiestBetween(ps []versionPresence, from, to int64, skip string) string {
	best, bestN := "", 0.0
	for _, p := range ps {
		if p.Version == skip || p.Version == "" {
			continue
		}
		if n := p.requestsBetween(from, to); n > bestN {
			best, bestN = p.Version, n
		}
	}
	return best
}

// deploysFromPresences lists the versions that started serving inside the range, oldest
// first. A version already serving in the first buckets with data was running before the
// traces begin, so its start is unknown and it is not a deploy. Pure.
func deploysFromPresences(ps []versionPresence, step time.Duration) []DeployEvent {
	coverage := tracesCoverageStart(ps)
	stepMs := step.Milliseconds()
	var out []DeployEvent
	for _, p := range ps {
		if p.Version == "" || p.FirstMs <= coverage+stepMs {
			continue
		}
		out = append(out, DeployEvent{
			Version:  p.Version,
			Previous: busiestBetween(ps, p.FirstMs-2*stepMs, p.FirstMs, p.Version),
			At:       p.FirstMs,
			Source:   "version",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}

// refineDeployTime finds the minute a version first served, near a coarse bucket stamp. It
// returns at unchanged when the query fails or finds nothing.
func refineDeployTime(ctx context.Context, api *tempoAPI, sel endpointSelectors, version string, at time.Time, step time.Duration) time.Time {
	t, _ := findDeployMinute(ctx, api, sel, version, at, step)
	return t
}

// findDeployMinute is refineDeployTime, also saying whether the traces answered with the
// version's first minute (found) or at is returned because they did not (or step needs no
// refining).
func findDeployMinute(ctx context.Context, api *tempoAPI, sel endpointSelectors, version string, at time.Time, step time.Duration) (time.Time, bool) {
	if step <= time.Minute {
		return at, false
	}
	q := "{" + sel.ep + " && resource.service.version=" + traceQLQuote(version) + "} | count_over_time()"
	series, err := api.metricsRange(ctx, q, at.Add(-step), at.Add(step), time.Minute)
	if err != nil {
		return at, false
	}
	var first int64
	for _, s := range series {
		for _, pt := range s.Points {
			if finite(pt.Value) > 0 && (first == 0 || pt.TimeMs < first) {
				first = pt.TimeMs
			}
		}
	}
	if first == 0 {
		return at, false
	}
	return time.UnixMilli(first), true
}

// promRegexLiteral escapes s for a regex inside a PromQL double-quoted string.
func promRegexLiteral(s string) string {
	return strings.ReplaceAll(regexp.QuoteMeta(s), `\`, `\\`)
}

// replicaSetDeploysQuery lists the creation time of the service's ReplicaSets created after
// since. ReplicaSets of a Deployment or Rollout are named <workload>-<pod-template-hash>.
func (a *App) replicaSetDeploysQuery(namespace, service string, since time.Time) string {
	return fmt.Sprintf(`max by (replicaset) (%s{%s="%s", replicaset=~"%s-[a-z0-9]{5,10}"}) > %d`,
		kubeReplicaSetCreated, a.otelCfg.Runtime.Labels.Namespace, namespace, promRegexLiteral(service), since.Unix())
}

// replicaSetDeploys lists the rollouts of the service's workload in [from, to], oldest first.
// It needs the namespace: ReplicaSet names are only unique within one.
func (a *App) replicaSetDeploys(ctx context.Context, prom *queries.PrometheusClient, namespace, service string, from, to time.Time) ([]DeployEvent, error) {
	if prom == nil || namespace == "" {
		return nil, nil
	}
	res, err := prom.InstantQuery(ctx, a.replicaSetDeploysQuery(namespace, service, from), to)
	if err != nil {
		return nil, err
	}
	return replicaSetEvents(res, from, to), nil
}

// replicaSetEvents turns ReplicaSet creation times into rollouts in [from, to]. Pure.
func replicaSetEvents(res []queries.PromResult, from, to time.Time) []DeployEvent {
	var out []DeployEvent
	for _, r := range res {
		created := r.Value.Float()
		if !isValidMetricValue(created) || created <= 0 {
			continue
		}
		at := time.Unix(int64(created), 0)
		if at.Before(from) || at.After(to) {
			continue
		}
		out = append(out, DeployEvent{At: at.UnixMilli(), Source: "replicaset"})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}
