# Stable URL contract

These URL patterns and query parameters are a **stable API**. Alert
annotations, Slack notifications, runbooks, and shared links depend on them —
treat renames as breaking changes: keep the old parameter resolving as an
alias for at least two minor releases and note the change in the CHANGELOG.

## Service pages

```
/a/nais-apm-app/services                                  service inventory
/a/nais-apm-app/services/{namespace}/{service}            service detail
/a/nais-apm-app/namespaces/{namespace}                    namespace overview
/a/nais-apm-app/namespaces/{namespace}/weekly-report      weekly report for a namespace
/a/nais-apm-app/services/{namespace}/{service}/weekly-report  weekly report for one service
/a/nais-apm-app/dependencies/{name}                       dependency detail
```

## Fleet pages

```
/a/nais-apm-app/service-map                               global service map (#22)
/a/nais-apm-app/jobs                                      cron / Naisjob inventory (#74)
/a/nais-apm-app/queues                                    message queues
/a/nais-apm-app/queues/{system}/{name}                    one queue (or exchange)
/a/nais-apm-app/databases                                 database servers (MySQL, Redis, PostgreSQL)
/a/nais-apm-app/databases/{id}                            one database server
```

Both fleet pages read the global `from`/`to` and `environment` params (below) and
carry their own view/filter params (see "Page-scoped query parameters").

Unix-millisecond `from`/`to` values are normalized to ISO-8601 by `useTimeRange`
for Grafana consumers without rewriting the URL.

## Shared query parameters

| Param         | Values                                                                                                                             | Meaning                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| ------------- | ---------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `tab`         | `overview` \| `issues` \| `alerts` \| `backend` \| `frontend` \| `database` \| `dependencies` \| `traces` \| `logs` \| `profiling` | Active tab on the service detail page. `overview` is the default and is stored by **omitting** the param. `backend` is the merged Endpoints (RED) + Runtime (USE) tab (docs/ia-review-2.md). **Legacy aliases** `tab=server` and `tab=runtime` (the former Endpoints and Runtime tabs) resolve to `tab=backend` **forever** — old bookmarks, links, and annotations keep working. `overview`, `alerts`, `backend`, `frontend`, and `database` are **always shown** (they render an empty/setup state when there is no data yet). The remaining values are **capability-gated** and silently fall back to `overview` when their datasource is absent: `issues`/`logs` need Loki, `traces` needs Tempo, `dependencies` needs service-graph metrics, `profiling` needs Pyroscope. |
| `environment` | cluster name (e.g. `prod-gcp`), comma-separated for multi-select                                                                   | Environment filter, matches the `k8s_cluster_name` label (or the configured override)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| `from`, `to`  | Grafana time expressions (`now-1h`, `now`, ISO-8601, unix ms)                                                                      | Global shared time range, owned by the page-header time picker (`HeaderTimeControls`) and read by every tab and fleet page via `src/utils/timeRange.ts`. Relative expressions are stored verbatim; absolute picks/zoom store ISO-8601. Defaults `now-1h`/`now`. The status boards show the same picker and keep their own `refresh` interval. The service inventory is the exception: it always opens on the last 5 minutes (at most 12 hours) and drops `from`/`to` from its URL.                                                                                                                                                                                                                                                                                             |

## Page-scoped query parameters

These params belong to a single page or tab. They are shareable deep-link state
and follow the same stability promise as the shared params above.

### Service Map (`/service-map`)

| Param         | Values                     | Meaning                                                                                                                                |
| ------------- | -------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `view`        | `namespaces` \| `services` | Cluster granularity of the map. When absent/invalid it defaults by fleet size (`namespaces` above ~50 services, otherwise `services`). |
| `environment` | cluster name               | Same semantics as the shared `environment` param.                                                                                      |

### Jobs (`/jobs`)

| Param       | Values                                                                                 | Meaning                                                        |
| ----------- | -------------------------------------------------------------------------------------- | -------------------------------------------------------------- |
| `namespace` | comma-separated namespace list                                                         | Namespace filter (multi-select).                               |
| `q`         | free text                                                                              | Name search filter.                                            |
| `status`    | `failing`                                                                              | When set, shows only failing jobs (the only recognized value). |
| `sort`      | `name` \| `namespace` \| `cluster` \| `schedule` \| `lastRun` \| `nextRun` \| `streak` | Sort column (default `name`).                                  |
| `dir`       | `asc` \| `desc`                                                                        | Sort direction (default `asc`).                                |

### Queues (`/queues`)

