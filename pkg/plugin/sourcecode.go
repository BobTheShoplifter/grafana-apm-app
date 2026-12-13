package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The code a deployed version ran: the repository and the exact commit, so stack frames and
// profile functions can open the file and line in the source at that commit (like an APM
// tool's source code integration). The frontend maps a frame's path to a path in the
// repository and builds the link; this file answers "which repository, which commit".
//
// Where the commit comes from, most explicit first:
//   - the OpenTelemetry vcs.* resource attributes on the version's spans
//     (vcs.ref.head.revision, vcs.repository.url.full);
//   - Pyroscope's source-code labels on the version's profiles (service_git_ref,
//     service_repository, service_root_path);
//   - service.version itself, when it is a full commit sha.
//
// The repository is the data's when it names one, else the plugin setting. Without a commit
// there is no link: a branch or an image digest is not the code that ran, and a missing link
// beats a wrong one. A version's commit never changes, so what the data says is kept for a
// day. An answer of "nothing" is kept for a quarter of an hour (in case the data was late) for
// the part of the window that was searched only: the window's last day, where an older
// version may not have run.

const (
	maxCodeVersions   = 10
	codeLookupWindow  = 24 * time.Hour // Pyroscope's longest label query
	codeLookupTimeout = 20 * time.Second

	pyroRepositoryLabel = "service_repository"
	pyroGitRefLabel     = "service_git_ref"
	pyroRootPathLabel   = "service_root_path"
)

// codeMissTTL is how long an answer of "nothing" is kept.
const codeMissTTL = 15 * time.Minute

var (
	codeFactsCache  = newTTLCache(24 * time.Hour)
	codeFactsMisses = newTTLCache(codeMissTTL)
)

// CodeVersion is where one version's code is. Commit and Repository are both set, or neither.
type CodeVersion struct {
	Version    string `json:"version"`
	Repository string `json:"repository,omitempty"`
	Commit     string `json:"commit,omitempty"`
	// RootPath is the service's directory in the repository, when its paths start below it.
	RootPath string `json:"rootPath,omitempty"`
	// Provider is "github" or "gitlab": how a link into the repository is spelled.
	Provider string `json:"provider,omitempty"`
	// Source names where the commit came from: "vcs" (span resource attributes), "profiles"
	// (Pyroscope labels) or "version" (service.version is the commit).
	Source string `json:"source,omitempty"`
	// Missing says why there is no link, for people.
	Missing string `json:"missing,omitempty"`
}

// SourceCodeResponse is the /code payload.
type SourceCodeResponse struct {
	Versions []CodeVersion `json:"versions"`
	// incomplete: the telemetry did not answer for some version, so the answer is not kept.
	incomplete bool
}

func (r SourceCodeResponse) uncacheable() bool { return r.incomplete }

// codeFacts is what the telemetry says about one version's code: each field is the single
// value found, "" when there was none (or several, which names nothing).
type codeFacts struct {
	VCSRepository     string `json:"vcsRepository,omitempty"`
	VCSRevision       string `json:"vcsRevision,omitempty"`
	ProfileRepository string `json:"profileRepository,omitempty"`
	ProfileRef        string `json:"profileRef,omitempty"`
	ProfileRoot       string `json:"profileRoot,omitempty"`
}

func (f codeFacts) empty() bool { return f == codeFacts{} }

var (
	// A commit the data names as one: an abbreviated or full sha (SHA-1 or SHA-256 repositories).
	reExplicitCommit = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	// A version that is a commit: a full SHA-1 sha, bare or as docker/metadata-action's sha-<sha>.
	// Anything shorter may be an image digest's prefix, which looks the same.
	reVersionCommit = regexp.MustCompile(`^(?:sha-)?([0-9a-f]{40})$`)
	reImageDigest   = regexp.MustCompile(`^(?:sha256:[0-9a-f]{64}|sha-[0-9a-f]{6,39}|[0-9a-f]{64})$`)
	reRepoSegment   = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
)

// explicitCommit is a commit the data names, lowercased, or "" when it is not one (a branch
// or tag name is not a commit).
func explicitCommit(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if reExplicitCommit.MatchString(s) {
		return s
	}
	return ""
}

// versionCommit is the commit a service.version names, or "".
func versionCommit(version string) string {
	if m := reVersionCommit.FindStringSubmatch(strings.ToLower(strings.TrimSpace(version))); m != nil {
		return m[1]
	}
	return ""
}

