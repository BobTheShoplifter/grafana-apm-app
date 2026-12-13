package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// nais deploy sync (#64 Phase 2): polls the nais Console GraphQL API for
// successful deployments and mirrors them as Grafana deploy annotations
// (the #64 Phase 0 contract: tags nais-apm:deploy, service:, namespace:,
// env:, version:). This removes the per-team CI annotation step; the
// GitHub Action contract remains the escape hatch for non-nais producers.
//
// Idempotency: every synced annotation additionally carries
// deploy-id:<nais deployment id>; before writing, the poller checks for an
// existing annotation with that tag. HA replicas racing produce at most a
// duplicate marker (cosmetic) — annotations are not a correctness store here.

const (
	naisSyncInterval = 60 * time.Second
	naisSyncTimeout  = 30 * time.Second
	naisSyncPageSize = 50
	// naisSyncMaxPages bounds one pass: after a long outage it catches up on the newest
	// naisSyncMaxPages*naisSyncPageSize deploys.
	naisSyncMaxPages = 10
	// naisSyncMaxFailures is how many passes a deploy's annotation may fail in before the sync
	// gives it up (with a warning) and stops retrying it: one the annotations API always rejects
	// must not hold the watermark, and with it every later deploy, forever. Only a pass that
	// wrote another annotation counts, so an outage of the annotations API gives up nothing.
	naisSyncMaxFailures = 5
)

// Deploy-marker pruning (#128). [annotations.api] retention is org-wide and
// must stay at keep-all so the triage event log survives (triage.go), which
// leaves deploy markers — one per deploy of every service, synced forever — as
// the growth driver of the shared annotations table (ADR-0001). Prune them
// here instead: keep the recent window (dashboard overlays, release health)
// plus the newest marker per namespace/service/env, which is all regression
// detection (#123) needs. Triage annotations are never touched.
const (
	deployRetention    = 90 * 24 * time.Hour
	deployPruneEvery   = 24 * time.Hour
	deployPruneJitter  = time.Hour
	deployPruneRetry   = 15 * time.Minute
	deployPruneTimeout = 5 * time.Minute
	deployPruneLimit   = 1000
	// maxDeployPrunePages bounds one sweep to 20k markers; a larger backlog
	// drains over the following daily sweeps.
	maxDeployPrunePages = 20
)

type naisDeployment struct {
	ID              string
	CreatedAt       time.Time
	EnvironmentName string
	CommitSha       string
	TriggerURL      string
	TeamSlug        string
	Resources       []struct{ Kind, Name string }
}

// startNaisDeploySync launches the background poller when a nais API URL and
// token are configured. Disabled silently otherwise (the local/dev case). The
// poller runs until Dispose: every settings save replaces the instance, and a
// poller left behind would keep syncing with the old token.
func (a *App) startNaisDeploySync(naisToken string) {
	if a.settings.NaisAPIURL == "" || naisToken == "" {
		return
	}
	logger := log.DefaultLogger.With("component", "nais-deploy-sync")
	logger.Info("nais deploy sync enabled", "url", a.settings.NaisAPIURL)
	life, stop := context.WithCancel(context.Background())
	a.stopNaisSync = stop
	go func() {
		ticker := time.NewTicker(naisSyncInterval)
		defer ticker.Stop()
		// Stagger the first sweep: a fleet-wide restart would otherwise fire
		// every replica's sweep at the same tick.
		lastPrune := time.Now().Add(-deployPruneEvery + rand.N(deployPruneJitter))
		// state is what each pass hands the next: the watermark it pages back to, and the
		// deploys whose annotation keeps failing.
		var state naisSyncState
		for {
			select {
			case <-life.Done():
				return
			case <-ticker.C:
			}
			ctx, cancel := context.WithTimeout(life, naisSyncTimeout)
			next, err := a.syncNaisDeployments(ctx, naisToken, state)
			if err != nil {
				logger.Warn("Deploy sync failed", "error", err)
			}
			state = next
			cancel()

			if time.Since(lastPrune) < deployPruneEvery {
				continue
			}
			ctx, cancel = context.WithTimeout(life, deployPruneTimeout)
			deleted, failed, err := a.pruneDeployAnnotations(ctx)
			cancel()
			logger.Info("Deploy annotation prune sweep finished",
				"deleted", deleted, "failed", failed, "retention", deployRetention.String())
			if err != nil {
				logger.Warn("Deploy annotation prune failed", "error", err)
			}
			lastPrune = nextPruneAnchor(time.Now(), err)
		}
	}()
}

