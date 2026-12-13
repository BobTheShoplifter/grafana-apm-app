package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/prometheus/client_golang/prometheus"
)

// The resolved error groups as a metric, so alert rules can tell a resolved group that is thrown
// again from one that never stopped:
//
//	apm_error_group_resolved{namespace, service, fingerprint} = when it was resolved (unix seconds)
//
// Grafana serves a backend plugin's metrics at /metrics/plugins/<plugin id>; a scrape of that path
// brings the series to the metrics store, where a rule joins them with the services' exception
// counters by fingerprint (a NestJS app's nestjs_exceptions_total, or any counter labelled
// the same way). Read from the triage event log on scrape, kept for a minute, so the store is
// asked at most once a minute per Grafana replica.
//
// The namespace and service labels are the service's, and a Kubernetes scrape of Grafana gives
// the target labels of the same names (a ServiceMonitor adds namespace, service and pod). The
// path must be scraped with honor_labels (honorLabels: true on the ServiceMonitor endpoint);
// otherwise the store renames these to exported_namespace and exported_service and a rule
// joining on namespace joins on Grafana's. The names are kept: alert rules already read them.

const (
	triageMetricsKeep    = time.Minute
	triageMetricsTimeout = 20 * time.Second
)

var resolvedGroupDesc = prometheus.NewDesc(
	"apm_error_group_resolved",
	"Error groups resolved in the APM app, valued with when they were resolved (unix seconds).",
	[]string{"namespace", "service", "fingerprint"}, nil,
)

// resolvedGroup is one resolved fingerprint of a service.
type resolvedGroup struct {
	namespace, service, fingerprint string
	at                              int64 // unix ms
}

// triageCollector exports the resolved groups of the newest App instance.
type triageCollector struct {
	mu      sync.Mutex
	app     *App
	groups  []resolvedGroup
	fetched time.Time
}

var resolvedGroupsCollector = &triageCollector{}

func init() {
	prometheus.MustRegister(resolvedGroupsCollector)
}

// use points the collector at an App instance (the newest settings win).
func (c *triageCollector) use(a *App) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.app = a
	c.fetched = time.Time{}
}

func (c *triageCollector) Describe(ch chan<- *prometheus.Desc) { ch <- resolvedGroupDesc }

func (c *triageCollector) Collect(ch chan<- prometheus.Metric) {
	for _, g := range c.current() {
		ch <- prometheus.MustNewConstMetric(resolvedGroupDesc, prometheus.GaugeValue, float64(g.at)/1000,
			g.namespace, g.service, g.fingerprint)
	}
}

// current returns the resolved groups, read again when the kept copy is older than a minute. A
// failed read keeps the previous answer.
func (c *triageCollector) current() []resolvedGroup {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.app == nil || time.Since(c.fetched) < triageMetricsKeep {
		return c.groups
	}
	c.fetched = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), triageMetricsTimeout)
	defer cancel()
	anns, err := c.app.fetchAllTriageEvents(ctx)
	if err != nil {
		log.DefaultLogger.Warn("Reading resolved error groups for the metrics endpoint failed", "error", err)
		return c.groups
	}
	c.groups = foldResolvedGroups(anns)
	return c.groups
}

// fetchAllTriageEvents reads every service's triage events, newest first, by the common tag.
func (a *App) fetchAllTriageEvents(ctx context.Context) ([]grafanaAnnotation, error) {
	s := a.triageStore(ctx)
	var out []grafanaAnnotation
	to := time.Now().UnixMilli()
	for page := 0; page < maxTriagePages; page++ {
		q := url.Values{"tags": {triageTag}, "limit": {strconv.Itoa(maxTriageEvents)}, "from": {"0"},
			"to": {strconv.FormatInt(to, 10)}}
		resp, err := s.do(ctx, http.MethodGet, "/api/annotations?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("annotations API returned %d: %s", resp.StatusCode, truncateStr(string(raw)))
		}
		var anns []grafanaAnnotation
		if err := json.Unmarshal(raw, &anns); err != nil {
			return nil, err
		}
		out = append(out, anns...)
		if len(anns) < maxTriageEvents || anns[len(anns)-1].Time >= to {
			return out, nil
		}
		to = anns[len(anns)-1].Time
	}
	return out, nil
}

// foldResolvedGroups keeps the groups whose newest status event is a resolve. Events arrive
// newest first. Pure.
func foldResolvedGroups(anns []grafanaAnnotation) []resolvedGroup {
	type key struct{ app, fp string }
	seen := map[key]bool{}
	var out []resolvedGroup
	for _, ann := range anns {
		if !hasTag(ann.Tags, triageTag) {
			continue
		}
		fp, ev, ok := parseTriageEvent(ann)
		if !ok || (ev.Action != "resolve" && ev.Action != "ignore" && ev.Action != "unresolve") {
			continue
		}
		app := ""
		for _, t := range ann.Tags {
			if strings.HasPrefix(t, "app:") {
				app = strings.TrimPrefix(t, "app:")
			}
		}
		k := key{app, fp}
		if app == "" || seen[k] {
			continue
		}
		seen[k] = true
		if ev.Action != "resolve" {
			continue
		}
		ns, svc, _ := strings.Cut(app, "/")
		out = append(out, resolvedGroup{namespace: ns, service: svc, fingerprint: fp, at: ev.TimeMs})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].namespace != out[j].namespace {
			return out[i].namespace < out[j].namespace
		}
		if out[i].service != out[j].service {
			return out[i].service < out[j].service
		}
		return out[i].fingerprint < out[j].fingerprint
	})
	return out
}
