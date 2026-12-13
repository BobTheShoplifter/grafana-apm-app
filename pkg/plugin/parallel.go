package plugin

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// QueryJob defines a named Prometheus instant query to run in parallel.
type QueryJob struct {
	Name  string
	Query string
}

// runInstantQueries executes multiple Prometheus instant queries in parallel
// and returns a map of query name → results. Failed queries are logged and
// omitted from the result map: a caller that must tell "no series" from "no
// answer" uses runInstantQueriesChecked.
func (a *App) runInstantQueries(ctx context.Context, at time.Time, jobs []QueryJob, logger log.Logger) map[string][]queries.PromResult {
	resultMap, _ := a.runInstantQueriesChecked(ctx, at, jobs, logger)
	return resultMap
}

// runInstantQueriesChecked is runInstantQueries that also names the jobs that failed (sorted).
func (a *App) runInstantQueriesChecked(ctx context.Context, at time.Time, jobs []QueryJob, logger log.Logger) (map[string][]queries.PromResult, []string) {
	type queryResult struct {
		name    string
		results []queries.PromResult
		err     error
	}

	var wg sync.WaitGroup
	ch := make(chan queryResult, len(jobs))

	for _, job := range jobs {
		wg.Add(1)
		go func(n, query string) {
			defer wg.Done()
			results, err := a.prom(ctx).InstantQuery(ctx, query, at)
			ch <- queryResult{name: n, results: results, err: err}
		}(job.Name, job.Query)
	}

	go func() {
		wg.Wait()
		close(ch)
	}()

	resultMap := make(map[string][]queries.PromResult)
	var failed []string
	for qr := range ch {
		if qr.err != nil {
			logger.Warn("Query failed", "query", qr.name, "error", qr.err)
			failed = append(failed, qr.name)
			continue
		}
		resultMap[qr.name] = qr.results
	}
	sort.Strings(failed)
	return resultMap, failed
}