// naisDeploysQuery fetches recent deployments, newest first, one page after the cursor. The
// nais schema exposes deployments on Query with statuses; commitSha is the release identity
// (there is no image-tag field on Deployment).
const naisDeploysQuery = `query($first: Int!, $after: Cursor) {
  deployments(first: $first, after: $after) {
    pageInfo { hasNextPage endCursor }
    nodes {
      id createdAt environmentName commitSha triggerUrl teamSlug
      resources(first: 10) { nodes { kind name } }
      statuses(first: 1) { nodes { state } }
    }
  }
}`

// naisDeploysFirstPageQuery is the newest page alone, for an API that refuses the paged query.
const naisDeploysFirstPageQuery = `query($first: Int!) {
  deployments(first: $first) {
    nodes {
      id createdAt environmentName commitSha triggerUrl teamSlug
      resources(first: 10) { nodes { kind name } }
      statuses(first: 1) { nodes { state } }
    }
  }
}`

// naisDeployPage is one page of deployments: the successful ones, the oldest creation time of
// all of them, and where the next page starts.
type naisDeployPage struct {
	deployments []naisDeployment
	newest      time.Time
	oldest      time.Time
	next        string
}

// fetchNaisDeployments reads the page after cursor (the newest without one). An API that
// refuses the paged query (no cursor argument) is asked for its newest page alone.
func (a *App) fetchNaisDeployments(ctx context.Context, naisToken, cursor string) (naisDeployPage, error) {
	page, err := a.fetchNaisDeployPage(ctx, naisToken, naisDeploysQuery, cursor)
	var gqlErr naisGraphQLError
	if cursor == "" && errors.As(err, &gqlErr) {
		page, err = a.fetchNaisDeployPage(ctx, naisToken, naisDeploysFirstPageQuery, "")
		page.next = ""
	}
	return page, err
}

// naisGraphQLError is an error the nais API answered (as opposed to a transport failure).
type naisGraphQLError string

func (e naisGraphQLError) Error() string { return "nais API error: " + string(e) }