// normalizeRepoURL turns the ways a repository is written (https or http URL, scp-like
// git@host:org/repo.git, ssh://, a bare host/org/repo) into scheme://host/org/repo, or ""
// when it is none of them.
func normalizeRepoURL(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "git+")
	switch {
	case s == "":
		return ""
	case strings.HasPrefix(s, "git@") && !strings.Contains(s, "://"):
		host, path, ok := strings.Cut(strings.TrimPrefix(s, "git@"), ":")
		if !ok {
			return ""
		}
		s = "https://" + host + "/" + path
	case strings.HasPrefix(s, "ssh://"):
		s = "https://" + strings.TrimPrefix(s, "ssh://")
	case !strings.Contains(s, "://"):
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || !strings.Contains(host, ".") {
		return ""
	}
	if p := u.Port(); p != "" && p != "22" {
		host += ":" + p
	}
	path := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	segs := strings.Split(path, "/")
	if len(segs) < 2 {
		return ""
	}
	for _, seg := range segs {
		if seg == "." || seg == ".." || !reRepoSegment.MatchString(seg) {
			return ""
		}
	}
	return u.Scheme + "://" + host + "/" + strings.Join(segs, "/")
}

// repoProvider is how links into the repository are spelled: GitHub's or GitLab's, judged
// by the host (github.com, gitlab.com and hosts named after them).
func repoProvider(repo string) string {
	u, err := url.Parse(repo)
	if err != nil {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	switch {
	case strings.Contains(h, "github"):
		return "github"
	case strings.Contains(h, "gitlab"):
		return "gitlab"
	}
	return ""
}

// cleanRootPath keeps a repository-relative directory, or "" for anything that is not one.
func cleanRootPath(p string) string {
	p = strings.Trim(strings.TrimSpace(strings.ReplaceAll(p, `\`, "/")), "/")
	if p == "" || p == "." {
		return ""
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || !reRepoSegment.MatchString(seg) {
			return ""
		}
	}
	return p
}

// settingsRepository is the repository the plugin settings give the service.
func settingsRepository(s queries.SourceCodeSettings, namespace, service string) (repo, root string) {
	for _, key := range []string{namespace + "/" + service, service} {
		if r, ok := s.Repositories[key]; ok && strings.TrimSpace(r.URL) != "" {
			return normalizeRepoURL(expandRepoTemplate(r.URL, namespace, service)), cleanRootPath(r.Path)
		}
	}
	if s.RepositoryTemplate != "" {
		return normalizeRepoURL(expandRepoTemplate(s.RepositoryTemplate, namespace, service)), ""
	}
	return "", ""
}

func expandRepoTemplate(t, namespace, service string) string {
	return strings.NewReplacer("{service}", service, "{namespace}", namespace).Replace(t)
}

// resolveCodeVersion decides one version's repository and commit from what the data says
// and the settings. Pure, for tests.
func resolveCodeVersion(version, namespace, service string, f codeFacts, s queries.SourceCodeSettings) CodeVersion {
	cv := CodeVersion{Version: version}
	setRepo, setRoot := settingsRepository(s, namespace, service)
	firstRepo := func(raws ...string) string {
		for _, r := range raws {
			if n := normalizeRepoURL(r); n != "" {
				return n
			}
		}
		return setRepo
	}
	switch {
	case explicitCommit(f.VCSRevision) != "":
		cv.Commit, cv.Source = explicitCommit(f.VCSRevision), "vcs"
		cv.Repository = firstRepo(f.VCSRepository, f.ProfileRepository)
	case explicitCommit(f.ProfileRef) != "":
		cv.Commit, cv.Source = explicitCommit(f.ProfileRef), "profiles"
		cv.Repository = firstRepo(f.ProfileRepository, f.VCSRepository)
	case versionCommit(version) != "":
		cv.Commit, cv.Source = versionCommit(version), "version"
		cv.Repository = firstRepo(f.VCSRepository, f.ProfileRepository)
	}
	cv.RootPath = cleanRootPath(f.ProfileRoot)
	if cv.RootPath == "" && cv.Repository == setRepo {
		cv.RootPath = setRoot
	}
	switch {
	case cv.Commit == "":
		cv.Missing = missingCommitReason(version)
	case cv.Repository == "":
		cv.Missing = "The telemetry names no repository: send vcs.repository.url.full, or set the service's repository in the plugin settings."
	default:
		cv.Provider = repoProvider(cv.Repository)
		if cv.Provider == "" {
			cv.Missing = "Links are built for GitHub and GitLab repositories only."
		}
	}
	if cv.Missing != "" {
		return CodeVersion{Version: version, Missing: cv.Missing}
	}
	return cv
}

func missingCommitReason(version string) string {
	v := strings.ToLower(strings.TrimSpace(version))
	switch {
	case v == "":
		return "The spans carry no service.version."
	case reImageDigest.MatchString(v):
		return "service.version is an image digest, not a commit: set it to the git commit sha, or send vcs.ref.head.revision."
	}
	return "service.version is not a commit sha, and the telemetry names no commit (vcs.ref.head.revision)."
}

// codeLookup is what the code lookup of one request can ask.
type codeLookup struct {
	scope     string // org and datasources, for the cache key
	tempo     *tempoAPI
	pyro      *pyroscopeAPI
	svcSel    string // the service's TraceQL selector, without braces
	service   string
	namespace string
	from, to  time.Time
}

// codeLookupRange is the part of a window the telemetry is asked about: its last
// codeLookupWindow.
func codeLookupRange(from, to time.Time) (time.Time, time.Time) {
	if to.Sub(from) > codeLookupWindow {
		from = to.Add(-codeLookupWindow)
	}
	return from, to
}

// codeFactsMissKey keys an answer of "nothing" by the range searched (to codeMissTTL), so a
// window that reaches where the version ran asks again.
func codeFactsMissKey(l codeLookup, version string) string {
	from, to := codeLookupRange(l.from, l.to)
	return cacheKey("codefacts-miss", l.scope, l.namespace, l.service, version,
		strconv.FormatInt(from.Truncate(codeMissTTL).Unix(), 10), strconv.FormatInt(to.Truncate(codeMissTTL).Unix(), 10))
}

// codeFactsFor reads what the telemetry says about a version, cached.
func codeFactsFor(ctx context.Context, l codeLookup, version string) (codeFacts, error) {
	key := cacheKey("codefacts", l.scope, l.namespace, l.service, version)
	missKey := codeFactsMissKey(l, version)
	for _, c := range []struct {
		cache *responseCache
		key   string
	}{{codeFactsCache, key}, {codeFactsMisses, missKey}} {
		if data, ok := c.cache.get(c.key); ok {
			var f codeFacts
			if json.Unmarshal(data, &f) == nil {
				return f, nil
			}
		}
	}
	f, complete, err := lookupCodeFacts(ctx, l, version)
	if err != nil {
		return f, err
	}
	switch {
	case !f.empty():
		codeFactsCache.setJSON(key, f)
	case complete:
		codeFactsMisses.setJSON(missKey, f)
	}
	return f, nil
}

// lookupCodeFacts asks the traces for one span of the version with its vcs.* resource
// attributes (any span says it: they are the process's), and the profiles for the version's
// source-code labels (one label-name query first, as most services have none). complete is
// false when one of the two did not answer.
func lookupCodeFacts(ctx context.Context, l codeLookup, version string) (f codeFacts, complete bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, codeLookupTimeout)
	defer cancel()
	from, _ := codeLookupRange(l.from, l.to)
	var (
		wg         sync.WaitGroup
		tErr, pErr error
		span       codeFacts
		prof       codeFacts
	)
	if l.tempo != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := "{" + l.svcSel + " && resource.service.version=" + traceQLQuote(version) + "}" +
				" | select(resource.vcs.ref.head.revision, resource.vcs.repository.url.full)"
			traces, err := l.tempo.search(ctx, q, from, l.to, 1, 1)
			if err != nil {
				tErr = err
				return
			}
			for _, tr := range traces {
				for _, sp := range tr.Spans {
					span.VCSRevision = spanAttr(sp, "vcs.ref.head.revision")
					span.VCSRepository = spanAttr(sp, "vcs.repository.url.full")
					return
				}
			}
		}()
	}
	if l.pyro != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			prof, pErr = profileCodeLabels(ctx, l.pyro, profileTarget{Service: l.service, Version: version}.selector(false), from, l.to)
		}()
	}
	wg.Wait()
	f = codeFacts{
		VCSRepository: span.VCSRepository, VCSRevision: span.VCSRevision,
		ProfileRepository: prof.ProfileRepository, ProfileRef: prof.ProfileRef, ProfileRoot: prof.ProfileRoot,
	}
	if tErr != nil && pErr != nil {
		return f, false, errors.Join(tErr, pErr)
	}
	return f, tErr == nil && pErr == nil, nil
}

// profileCodeLabels reads Pyroscope's source-code labels of the profiles the selector picks.
func profileCodeLabels(ctx context.Context, api *pyroscopeAPI, selector string, from, to time.Time) (codeFacts, error) {
	var names struct {
		Names []string `json:"names"`
	}
	body := map[string]any{"matchers": []string{selector}, "start": from.UnixMilli(), "end": to.UnixMilli()}
	if err := api.call(ctx, "LabelNames", body, &names); err != nil {
		return codeFacts{}, err
	}
	var f codeFacts
	targets := map[string]*string{
		pyroRepositoryLabel: &f.ProfileRepository,
		pyroGitRefLabel:     &f.ProfileRef,
		pyroRootPathLabel:   &f.ProfileRoot,
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, n := range names.Names {
		dst, ok := targets[n]
		if !ok {
			continue
		}
		wg.Add(1)
		go func(name string, dst *string) {
			defer wg.Done()
			vals, err := api.labelValues(ctx, name, selector, from, to)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if len(vals) == 1 {
				*dst = vals[0]
			}
		}(n, dst)
	}
	wg.Wait()
	return f, errors.Join(errs...)
}

// parseCodeVersions reads the version params: trimmed, distinct, at most maxCodeVersions.
func parseCodeVersions(q url.Values) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range q["version"] {
		v = strings.TrimSpace(v)
		if v == "" || len(v) > 256 || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
		if len(out) == maxCodeVersions {
			break
		}
	}
	return out
}

// handleSourceCode serves GET /services/{namespace}/{service}/code?version=&version=&from=&to=&tracesUid=
func (a *App) handleSourceCode(w http.ResponseWriter, req *http.Request) {
	if !requireGET(w, req) {
		return
	}
	ctx := a.requestContext(req)
	namespace, service := parseServiceRef(req)
	if !requireServiceParam(w, service) {
		return
	}
	versions := parseCodeVersions(req.URL.Query())
	if len(versions) == 0 {
		http.Error(w, `{"error":"version is required"}`, http.StatusBadRequest)
		return
	}
	from, to := parseTimeRange(req)
	if !to.After(from) {
		http.Error(w, `{"error":"to must be after from"}`, http.StatusBadRequest)
		return
	}
	tracesUID := sanitizeDatasourceUID(req.URL.Query().Get("tracesUid"))
	if !a.settings.TracesDataSource.Allows(tracesUID) {
		tracesUID = ""
	}
	pyroUID := a.pyroscopeUID(ctx)
	orgID := req.Header.Get("X-Grafana-Org-Id")
	l := codeLookup{
		scope:     orgID + "|" + tracesUID + "|" + pyroUID,
		svcSel:    a.serviceSelectors(namespace, service).svc,
		service:   service,
		namespace: namespace,
		from:      from,
		to:        to,
	}
	if tracesUID != "" {
		l.tempo = a.newTempoAPI(ctx, req.Header, tracesUID)
	}
	if pyroUID != "" {
		l.pyro = newPyroscopeAPI(a.proxyURL(pyroUID), req.Header, a.resolveServiceToken(req.Context()), nil)
	}
	ck := cacheKey("sourcecode", l.scope, roundedUnix(from), roundedUnix(to), namespace, service, strings.Join(versions, "\x00"))
	a.writeCached(ctx, w, ck, "looking up the source code failed", func(ctx context.Context) (any, error) {
		return a.sourceCode(ctx, l, versions), nil
	})
}

// sourceCode resolves each version. A version whose telemetry did not answer still gets what
// the settings and the version itself say.
func (a *App) sourceCode(ctx context.Context, l codeLookup, versions []string) SourceCodeResponse {
	out := SourceCodeResponse{Versions: make([]CodeVersion, len(versions))}
	failed := make([]bool, len(versions))
	var wg sync.WaitGroup
	for i, v := range versions {
		wg.Add(1)
		go func(i int, v string) {
			defer wg.Done()
			f, err := codeFactsFor(ctx, l, v)
			if err != nil {
				failed[i] = true
				log.DefaultLogger.Warn("source code lookup failed", "service", l.service, "error", err)
			}
			out.Versions[i] = resolveCodeVersion(v, l.namespace, l.service, f, a.settings.SourceCode)
		}(i, v)
	}
	wg.Wait()
	for _, f := range failed {
		out.incomplete = out.incomplete || f
	}
	return out
}