| Param          | Values                                                                                                                       | Meaning                                                             |
| -------------- | ---------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------- |
| `environment`  | environment name                                                                                                             | Same semantics as the shared `environment` param.                   |
| `queuesQ`      | free text                                                                                                                    | Search over queue names, messaging systems and services.            |
| `queuesSystem` | a `messaging.system` value (`rabbitmq`, `kafka`, ...)                                                                        | Show one messaging system only.                                     |
| `queuesView`   | `attention`                                                                                                                  | Only the queues with a critical or warning state.                   |
| `queuesSort`   | `attention` \| `name` \| `publishRate` \| `processRate` \| `processErrorRate` \| `processP95Ms` \| `timeInQueueMs` \| `backlog` \| `consumers` | Sort column (default `attention`: needing attention first, then busiest). |
| `queuesDir`    | `asc` \| `desc`                                                                                                              | Sort direction (default `desc`).                                    |

### Queue (`/queues/{system}/{name}`)

`{system}` is the span attribute `messaging.system` (`_` when the spans carry
none) and `{name}` the queue, topic or exchange name, each URL-encoded.

| Param         | Values              | Meaning                                                                                          |
| ------------- | ------------------- | ------------------------------------------------------------------------------------------------ |
| `kind`        | `exchange`          | The page of a RabbitMQ exchange (a producer's destination) instead of a queue. Absent: a queue.  |
| `environment` | environment name    | Same semantics as the shared `environment` param.                                                |
| `qtView`      | `slowest`           | The consumer trace list shows the slowest messages instead of the newest.                        |
| `qtSort`, `qtDir` | trace list column, `asc` \| `desc` | The trace list's sort, as on the endpoint page.                                    |

The page also opens the trace drawer from `traceId`/`spanId` (below).

### Databases (`/databases`)

| Param         | Values                                                                      | Meaning                                                                  |
| ------------- | --------------------------------------------------------------------------- | ------------------------------------------------------------------------ |
| `environment` | environment name                                                            | Same semantics as the shared `environment` param. A server whose environment is unknown is listed under every environment. |
| `dbQ`         | free text                                                                   | Search over server names and ids (an id keeps the exporter's job), namespaces, hosts and the services using them. |
| `dbKind`      | `mysql` \| `redis` \| `postgres`                                            | Show one kind of server only.                                            |
| `dbView`      | `attention`                                                                 | Only the servers with a critical or warning state.                       |
| `dbSort`      | `attention` \| `name` \| `users` \| `throughput` \| `latency` \| `connections` | Sort column (default `attention`: needing attention first, then busiest). |
| `dbDir`       | `asc` \| `desc`                                                             | Sort direction (default `desc`).                                         |

### Database server (`/databases/{id}`)

`{id}` is the server's id from the list, `kind~scope~namespace~name` (`_` for an
empty part; a fifth part tells apart two servers that would share the rest, and the
one still reporting at the window's end goes without it), e.g.
`mysql~prod-eu~monitoring~orders-db`. It is built from the exporter's labels, so it
stays the same across exporter restarts and windows.

| Param               | Values                          | Meaning                                                                     |
| ------------------- | ------------------------------- | --------------------------------------------------------------------------- |
| `environment`       | environment name                | Same semantics as the shared `environment` param.                           |
| `stmt`              | `{schema}:{digest}`             | Opens the statement drawer for a MySQL statement digest.                    |
| `stmtSort`, `stmtDir` | Top statements column, `asc` \| `desc` | The Top statements table's sort (default `timeShare`, `desc`).        |

### Issues tab facets (`tab=issues`)

Faceted narrowing of the unified issues list. Setting any facet scopes the list
to browser telemetry (facet fields are Faro logfmt fields). Values are the
free-form facet strings discovered from the backend `facets` response; an empty
or absent value means no filter.

| Param          | Meaning                            |
| -------------- | ---------------------------------- |
| `issueVersion` | Filter to a single `app_version`.  |
| `issueBrowser` | Filter to a single `browser_name`. |
| `issuePage`    | Filter to a single `page_url`.     |

### Overview tab SLO (`tab=overview`)

| Param | Values                                   | Meaning                                                                                          |
| ----- | ---------------------------------------- | ------------------------------------------------------------------------------------------------ |
| `slo` | `0.99` \| `0.995` \| `0.999` \| `0.9999` | Selected SLO target for the error-budget panel. Any other value falls back to `0.999` (default). |

### Weekly report (`/namespaces/{namespace}/weekly-report`, `/services/{namespace}/{service}/weekly-report`)

What got worse or better this week against last week. The page does not use
the shared `from`/`to`: its period is its own.

| Param         | Values                                   | Meaning                                                                                                     |
| ------------- | ---------------------------------------- | ----------------------------------------------------------------------------------------------------------- |
| `period`      | `24h`                                    | The last 24 hours against the same hours a week earlier. Absent: a week.                                    |
| `week`        | `YYYY-MM-DD`                             | The week's last day (UTC). Absent, or a day after yesterday: the last 7 full days. Ignored with `period=24h`. |
| `slo`         | `0.99` \| `0.995` \| `0.999` \| `0.9999` | The SLO target the error budgets are read against, as on the Overview tab. Any other value: `0.999`.        |
| `environment` | cluster name, comma-separated            | Same semantics as the shared `environment` param.                                                           |

## Firing-alert drawer (Alerts tab)

The #32 firing-alert detail drawer opens purely from URL state, so a firing
alert is shareable as a deep link without a new route:

```
/a/nais-apm-app/services/{namespace}/{service}?tab=alerts&environment={env}&firingAlert={ruleName}
```

| Param         | Meaning                                                                                                                                                                                                                                                                                                                                                     |
| ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `firingAlert` | Alert **rule name** (not a UID — the ruler→Grafana rule-UID join is out of scope, #33 Phase 2). Opens the read-only detail drawer for that rule, resolved against the Alerts tab's already-loaded rule set (`getServiceAlerts`) — no extra fetch. When the name resolves to no firing rule (state cleared, rule gone), the drawer degrades to "state unavailable". |
| `firingAlertSource`, `firingAlertGroup` | Optional: the rule's source (`mimir` or `grafana`) and group. A row of the rule table sets them, because one name can be several rules (Mimir and Grafana, or several groups). Without them, or when they match nothing any more, the name resolves to an active rule of that name before an inactive one. |

The drawer's own outbound links reuse existing contracts: the RED-panel link
targets `tab=backend&from={activeAt-15m}&to=now`, and the best-effort
related-Issue link uses `issueId`/`exceptionHash` (above) — emitted **only**
when an instance label confidently resolves to an issue identity.

## Exception drawer (Issues tab + Frontend tab)

The ExceptionDrawer opens purely from URL state — this is the deep-link target
for alert notifications (#65) and shared investigations. `issueId` (and the
legacy `exceptionHash`) resolve identically on **both** `tab=issues` (#69 P1,
the unified triage surface) and `tab=frontend` (the compact browser-scoped
row) via the shared `useExceptionDrawerState` hook
(`src/pages/tabs/frontend/useExceptionDrawer.ts`) — a link built for one tab
still opens the drawer if shared or bookmarked with the other. Visited tabs stay
mounted, so only the tab on screen renders the drawer: one drawer at a time, and
none over the other tabs while the params stay in the URL.

```
/a/nais-apm-app/services/{namespace}/{service}?tab=issues&environment={env}&issueId={fingerprint}[&exceptionSessionId={id}]
/a/nais-apm-app/services/{namespace}/{service}?tab=frontend&environment={env}&exceptionHash={hash}[&exceptionSessionId={id}]
```

| Param                | Meaning                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| -------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `issueId`            | Fingerprint-based issue identity (#62), e.g. `v1:9f2ab31c04d7e655`. The primary drawer key, and it opens the drawer for **both** sources (#84): the hook resolves it against the unified issues list (`/issues`) for the issue's `source` + member hashes. Browser issues query Loki by hash; server issues have no Alloy hash and instead load occurrences from `/issues/occurrences` (re-scanned by recomputed fingerprint). A server `issueId` no longer redirects to the Logs tab — it opens the same drawer. |
| `exceptionHash`      | Legacy identity: a single Faro/Alloy `hash`. Still resolves (opens the drawer scoped to that one hash) — keep supporting it forever; old alert annotations and shared links use it. Browser-only.                                                                                                                                                                                                                                                                                                                 |
| `exceptionSessionId` | Selected session inside the drawer (optional, browser issues only). Never meaningful without `issueId`/`exceptionHash`.                                                                                                                                                                                                                                                                                                                                                                                           |

Rules for maintainers:

- Update both params in **one** `setSearchParams` transaction via
  `useUrlParams()` — see AGENTS.md ("URL search params").
- `tab=frontend&issueId=…` and legacy `exceptionHash` links keep resolving
  forever — they predate the Issues tab and ship in alert annotations.
- Alert-template deep links (`pkg/plugin/alerttemplates.go`) point
  issue-related annotations (`exception-spike`, `new-exceptions`) at
  `tab=issues`; the `web-vitals` template still points at `tab=frontend`
  (a UX-health alert, not an issue).

## Trace drawer (every service tab + dependency detail)

A trace opens in a side drawer over the page instead of in Explore: the trace
view (waterfall, span details) and, on a Logs tab, the trace's log lines from
every service in it. The drawer opens purely from URL state, on top of whatever
tab or other drawer is open, so a trace is shareable without a new route:

```
/a/nais-apm-app/services/{namespace}/{service}?tab={tab}&traceId={traceId}[&spanId={spanId}]
/a/nais-apm-app/dependencies/{name}?traceId={traceId}[&spanId={spanId}]
```

| Param     | Meaning                                                                                                                                                                                       |
| --------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `traceId` | Hex trace ID (up to 32 characters; Tempo's search results drop leading zeros). Opens the drawer on that trace. Anything that is not hex is ignored, never interpolated into TraceQL or LogQL. |
| `spanId`  | Hex span ID (up to 16 characters). Focuses that span in the trace view. Never meaningful without `traceId`.                                                                                   |
| `traceView` | `profile` opens the drawer on its Profile tab: the flame graph of the pod that served the request (or span `spanId`), over the request's time padded a minute each side. Needs a Pyroscope datasource; ignored without one. Cleared when another trace opens or the drawer closes. |

Rules for maintainers:

- Open the drawer with `openTraceDrawer()` (`src/components/TraceDrawer/traceLinks.ts`):
  one `locationService.partial` call that sets `traceId` and clears a stale
  `spanId`, pushing a history entry so Back closes the drawer.
- A link to a trace pairs `href={traceDrawerHref(id)}` with
  `onClick={openTraceOnClick(id)}`: a click opens the drawer in place, a
  new-tab click opens the same drawer in a new tab. Panels get the same through
  `traceDrawerData` on their trace ID fields (`traceID`, `trace_id`,
  Loki's `TraceID`/`Trace`) and the `spanID` field of Tempo search results.
- In the drawer's Logs tab, links to the already-open trace are omitted.
  Trace IDs remain visible as field values, and links to other traces remain
  available. The page's regular Logs tab keeps its trace links.

## What changed drawer (Backend tab, endpoint page, namespace page)

Everything that changed around a moment, nearest first: deploys, config-only rollouts, Rollout
phases, scaling, restarts, node changes, evictions, Kubernetes Warning events, ConfigMap edits and
Argo CD syncs, for the service, its namespace and the nodes its pods ran on (on the namespace page,
every workload's). It opens from URL state: a click on a chart's point ("What changed around
here"), or the "What changed" button:

```
/a/nais-apm-app/services/{namespace}/{service}?tab=backend&changesAt={unix ms}
/a/nais-apm-app/services/{namespace}/{service}/endpoint?name={name}&changesAt={unix ms}
/a/nais-apm-app/namespaces/{namespace}?changesAt={unix ms}
```

| Param       | Meaning                                                                                                     |
| ----------- | ----------------------------------------------------------------------------------------------------------- |
| `changesAt` | The moment to look around, in unix milliseconds (10 to 14 digits; anything else is ignored). Closing the drawer removes it. |

Rules for maintainers:

- A chart's link sets `changesAt` with one `locationService.partial` call (`openChangesAt()` in
  `src/pages/endpoint/changeMarkers.ts`), pushing a history entry so Back closes the drawer.
- The window around the moment (±15m to ±6h) and the namespace-wide switch are drawer state,
  not URL state. Which kinds of change are hidden is kept in the browser, for every chart and list.

## Deployment comparison drawer (Backend tab)

One deploy, before against after: requests, error rate and p50/p95/p99 in
equally long windows around the moment the version first served a request,
the endpoints that got worse or better, and error types new after the deploy.
It opens from URL state (the Compare action in the Deployments section, or a
"since {version}" change flag at the top of the tab):

```
/a/nais-apm-app/services/{namespace}/{service}?tab=backend&deploy={version}
```

| Param    | Meaning                                                                                                                                                                        |
| -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `deploy` | The version (resource attribute `service.version`, as the Deployments table lists it). Opens the drawer on that version; closing it removes the param. At most 256 characters. |

Rules for maintainers:

- Open and close the drawer with one `useUrlParams()` call that sets or clears
  `deploy` (`DEPLOY_COMPARE_PARAM` in `src/pages/tabs/backend/changeLinks.ts`).
- The window length (15m to 24h) is drawer state, not URL state.