func (a *App) fetchNaisDeployPage(ctx context.Context, naisToken, query, cursor string) (naisDeployPage, error) {
	vars := map[string]any{"first": naisSyncPageSize}
	if cursor != "" {
		vars["after"] = cursor
	}
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return naisDeployPage{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.settings.NaisAPIURL, bytes.NewReader(body))
	if err != nil {
		return naisDeployPage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+naisToken)

	resp, err := a.healthClient.Do(req)
	if err != nil {
		return naisDeployPage{}, fmt.Errorf("querying nais API: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return naisDeployPage{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return naisDeployPage{}, fmt.Errorf("nais API returned %d: %s", resp.StatusCode, truncateStr(string(raw)))
	}

	var envelope struct {
		Data struct {
			Deployments struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []struct {
					ID              string    `json:"id"`
					CreatedAt       time.Time `json:"createdAt"`
					EnvironmentName string    `json:"environmentName"`
					CommitSha       string    `json:"commitSha"`
					TriggerURL      string    `json:"triggerUrl"`
					TeamSlug        string    `json:"teamSlug"`
					Resources       struct {
						Nodes []struct{ Kind, Name string } `json:"nodes"`
					} `json:"resources"`
					Statuses struct {
						Nodes []struct{ State string } `json:"nodes"`
					} `json:"statuses"`
				} `json:"nodes"`
			} `json:"deployments"`
		} `json:"data"`
		Errors []struct{ Message string } `json:"errors"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return naisDeployPage{}, fmt.Errorf("unmarshaling nais response: %w", err)
	}
	if len(envelope.Errors) > 0 {
		return naisDeployPage{}, naisGraphQLError(envelope.Errors[0].Message)
	}

	var page naisDeployPage
	if pi := envelope.Data.Deployments.PageInfo; pi.HasNextPage {
		page.next = pi.EndCursor
	}
	for _, n := range envelope.Data.Deployments.Nodes {
		if page.oldest.IsZero() || n.CreatedAt.Before(page.oldest) {
			page.oldest = n.CreatedAt
		}
		if n.CreatedAt.After(page.newest) {
			page.newest = n.CreatedAt
		}
		if len(n.Statuses.Nodes) == 0 || n.Statuses.Nodes[0].State != "SUCCESS" {
			continue
		}
		d := naisDeployment{
			ID:              n.ID,
			CreatedAt:       n.CreatedAt,
			EnvironmentName: n.EnvironmentName,
			CommitSha:       n.CommitSha,
			TriggerURL:      n.TriggerURL,
			TeamSlug:        n.TeamSlug,
		}
		for _, r := range n.Resources.Nodes {
			d.Resources = append(d.Resources, struct{ Kind, Name string }{r.Kind, r.Name})
		}
		page.deployments = append(page.deployments, d)
	}
	return page, nil
}

// naisSyncState is what one sync pass hands the next.
type naisSyncState struct {
	// through is the watermark: every deploy created before it is synced or given up, and the
	// next pass pages back to it.
	through time.Time
	// failures counts, per deploy still on the pages read, the passes its annotation failed in
	// (those that wrote another): at naisSyncMaxFailures the deploy is given up and skipped.
	failures map[string]int
}

// syncNaisDeployments mirrors the deploys since the previous pass: it pages back until it
// reaches prev.through (the watermark), so a burst of more than a page of deploys between two
// passes, or a pause, loses none (up to naisSyncMaxPages). The first pass (zero watermark)
// reads the newest page. The deploys are written oldest first, and the returned watermark
// moves up to the first one left unsynced (never back): a pass the timeout cuts short still
// makes progress, so a backlog drains over the following passes instead of being re-read whole
// every minute, and a deploy whose annotation keeps failing is given up after
// naisSyncMaxFailures passes. With nothing left unsynced it moves to the newest deploy read.
func (a *App) syncNaisDeployments(ctx context.Context, naisToken string, prev naisSyncState) (naisSyncState, error) {
	syncedThrough := prev.through
	var (
		deployments []naisDeployment
		newest      time.Time
		pageErr     error
	)
	cursor := ""
	for range naisSyncMaxPages {
		page, err := a.fetchNaisDeployments(ctx, naisToken, cursor)
		if err != nil {
			pageErr = err
			break
		}
		deployments = append(deployments, page.deployments...)
		if page.newest.After(newest) {
			newest = page.newest
		}
		if syncedThrough.IsZero() || page.next == "" || !page.oldest.After(syncedThrough) {
			break
		}
		cursor = page.next
	}
	if pageErr != nil && len(deployments) == 0 {
		return prev, pageErr
	}
	store := &annotationTriageStore{ // reuse the annotations HTTP plumbing
		grafanaURL: a.grafanaURL,
		token:      a.resolveServiceToken(ctx),
		httpClient: a.healthClient,
	}
	pass := a.writeDeployAnnotations(ctx, store, deployments, prev.failures)
	next := naisSyncState{through: syncedThrough, failures: pass.failures}
	switch {
	case pageErr != nil:
		// A page that failed leaves the deploys between it and the watermark unread: keep the
		// watermark so the next pass pages back over them. The ones written are skipped there by
		// their deploy-id.
		return next, fmt.Errorf("paging stopped early: %w", pageErr)
	case pass.unsynced != nil:
		// Every deploy read before the oldest one left unsynced is synced: move up to just
		// before it (never back), so the next pass pages back to it and goes on from there.
		if before := pass.unsynced.CreatedAt.Add(-time.Nanosecond); before.After(syncedThrough) {
			next.through = before
		}
		return next, fmt.Errorf("%d of %d deploy annotations not written", pass.failed, len(deployments))
	}
	// Running out of pages before reaching the watermark still moves it to the newest deploy:
	// every pass pages back from the newest, so a pass can never read past the cap, and
	// holding the watermark would only re-read the same pages each minute. The older deploys
	// are given up, as naisSyncMaxPages says.
	if newest.After(syncedThrough) {
		next.through = newest
	}
	return next, nil
}

// deployAnnotationPass is what writing one pass's deploys came to.
type deployAnnotationPass struct {
	// unsynced is the oldest deploy left unsynced: its annotation failed (and is not given
	// up), or the pass's deadline ran out before it. Nil when none.
	unsynced *naisDeployment
	// failed counts the deploys left unsynced.
	failed int
	// failures is the next pass's naisSyncState.failures.
	failures map[string]int
}

// deployOutcome is what became of one deploy in a pass.
type deployOutcome int

const (
	deploySynced    deployOutcome = iota // written, already there, or nothing to mark
	deployFailed                         // its annotation failed
	deployGivenUp                        // failed naisSyncMaxFailures passes: skipped
	deployUnreached                      // the pass's deadline ran out first
)

// writeDeployAnnotations writes the deploys' annotations oldest first, so a pass the deadline
// cuts short has synced the oldest ones and the watermark can move past them. It skips the
// deploys given up (failures, the previous pass's naisSyncState.failures). A failure counts
// against its deploy only when the pass wrote another annotation: an outage of the annotations
// API fails every deploy, and must not get them given up. A failure the pass's deadline caused
// is not counted either.
func (a *App) writeDeployAnnotations(ctx context.Context, store *annotationTriageStore, deployments []naisDeployment, failures map[string]int) deployAnnotationPass {
	ordered := slices.Clone(deployments)
	slices.SortStableFunc(ordered, func(x, y naisDeployment) int {
		if c := x.CreatedAt.Compare(y.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(x.ID, y.ID)
	})
	outcomes := make([]deployOutcome, len(ordered))
	errs := make([]error, len(ordered))
	wroteAny := false
	for i, d := range ordered {
		switch {
		case failures[d.ID] >= naisSyncMaxFailures:
			outcomes[i] = deployGivenUp
			continue
		case ctx.Err() != nil:
			outcomes[i] = deployUnreached
			continue
		}
		wrote, err := a.syncOneDeployment(ctx, store, d)
		switch {
		case err != nil && ctx.Err() != nil:
			outcomes[i] = deployUnreached // the deadline, not this deploy: retried uncounted
		case err != nil:
			outcomes[i], errs[i] = deployFailed, err
			log.DefaultLogger.Warn("Deploy annotation sync failed", "deploy", d.ID, "error", err)
		case wrote:
			wroteAny = true
		}
	}

	pass := deployAnnotationPass{failures: map[string]int{}}
	for i, d := range ordered {
		n := failures[d.ID]
		switch outcomes[i] {
		case deploySynced:
			continue
		case deployGivenUp:
			pass.failures[d.ID] = n // stays skipped while the pages read hold it
			continue
		case deployFailed:
			if wroteAny {
				n++
			}
			if n >= naisSyncMaxFailures {
				log.DefaultLogger.Warn("Giving up on a deploy annotation that keeps failing",
					"deploy", d.ID, "passes", n, "error", errs[i])
				pass.failures[d.ID] = n
				continue
			}
		}
		if n > 0 {
			pass.failures[d.ID] = n
		}
		pass.failed++
		if pass.unsynced == nil {
			pass.unsynced = &ordered[i]
		}
	}
	return pass
}

// syncOneDeployment writes the deploy's annotation unless it is there already (wrote says
// whether it wrote one).
func (a *App) syncOneDeployment(ctx context.Context, store *annotationTriageStore, d naisDeployment) (wrote bool, err error) {
	// Application/Job resources carry the service name.
	service := ""
	for _, r := range d.Resources {
		if r.Kind == "Application" || r.Kind == "Job" || r.Kind == "Naisjob" {
			service = r.Name
			break
		}
	}
	if service == "" || d.CommitSha == "" {
		return false, nil // nothing to mark
	}

	// Idempotency probe by deploy-id tag.
	q := url.Values{}
	q.Add("tags", "deploy-id:"+d.ID)
	q.Set("limit", "1")
	q.Set("from", "1")
	q.Set("to", strconv.FormatInt(time.Now().UnixMilli(), 10))
	resp, err := store.do(ctx, http.MethodGet, "/api/annotations?"+q.Encode(), nil)
	if err != nil {
		return false, err
	}
	existing, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if err == nil && resp.StatusCode == http.StatusOK {
		var found []json.RawMessage
		if json.Unmarshal(existing, &found) == nil && len(found) > 0 {
			return false, nil // already synced
		}
	}

	text := fmt.Sprintf("Deployed %s %.7s", service, d.CommitSha)
	if d.TriggerURL != "" {
		text += " — " + d.TriggerURL
	}
	payload, err := json.Marshal(map[string]any{
		"time": d.CreatedAt.UnixMilli(),
		"text": text,
		"tags": []string{
			"nais-apm:deploy",
			"service:" + service,
			"namespace:" + d.TeamSlug,
			"env:" + d.EnvironmentName,
			"version:" + d.CommitSha,
			"deploy-id:" + d.ID,
		},
	})
	if err != nil {
		return false, err
	}
	wresp, err := store.do(ctx, http.MethodPost, "/api/annotations", bytes.NewReader(payload))
	if err != nil {
		return false, err
	}
	defer wresp.Body.Close() //nolint:errcheck
	if wresp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(wresp.Body, 256))
		return false, fmt.Errorf("annotations API returned %d: %s", wresp.StatusCode, string(raw))
	}
	return true, nil
}

// deployPruneKey is the identity a deploy marker is retained for: the service
// in its team's namespace, per environment. The namespace is part of the key
// because two teams may ship an app of the same name into the same
// environment — collapsing those would delete one team's only anchor.
// A marker missing either tag has no identity to anchor and is not prunable
// (ok=false); the "\x00" separator cannot appear in a Grafana tag, so no two
// distinct triples can produce the same key.
func deployPruneKey(tags []string) (string, bool) {
	service, namespace, env := "", "", ""
	for _, t := range tags {
		switch {
		case strings.HasPrefix(t, "service:"):
			service = strings.TrimPrefix(t, "service:")
		case strings.HasPrefix(t, "namespace:"):
			namespace = strings.TrimPrefix(t, "namespace:")
		case strings.HasPrefix(t, "env:"):
			env = strings.TrimPrefix(t, "env:")
		}
	}
	if service == "" || namespace == "" {
		return "", false
	}
	return namespace + "\x00" + service + "\x00" + env, true
}

// prunableDeploys walks one page of deploy markers newest-first and returns
// the IDs safe to delete: older than cutoffMs and not the newest marker for
// their namespace/service/env. keep carries the keys already anchored by a
// newer marker across pages, so callers must pass the same map every page.
//
// Anything that is not a deploy marker — or that also carries the triage tag,
// or that has no anchorable identity — is skipped: this is a delete path, and
// the triage event log is not ours.
//
// The page is re-sorted by (time desc, id asc) first. Grafana orders by epoch
// alone, so same-millisecond markers — which the HA sync writes by design when
// replicas race — come back in an arbitrary order; without the id tiebreak two
// replicas can anchor on different twins and delete each other's.
func prunableDeploys(anns []grafanaAnnotation, cutoffMs int64, keep map[string]bool) []int64 {
	ordered := slices.Clone(anns)
	slices.SortStableFunc(ordered, func(a, b grafanaAnnotation) int {
		if a.Time != b.Time {
			return cmp.Compare(b.Time, a.Time)
		}
		return cmp.Compare(a.ID, b.ID)
	})

	var ids []int64
	for _, ann := range ordered {
		if !hasTag(ann.Tags, deployAnnotationTag) || hasTag(ann.Tags, triageTag) || ann.ID == 0 {
			continue
		}
		key, ok := deployPruneKey(ann.Tags)
		if !ok {
			continue
		}
		anchored := keep[key]
		keep[key] = true
		if ann.Time >= cutoffMs || !anchored {
			continue // inside the retention window, or the newest for its key
		}
		ids = append(ids, ann.ID)
	}
	return ids
}

// nextPruneAnchor is the lastPrune timestamp to carry forward after a sweep:
// success schedules the next one a full interval out, failure backs off to
// deployPruneRetry rather than retrying the org-wide tag query every tick —
// a Grafana outage, a 403, or a deadline on a large install would otherwise
// hammer it once a minute forever.
func nextPruneAnchor(now time.Time, err error) time.Time {
	if err != nil {
		return now.Add(-deployPruneEvery + deployPruneRetry)
	}
	return now
}

// pruneDeployAnnotations sweeps the org's deploy markers newest-first and
// deletes the ones outside the retention window that are not the newest for
// their namespace/service/env. Returns the number deleted and the number of
// deletes that failed (those are retried by the next sweep).
func (a *App) pruneDeployAnnotations(ctx context.Context) (int, int, error) {
	store := a.triageStore(ctx) // same annotations HTTP plumbing
	now := time.Now()
	cutoff := now.Add(-deployRetention).UnixMilli()
	to := now.UnixMilli()
	keep := make(map[string]bool)
	deleted, failed := 0, 0

	for page := 0; page < maxDeployPrunePages; page++ {
		q := url.Values{}
		q.Add("tags", deployAnnotationTag)
		q.Set("limit", strconv.Itoa(deployPruneLimit))
		// from must be > 0: Grafana's store applies the time window only when
		// both bounds are positive (`if query.From > 0 && query.To > 0`), so
		// from=0 would drop `to` as well and every page would return the same
		// newest rows — the sweep would never reach the old tail.
		q.Set("from", "1")
		q.Set("to", strconv.FormatInt(to, 10))

		resp, err := store.do(ctx, http.MethodGet, "/api/annotations?"+q.Encode(), nil)
		if err != nil {
			return deleted, failed, fmt.Errorf("listing deploy annotations: %w", err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		_ = resp.Body.Close()
		if err != nil {
			return deleted, failed, fmt.Errorf("reading deploy annotations: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			return deleted, failed, fmt.Errorf("annotations API returned %d: %s", resp.StatusCode, truncateStr(string(raw)))
		}
		var anns []grafanaAnnotation
		if err := json.Unmarshal(raw, &anns); err != nil {
			return deleted, failed, fmt.Errorf("unmarshaling deploy annotations: %w", err)
		}

		for _, id := range prunableDeploys(anns, cutoff, keep) {
			// One failed delete must not abandon the sweep: the rest of the
			// backlog is still prunable and the next sweep retries this one.
			// Only the first failure is logged — a broken token would other-
			// wise produce a warning per marker — and the caller logs the
			// count.
			if err := store.deleteAnnotation(ctx, id); err != nil {
				failed++
				if failed == 1 {
					log.DefaultLogger.Warn("Deploy annotation delete failed", "id", id, "error", err)
				}
				continue
			}
			deleted++
		}

		if len(anns) < deployPruneLimit {
			return deleted, failed, nil
		}
		// Full page: step the window strictly below the oldest marker seen
		// (results are newest-first). Strict, so a marker kept as the newest
		// for its key is never re-offered on the next page — the cost is
		// skipping markers sharing that exact millisecond, which only ever
		// keeps one marker too many.
		oldest := anns[len(anns)-1].Time
		if oldest <= 1 || oldest > to {
			return deleted, failed, nil
		}
		to = oldest - 1
	}
	return deleted, failed, nil
}

func (s *annotationTriageStore) deleteAnnotation(ctx context.Context, id int64) error {
	resp, err := s.do(ctx, http.MethodDelete, "/api/annotations/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		return fmt.Errorf("deleting annotation %d: %w", id, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	// Already gone (another replica pruned it) is success.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("annotations API returned %d deleting %d: %s", resp.StatusCode, id, string(raw))
	}
	return nil
}
