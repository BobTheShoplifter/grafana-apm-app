# Changelog

## 0.43.0

A release of bug fixes from a full review of the app: about a hundred of them, each with a
regression test.

### Bug Fixes

* **cache:** shared work (the response cache, the capability probe, span-metric and change
  memos) no longer runs on the request that started it. A reload while it ran cancelled it for
  everyone and cached the failure: "span metrics not detected" for 30 s, or the trace breakdown
  saying Tempo was down for 5 min. Answers whose upstream queries failed are no longer cached as
  healthy numbers (a 429 on the error query read as 0% errors). Endpoints, dependencies, connected
  services, issues and the trace breakdown now say which part is missing.
* **api:** error rates divide by the unrounded request rate. At 0.0016 req/s with every request
  failing they read 80%, and below 0.0005 req/s 0%.
* **api:** a multi-environment URL (`?environment=a,b`) matches both environments instead of
  nothing, on endpoints, GraphQL, runtime, health, operations and custom metrics.
* **operations:** the operations table reads the selected window and environment (it always read
  the last 5 minutes before the window's end, in every environment).
* **service map:** an edge sums its rate across connection types (A→B over HTTP and a queue
  showed only the queue's rate). The namespace map shows services seen anywhere in the window.
* **runtime:** JVM heap sums the memory pools before averaging across pods (it read about a
  third of the real value). Runtime and custom metrics are discovered over the window, so a
  service scaled to 0 still shows them.
* **traces:** the trace breakdown is scoped to the service's namespace. TraceQL rates over a 30-day
  window divide by the 7 days Tempo answered (they read about 4.3× low). Trace-backed sections say
  when they cover every environment.
* **health:** service-graph p95 is read in seconds.
* **services:** each sparkline point covers its whole step.
* **graphql:** the right sum metric for operations named `count…`, and detection on the `_`
  namespace.
* **jobs:** a job whose retry is still running is no longer reported as failed.
* **tempo:** an answer over the 32 MB cap fails at once instead of holding a slot until the
  timeout.
* **nais:** the deploy poller stops with the plugin instance, and pages back to the previous pass
  instead of reading only the newest 50 deploys.

* **alerts:** the error-rate and SLO-burn templates return 0 for a healthy service instead of
  NoData, and the error-rate, exception-spike, web-vitals and SLO-burn templates set NoData to OK.
* **errors:** Go stacks keep their in-app frames: `internal/` matched as a library path, so every
  frame of a Go service under `internal/` was dropped and unrelated errors merged. `-trimpath` Go
  library frames count as library, and `Promise.all (index N)` frames no longer split one throw
  site into a group per index. The email mask is bounded. Fingerprints of these stacks change once.
* **errors:** a resolved group reads Regressed only on an error after the resolve, not on the
  bucket it was resolved in. "N errors in M groups" counts every group. "or earlier" shows again
  for groups older than the lookback. A deploy the cached timeline doesn't know yet is dated by
  its own errors.
* **what changed:** keeps changes in the window's last partial step (the last 10 minutes of a 24 h
  window were dropped), and a sibling workload's pods (`api-redis-0`, `api-migrate`) no longer
  count as the service's. Change memos are kept per org.
* **issues:** a page facet with `?`, `=`, `&` or `+` filters the list instead of being dropped.
  Browser issue counts cover the whole window, not the newest 100 log lines. A failed server-log
  query is flagged instead of silently dropping its issues. Only one exception drawer opens, its
  links use the page's time range, and a browser-sent page URL is a link only when it is http(s).
* **report:** the weekly report never shows the previous selection's report (or its Markdown) as
  the current one after a failed load. New error types include the period's last hour.
  Improvement chips read as improvements, and there is no red "0 regressed" badge when only new
  error types were found.

* **databases:** the SQL normaliser strips MySQL backslash-escaped, double-quoted and cut-off
  literals (they leaked into the statement list). Statements, a statement and tables are read
  from the page's environment. MySQL throughput divides by the seconds the window query counts
  (+25% on 5 minutes). A CNPG pod restart no longer marks the cluster ambiguous, a Redis failover
  keeps its step's throughput, and server ids no longer change with the window. A statement shared
  by tied servers sums their numbers. A service's calls are tied per environment.
* **dependencies:** the detail reads the selected window, and its header p95 covers all callers.
  Opening a dependency with an environment selected keeps the time range, and the environment
  picker stays when an environment is empty.
* **security:** an image's CVEs are counted once when Trivy reports it under two tags. OS-package
  CVEs are no longer marked "not loaded".
* **queues:** a fanout exchange's publish rate is no longer divided by its bound queues, a quiet
  queue tied to a producer gets a rate, and a queue without a consumers gauge shows `?` instead of
  a red 0.
* **source code:** a lookup miss is kept for the window searched only.
* **investigate:** the report renders no remote images or other remote content (a prompt injection
  in logs or spans could have exfiltrated what the model read). Investigate and "Explain this" are
  shown only to editors, as the backend requires. A range over 7 days uses its last 7 days. A
  stream cut off before it finished shows as failed. The model's service, namespace and
  environment are quoted in PromQL.

* **config:** saving the config page keeps the jsonData keys it has no field for
  (`queueBrokerSelectors`, `clusterSelectors`), and the Loki service label override is kept.
* **ui:** a failed `/capabilities` call is retried instead of leaving every service page on
  "Loading metrics…". After a page crashes, other pages no longer show its error. The settings
  fetch and config links honour Grafana's sub-path. A favourite toggled just before leaving the
  app is saved. Duration labels no longer read "3h 60m".
* **pages:** the status board's environment filter no longer shows fake NO DATA cards, while the
  ops board keeps a watched service that stops sending as a NO DATA card (and shows services of
  entries saved without an environment). Previous-period deltas compare only against the current
  range's previous period, "was N" counts the services shown, charts follow a refresh, Explore
  links open on the page's time range, and a namespace with `%` in its name no longer crashes.
* **service tabs:** the deploy flame-graph diff sends before+after as each frame's value, so
  functions new in the deploy get their width and the colours are right. Web Vitals and the Logs
  tab's pod list follow the time picker. Long replays load in pages instead of stopping at 1000
  events. Only span-name and route breakdown rows seed a span search. A stale search or page in
  the URL no longer hides endpoint rows. The firing-alert drawer opens the rule of the row clicked.

## 0.42.1

### Bug Fixes

* **ui:** every page keeps the phone's width. On a 390px phone the Backend tab was 1104px wide:
  nine tables widened the whole page and the browser zoomed it out. Now the box around a wide
  table scrolls sideways, on pages and in drawers, and below 768px a table with many columns gets
  a minimum width, so its columns scroll instead of running into each other. Desktop layouts are
  unchanged.
* **ui:** on narrow screens, database server cards fit the screen, the Alerts tab's query wraps,
  the Jobs table scrolls instead of being cut off, method badges stay whole, and the All
  operations description moves under its title.

## 0.42.0

### Bug Fixes

* **backend:** the latency distribution and requests per pod count exactly the window, so they
  match the service summary (they summed a TraceQL range answer, whose first and last steps reach
  past the window's edges: 812 requests against the summary's 793). Their percentiles now equal
  the summary's.
* **backend:** the Deployments table's per-version requests and error rates, and every error
  group's count (Backend tab and endpoint page), count exactly the window the same way; the
  versions add up to the summary, and a version's or group's last seen stays inside the window.
* **backend:** the change-flags row names only the comparisons it made ("No unusual changes vs
  last week", "since 2.3.1", "No new error types") instead of "No unusual changes vs ." when
  nothing could be compared, and says "no data" rather than "only 0%" when last week has none.
* **backend:** Errors by status code names gRPC errors by their code ("13 INTERNAL"), and failed
  gRPC requests without one "no status code (gRPC)"; the older `http.status_code` attribute is
  read too. Over span metrics without any status code, the failed requests show as "no status
  code" instead of "No failed requests".
* **backend:** a gRPC service's inbound methods are listed as "gRPC Methods" (or "Endpoints" when
  protocols mix), not "HTTP Endpoints", and the outbound gRPC group holds only client calls.
* **databases:** a server is named after its database's address from the exporter's labels
  (e.g. `astronomy-db:5432`), not after the exporter twice ("postgres-exporter
  postgres-exporter:9187", which the page also cut to ":9"). Ids are unchanged.
* **security:** the fleet page's filter reads "Urgent runtime events" (Falco Warning and above),
  so a 0 there no longer looks wrong next to the Runtime events column.
* **queues:** Processed counts each consumer service once (a consumer recording both a receive
  and a process span per message was counted twice), the column says it sums the consumer
  services, and the time-in-queue note explains why it is empty instead of reporting "0 pairs in
  0 sampled traces".
* **service map:** the shared header time picker (an absolute window showed as a raw ISO string),
  a description that matches the selected view, a graph that fills the page, and the namespaces
  view until the fleet size is known, so a large fleet does not load the full map for nothing.
* **ui:** Dependencies, Jobs, Namespace overview, Ops Status and Status Board use the shared
  header time picker too; an absolute window no longer shows as a raw ISO string.

## 0.41.0

### Features

* **security:** a Security tab on the service page and a Security page for every running
  container, both optional: they show when Trivy Operator's metrics or Falco's events in Loki
  exist, each part with its own source. Vulnerabilities: the images a service's pods ran (by
  digest, so old ReplicaSets with a report left do not count) with Critical/High/Medium/Low,
  exposed secrets, how many Critical and High have a fixed version, a trend of the running
  images' Critical and High over the window, the CVE list (package, installed and fixed
  version, score, advisory link; needs the operator's `metricsVulnIdEnabled`) and the images of
  the window side by side to compare a deploy with the one before. Runtime threats: the Falco
  rules that fired in the service's container (by the event's `container_name`), with priority,
  count, last seen, pods and MITRE ATT&CK tags, and the latest events with their fields. The
  Security page lists every container with its image's counts, fixable count and Falco events,
  most severe first, linking app containers to their service.
* **security:** CVEs in packages the service's processes actually load are marked "Loaded",
  with a "Loaded at runtime" filter, from the `loaded_packages` lines the Node instrumentation
  logs every hour (`name@version` of each loaded package); without such lines nothing is marked.
* **what changed:** Falco events of Warning priority and above are a new kind of change
  ("Runtime security") on the change markers and in the list.
* **investigation:** a `security_overview` tool gives the model the Security tab (event command
  lines stay out).
* **config:** `clusterSelectors` (environment → label matchers) scopes the security data to an
  environment's cluster; `queueBrokerSelectors` is used without an entry.
* **backend:** error groups can be resolved (in the latest version), ignored, reopened and
  assigned, with the Issues tab's triage store. The list opens on the open groups; a resolved
  group that happens again after it was resolved shows as Regressed at the top. Triage states
  carry `statusAt`, when the status last changed.
* **backend:** the backend exports the resolved error groups as the gauge
  `apm_error_group_resolved{namespace, service, fingerprint}` on Grafana's plugin metrics
  endpoint (`/metrics/plugins/nais-apm-app`), read from the triage store once a minute at most,
  so a metric alert can fire when a resolved group is counted again.
* **deploys:** faulty deploys. A version that started serving within the last hour and fails at
  least 5% of its server requests in the last 10 minutes, three times (plus one point) what the
  service's other versions failed in the last hour, is marked: a red "Faulty deploy" pill with
  the numbers in the service list and the service header, the deploy marked critical in What
  changed (so an investigation sees it) and a red deploy marker on the charts. The other versions
  are normally just the previous one, which served up to the deploy and beside the new one during
  a rollout, and the mark names them. One query over span metrics by `service.version` checks
  every service; `GET /faulty-deploys` serves it, and the same check fits a metric alert rule.

## 0.40.0

### Features

* **backend:** a Jobs & handlers section on the Backend tab lists a service's entry points other
  than HTTP (cron jobs, WebSocket, RPC, RabbitMQ, event and queue handlers) from the NestJS
  instrumentation's `nestjs_handler_*` counters: type, handler, calls and rate in the window,
  error share (rejected calls apart), p50/p95/p99, sortable, and the exception types thrown per
  handler type. The counters count every call, so work that is not traced (a broadcast on a
  timer) shows too. Handlers idle in the window are left out, except cron jobs: one with no
  calls may have stopped firing. Long windows are read in hour or day steps. Hidden when a
  service has none.
  `GET /services/{namespace}/{service}/handlers` serves it.
* **ai:** `service_overview` lists the service's jobs and handlers, compactly.

### Bug Fixes

* **runtime:** the Node.js heap bar measures heap used against V8's heap limit
  (`nodejs_heap_size_limit_bytes`), not against the committed heap, which V8 keeps just above
  use, so every healthy app read 85-90% full. The card shows Heap used, Heap limit and Committed
  (what V8 has reserved so far, drawn lighter in the bar), and warns above 80% of the limit.
  Without a limit series it shows the numbers and no bar.
* **runtime:** the Node.js version badge no longer reads "vv24.22.1" when the exporter's version
  already starts with a v.

## 0.39.0

### Features

* **endpoints:** an endpoint opens in a panel over the service page, as an APM resource panel:
  the whole endpoint view, ↑/↓ (or the arrows in its header) to the previous or next endpoint of
  the list it was opened from, its own time picker, and "Open as page" for the full page. The
  endpoint is in the URL, so a link opens the panel and Back closes it; a trace or a change
  opened from it lies over it.
* **databases:** Postgres servers read through postgres_exporter (a managed Postgres outside the
  cluster) are listed next to CloudNativePG clusters, with the same health, charts and
  per-database table, and tied to services by the address labels on the exporter's target.
* **databases:** every Postgres server page has Top statements from pg_stat_statements
  (CloudNativePG's extra monitoring query or postgres_exporter's stat_statements collector):
  share of statement time, calls, average time, rows per call, the shared-buffer hit share or
  block I/O time, the roles that ran it, flags (cache misses, I/O waits, large results, the
  exporter's own queries), a statement drawer with its charts, and the services that run it
  matched from their traces.
* **weekly report:** the service page has a Weekly report button in its header.

## 0.38.0

### Features

* **databases:** each service under "Services that run it" in a statement's drawer lists its
  latest runs of the statement (time, request, duration, failures); a run opens its trace in
  the trace drawer on the statement's span. "All in Explore" keeps the full search.
* **queues:** dead-letter and retry queues are recognised by name (`.dead-letter`, `_dlq`,
  `dlq.`, `.retry`, ...). A dead-letter queue holding messages reads "Failed messages", red when
  more arrived in the window; a retry queue without consumers is not flagged. A queue's page
  links it to its dead-letter and retry queues.
* **databases:** a server's Used by and Hottest tables sort by any column.

### Bug Fixes

* **tables:** switching the sort column of a table that keeps its sort in the URL sticks (the
  direction wrote the old column back). Headers that do not fit their column wrap.
* **queues:** queues with a `/` in their name (Socket.IO namespaces) open instead of a 404. Queue
  names get their share of the table. The Messaging pill can be selected, a filter that matches
  nothing can be cleared, and after an environment change trace-based cells wait for their own
  sample. Rates are charted in msg/s; ages over a day read in days.
* **ui:** the refresh interval stays beside the time picker on the detail pages.
* **ui:** request rates under 0.1 req/s read per minute and error rates under 1% with two
  decimals, instead of "0.0 req/s" and a red "0.0%".
* **alerts:** an inactive rule's summary shows named placeholders (‹value›) instead of its Go
  template. The Issues tab says no exception was logged instead of "No errors".
* **databases:** a statement whose string holds `--` or `/*` keeps its shape (it was cut there,
  leaving half a literal); a statement's trace search matches SQL with comments anywhere; a
  failed environment, topology or digest query marks the answer incomplete instead of listing
  every environment's servers, and it is not cached. The statement drawer says when it is still
  matching services or has no traces datasource. Systems read MySQL, PostgreSQL, Redis.
* **status boards:** the auto-refresh countdown no longer freezes and the refresh keeps time.
* **report:** a service that turns Regressed on a later read opens; names with `%` load.

## 0.37.1

### Bug Fixes

* **databases:** over a long window, a Redis or MySQL exporter pod that restarted on a new
  address (a StatefulSet pod keeps its name) stays one instance of its server; before, every
  such pod became a server of its own, not reporting and flagged.
* **databases:** a statement's share of time in its drawer is of the server's statement time,
  as in Top statements (it showed 100%).
* **databases:** a server that was down earlier in the window but is up at its end reads
  "Was down" instead of "Down"; Postgres's unnamed shared-catalogs row is no longer listed as a
  database.

## 0.37.0

### Features

* **databases:** a Databases page lists every MySQL, Redis and PostgreSQL server its exporter
  reports, with state pills (OK, Down, Busy, Locks, Replica lagging, Near max connections,
  Evicting, ...), throughput with a sparkline, the main latency figure, connections against the
  limit, and the services that use it when the tie is certain. Database hosts that can't be tied
  to a server are listed with the reason.
* **databases:** a server page charts the server over the window. A MySQL server shows its Top
  statements from every client, with flags and the services running each, a statement drawer,
  its hottest tables and indexes not used in the window. A Redis server shows command latency
  (p50/p99) and keyspaces; a Postgres cluster its databases.
* **databases:** the Database tab and database dependency pages link to the server's page; the
  AI investigation gets a `database_server` tool.

### Bug Fixes

* **databases:** an idle replication channel on a writable MySQL server is no longer flagged as
  stopped; short in-cluster host names resolve in the caller's namespace.

## 0.36.2

### Bug Fixes

* "What changed" keeps showing the whole window's scaling, rollouts, restarts, ConfigMap edits
  and syncs: after the first request it showed only the last half hour's, because reading an
  answer edited the hours kept for the next request.

## 0.36.1

### Bug Fixes

* long PromQL queries are sent as a form body instead of in the URL, which a proxy in front of
  the metrics store refused (414). "What changed" lost its deploy, restart and scaling changes
  on a service to it and said those changes were missing.

## 0.36.0

### Features

* **queues:** a Queues page lists every message queue with its publish and process rates,
  processing errors and p95, time in queue, the broker's backlog and consumers, and its producer
  and consumer services, with pills for "No consumers" (messages waiting while the consumers that
  were there are gone), a growing backlog and errors. A queue page charts published against
  processed, backlog, consumers, time in queue (from sampled traces, and labelled so) and
  processing time, and opens the slowest and failed consumer traces. The Dependencies tab lists the
  queues a service consumes from and publishes to; the new `queueBrokerSelectors` setting ties the
  broker's own metrics to environments. The AI investigation gets a `queue_detail` tool.
* **changes:** "What changed": the service's charts mark restarts (with reason and exit code),
  containers that cannot start, autoscaling, Argo Rollouts phases, node drains and replacements,
  evictions, Kubernetes Warning events, ConfigMap edits and Argo CD syncs next to the deploys,
  grouped per minute with a toggle per kind. Click a point on a chart to list everything that
  changed around that moment, nearest first (a `changesAt` link). Deploy markers tell a
  config-only rollout (same image) from a new version. The namespace page lists what changed in
  the namespace, and the `what_changed` tool lists these changes too.
* **code:** stack frames (error tracking, the exception drawer) and code hotspots open the file and
  line at the commit the version ran, on GitHub or GitLab. The commit comes from vcs.* resource
  attributes, the profiles' `service_git_ref`, or a `service.version` that is a full commit sha;
  the repository from the data or the new `sourceCode` setting. Compiled frames say they need
  source maps instead of linking somewhere wrong.
* **code:** "What changed in the code" in the deployment drawer: the CPU profile after a deploy
  against before it, as a flame graph diff and the functions whose share of the busy time grew or
  shrank. The AI investigation gets a `profile_diff` tool.
* **report:** a weekly report per namespace and per service: requests, error rate, p95 and p99
  against last week (or the last 24 hours against the same hours a week earlier), flagged with the
  change-flag rules, most important regression first, plus the endpoints that regressed most,
  deploys, error budget used and new error types. Quiet services take one line. "Copy as Markdown",
  and `format=markdown` on the API, for posting elsewhere. The AI investigation gets a
  `weekly_report` tool.
* **database:** N+1 queries are found by themselves when the Database tab opens, across every
  request of the last hour rather than a sample, one row per endpoint, statement and system, worst
  first by time spent: requests affected, typical and most repeats, time per request and its
  share, the function the loop is in, and example traces. Counted on the Database and Backend tabs.
* **database:** Top queries show the database's own numbers for each statement (MySQL statement
  digests: rows examined per row returned, full scans without an index, temp tables on disk, lock
  time), and a Database servers section shows MySQL, Redis and CloudNativePG health next to the
  app's own calls to each host, only where a server can be tied to the host for certain.

### Bug Fixes

* **database:** requests are named by the service's own server or consumer span, so traces whose
  caller never sent its span no longer read "<root span not yet received>", and one N+1 pattern
  no longer fills the list once per trace.
* **database:** database latencies under 10 ms are no longer rounded to 0, blank span names get a
  label, and "View DB traces" finds spans that only carry `db.system.name`.

## 0.35.3

### Performance

* whenever the page reads span metrics, the change flags and the traffic shape compare the
  window with last week from the overview's own span-metric plan, as long windows already did:
  this week's answers are the overview's, last week's are step-aligned range queries the metrics
  store caches. They were instant queries that read every latency bucket of every endpoint again
  for each window (5.4s and 2.7s of a 3-hour Backend tab on a busy service). Counts are anchored
  and exact instead of extrapolated.

### Bug Fixes

* a deploy whose first minute is the coarse bucket's start is kept like any other.

## 0.35.2

### Performance

* the change flags read only what can still change. The error types before the window are read
  in whole settled hours and kept for the hour (Tempo puts metrics buckets on multiples of the
  step, so the cut scan returns the same buckets as one scan); a version's refined deploy minute
  is kept once the minutes searched have settled; and this window and last week's are read while
  the deploys and error types are scanned, so only the deploy windows wait for the deploy.

## 0.35.1

### Bug Fixes

* changing the time range on a span-metric page no longer shows the previous window's numbers as
  if they were current, and the charts no longer flicker: the scenes stay mounted and take each
  new answer in place. While the new window loads, the charts keep their old data under
  Grafana's loading bar, and the summary numbers and the tables, pods, latency distribution and
  change flags are dimmed with "Updating…" in the section header ("Not updated" if the refresh
  failed). An answer within 150 ms shows no loading state at all.
* the span-metric charts show the deploy markers again.

### Performance

* the sections lower on the Backend tab and the endpoint page (code hotspots, slowest database
  queries, error tracking, the trace list) start their queries only once the overview has
  answered (or after 10 seconds) and they are scrolled into view. They used to start with the
  top of the page, because the page is short until its charts draw.
* the change flags look for new error types over the window and the 6 hours before it, instead
  of the day before it; a long window still compares its last day with the day before.
* the pods section reads one TraceQL range query (a histogram by pod, version and status)
  instead of three.
* the latency distribution comes from the overview's span metrics whenever the page reads span
  metrics.

### Features

* the span-metric summary charts draw the same time last week again (dashed requests and errors
  lines, a dashed p95 line), from a separate request sent after the overview has answered
  (`GET /services/{namespace}/{service}/last-week`), bucket for bucket with this week's.

## 0.35.0

### Performance

* the Backend tab and the endpoint page read span metrics at every window from 5 minutes up, not
  only past 6 hours, when the metrics store takes the `anchored` range modifier (Prometheus 3's
  extended range selectors; Mimir enables them per tenant). `increase(...[step] anchored)` counts
  exactly what each step holds, so the steps add up to the window's total, in steps down to a
  minute (a minute up to an hour, 6 minutes over 6 hours, 30 over a day). The summary, endpoint
  and deployment charts are drawn from the overview's span-metric timeline, so a short window no
  longer sends about 15 TraceQL metrics queries, each reading every span in the window. Long
  windows read anchored too. Without `anchored` nothing changes.
* the change flags read deploys from span metrics for short windows too, instead of a TraceQL
  query by version over the window and the day before it (12-13s on a busy service).
* span-metric reads stop 30 seconds before now, where the metrics are complete; rates are over
  the time counted.

### Changes

* short windows no longer draw the dashed "same time last week" lines on the summary charts
  (long windows never had them); the week-over-week change above the charts stays.

## 0.34.2

### Bug Fixes

* the backend works when Grafana serves HTTPS itself (`server.protocol` https or h2). It called
  Grafana on `http://localhost` regardless, so every page said Tempo did not answer. It now uses
  https when Grafana's port speaks TLS, without verifying the certificate on loopback only;
  `[plugin.nais-apm-app] internal_grafana_url` sets the address explicitly.

## 0.34.1

### Bug Fixes

* over a window longer than 6 hours, the endpoint page's call-time chart shows the endpoint's
  own calls out (each one's share of its request time, from its traces over the part of the
  window they cover), not every call the whole service makes. Span metrics cannot tell which
  calls happen inside an endpoint's requests, so the chart listed hosts only another endpoint
  or a background job calls.

## 0.34.0

### Features

* the trace lists on the Backend tab and the endpoint page sort by any column (date, endpoint,
  duration, method, status, calls, error), from the mouse or the keyboard, and keep the sort in
  the URL so Back returns to it. A Newest/Slowest switch next to All/Errors lists the slowest
  requests in the window, not the slowest of the newest few: the search starts at the window's
  p99, steps down to p95 and p90 when too few requests are that slow, and raises its bound until
  one search returns them all. Over a long window both lists cover its last 24 hours, and the
  list says so.

### Bug Fixes

* profiles open on the runtime's own CPU profile again (Node's wall time, which names the
  code), not on an eBPF profiler's `process_cpu`, which every service gets once one runs and
  which shows only native work. This applies to the Profiling tab, code hotspots and the AI
  debugger's profile tool. A type you pick yourself still sticks.

### Performance

* the newest trace list runs its two Tempo searches (the requests, and their calls for the
  latency breakdown) at once, so it waits for the slower one instead of both in turn.

## 0.33.0

### Features

* windows over 6 hours read span metrics instead of TraceQL: the service overview, the endpoint
  page and their charts answer for up to the metrics store's retention in about a second once
  cached, instead of timing out or stopping at the trace retention. The charts come with the
  numbers and send no queries of their own. Error details, the span summary, an endpoint's
  callers and calls out, pods, profiles and the trace lists cover the window's last 24 hours,
  and the page says so. Versions and errors by HTTP status say from when span metrics carry
  them.
* code hotspots and the Profiling tab point at the eBPF CPU profile when a wall profile shows
  native work as one frame, and so does the AI debugger.

### Bug Fixes

* the "% of time spent" chart is a 5-bucket rolling share weighted by traffic, so it no longer
  jumps between 0% and 100% on quiet endpoints.
* change flags no longer compare with last week when span metrics cover only part of it, and
  find deploys on long windows.
* the deployment comparison no longer fails with "metrics query time range exceeds the maximum
  allowed duration".
* errors from the backend show their message instead of "[object Object]".

## 0.32.0

### Features

* the Backend tab opens with a row of findings when something changed: p95 or errors far off
  the same hours last week, errors up since a deploy, an endpoint that got much slower, a new
  error type. Each opens what shows it: the endpoint, the deploy's comparison, or the chart or
  error section. A quiet service shows nothing.
* the Deployments table compares each version's deploy: requests, error rate and p50/p95/p99
  before and after it (15m to 24h on each side), the version's share of the traffic, the
  endpoints that got worse or better, and error types new after it.
* the summary charts show the same time last week as a dashed line and deploys as markers.
* requests per pod (requests, errors, p50/p95/p99, version) and a latency histogram with
  p50/p95/p99 marked, on the service and endpoint pages.
* runtime and container charts over time with deploy markers: event loop, GC, heap, CPU,
  throttling, memory, restarts and OOM kills, replicas.
* the slowest database queries, counted from every database span, with values replaced by `?`.
* error tracking: errors grouped by exception type and stack trace (V8, JVM, .NET, Python, Ruby
  and Go), with count and trend, first and last seen, the versions they ran on, and whether
  they are new since the latest deploy.
* code hotspots from continuous profiles, and a Profile button on traces.
* "Explain this" on charts asks the AI debugger what the chart shows and why.
* the AI investigation gets runtime_timeline, what_changed, deployment_compare,
  database_queries, error_groups and profile_hotspots.

### Performance

* the lower sections of the Backend tab load when scrolled to, so they no longer compete with
  the summary for the trace backend.
* the service overview no longer runs the error-group queries: the errors section has its own.

### Bug Fixes

* the SLO panel reads the error budget in daily steps that the query cache keeps, instead of
  one uncached 30-day query that held up other panels, and says how many days it covers.

## 0.31.0

### Features

* the Backend tab opens with the whole service on one page, like an APM service page: summary
  numbers and charts (requests and errors, errors by status code, latency percentiles and max,
  % of time spent in each database, cache, HTTP host or queue), every endpoint in a table that
  sorts by any column (requests, total time, p50/p95/p99, errors, error rate) and searches,
  with the five busiest charted, deployed versions, a dependency map with callers and calls, a
  trace scatter with the newest requests and their latency breakdown, and error groups per
  endpoint. All of it counts every span (TraceQL metrics). The span-metrics operation tables and
  the runtime and container section, now open by default, follow below.
* the AI investigation gets the same numbers as tools: service_overview, endpoint_detail,
  dependency_detail and traceql_metrics. When Tempo does not answer some of the queries, the
  tools say which numbers are missing instead of reporting them as 0.

### Bug Fixes

* the Server tab's operation tables sort by any column (error rate, p50, p95…): the sort
  column and direction were two URL updates and the second undid the first. The search box
  keeps its text for the same reason.
* Back on the endpoint page returns to the tab it was opened from, with its tables' sort,
  search and page.
* the endpoint and service pages say when Tempo left some numbers out or the load failed,
  instead of showing 0 or the previous window's numbers, and a partial answer is not cached.
* a request's latency breakdown counts only the calls made during that request.

## 0.30.1

### Bug Fixes

* endpoint and dependency charts name their series right ("Requests" and "Errors", the max
  latency line) and the endpoint's "% of time spent" chart has data.
* the endpoint's newest requests show their calls and latency breakdown (the search asked
  Tempo for more spans per set than it allows).
* the endpoint's dependency map keeps its size on wide screens, and sections show that they
  are loading.
* the dependency header counts every call when trace data is there, and an error type that
  is a status code is not shown twice.

## 0.30.0

### Features

* the dependency page charts every call to the dependency from trace data when Tempo has it:
  requests and errors, errors by type, latency percentiles and max, total time spent per
  calling service, the busiest operations per caller (requests, total time, p95, error rate),
  error groups with their newest message and trace, and a call scatter with the newest calls.

### Bug Fixes

* the endpoint page keeps a version's or error's first-seen time when it falls on the first
  bucket of the window.

## 0.29.0

### Features

* an endpoint page for each inbound endpoint and message consumer, opened from the Server tab:
  requests and errors, errors by status code, latency percentiles and max, the share of time
  spent in each database, cache, HTTP host or queue it calls, callers and calls on a dependency
  map, per-version charts and table, error groups with their newest message and trace, a span
  summary, a sampled trace scatter, and the newest requests with a latency breakdown each.
  Everything but the scatter and the request list is computed from every span (TraceQL metrics),
  so Tempo's local-blocks processor needs `filter_server_spans: false` and `flush_to_storage: true`.

## 0.28.0

### Features

* merged upstream nais-apm-app 0.27.2. The trace drawer is upstream now; this fork keeps its Loki
  label override for the drawer's logs.
* the service overview charts two custom metrics you pick and remembers them per service (upstream).

### Bug Fixes

* trace links open in a new tab on a modifier- or middle-click instead of the drawer (upstream).
* trace drawer links keep Grafana's sub-path, and exemplars with no datasource link open the
  drawer too (upstream).
* log lines link to their trace from a lowercase `traceid` label and from JSON or legacy log
  labels (upstream).
* the drawer's **Logs** tab hides "Open trace" links to the trace that is already open (upstream).
* a page opened with Unix-millisecond `from`/`to` in its URL shows the right range, and an
  invalid range falls back to the last hour instead of breaking the Traces tab (upstream).
* alert template descriptions are clearer (upstream).

## 0.27.3

### Bug Fixes

* the trace drawer's logs find a trace ID whatever its case, and a logs query split over several
  frames is counted as one when checking the 1,000-line limit.

## 0.27.2

### Bug Fixes

* a log line links to its trace from its labels (parsed fields and structured metadata), so the
  link works in the Logs tab, which shows each line's message rather than the raw line.
* the trace drawer's logs keep service names with `+`, brackets or non-ASCII text, and every
  selected environment, instead of silently dropping them; a 64-bit (B3) trace ID logged as
  16 characters is found too.
* only Tempo's own "trace not found" counts as a missing trace; a missing datasource is shown as
  an error.
* the trace shows again when the Logs tab goes away while selected, and a logs query that hits
  its 1,000-line limit says so, with a link to all lines in Explore.

## 0.27.1

### Bug Fixes

* the trace drawer's **Logs** tab waits for the trace instead of searching the page's whole
  range, and also finds log lines that carry the trace ID only in Loki's `trace_id`
  structured metadata, as OTLP logs do.
* a failed trace lookup shows its error; "Trace not found" is only for a trace Tempo does not
  have.
* without a configured environment label, the built-in one keeps a shared Loki scoped to the
  selected environment in the drawer's logs, as in the Logs tab.
* a Ctrl/Cmd-click on a trace link opens the page as it is now, not as it was when the data
  loaded; span-reference links inside a trace open in a new tab on a Ctrl/Cmd-click too.
* the drawer opens whenever there is a Tempo, even when the default one is down, and its Logs
  tab follows the environment's own Loki.

## 0.27.0

### Features

* a trace opens in a side drawer over the page instead of in Explore: the trace view (waterfall,
  span details, critical path and span filters) and a **Logs** tab with the trace's log lines
  from every service in it, oldest first. The drawer opens from the Traces tab (a trace, or a
  span to focus it), from chart exemplars, from a log line's trace link, from the Database
  tab's trace links and from a server exception's trace. It is URL state (`traceId`,
  `spanId`): Back closes it, a reload keeps it, a copied link opens it again, and a new-tab
  click opens it in a new tab. "Open in Explore" is one click away.

### Bug Fixes

* exemplar links use the environment-resolved Tempo. The override that was meant to do it never
  applied: exemplars arrive as annotations, which field overrides do not reach, and a field's
  datasource links cannot be replaced by an override, only added to.

### Upstream

* merges nais-apm-app 0.25.9 to 0.26.0: alert readiness that follows the service alert rules,
  refreshed alert templates, and the plugin service account's access to its own settings.

## 0.26.0

### Features

* an **Investigate** button on each service runs an AI investigation through the Anthropic
  API: the model reads the service's metrics, logs and traces with read-only queries through
  Grafana's datasource proxy, streams its progress, and writes up what is wrong and why. Off
  unless `secureJsonData.anthropicApiKey` is set; Editors and Admins only.

### Upstream

* merges nais-apm-app 0.25.0 to 0.25.8, including: authenticated proxy calls reject redirects,
  log filtering when environments share one Loki, low-traffic services across the selected
  range, the browser-volume environment filter, alert routing fixes, and a lighter service
  inventory query.

## 0.24.14

### Bug Fixes

* the Jobs page opens a job's logs filtered on the Kubernetes namespace label that pod log
  streams carry, not the span-metric service namespace, which matched nothing. The range is
  the window around the job's last run, so a daily or weekly job's output is in view.

## 0.24.13

### Bug Fixes

* the error budget on the overview uses the label overrides from the app config, as the
  charts beside it do. With the built-in names it matched no series where span metrics carry
  other labels, and showed "Not enough data" for every service.

## 0.24.12

### Bug Fixes

* the Logs tab matches the environment on the label set in the app config, as the Frontend
  tab does. It used the built-in `k8s_cluster_name`, so on a Loki that labels streams by
  another name the logs, volume, pod list and drilldown link were all empty.

## 0.24.11

### Bug Fixes

* "Open in Logs Drilldown" filters on what the Logs tab filters on: the service and, for a
  Loki shared by several environments, the environment. It used to add a `service_namespace`
  filter, which matched nothing where log streams do not carry that label.

## 0.24.10

### Bug Fixes

* a recording narrower than the frame is centred. The player scales a recording down to the
  frame but never up, so one recorded in a narrower window sat against the left edge.

## 0.24.9

### Bug Fixes

* the replay follows the session's viewport. A session spans page loads and window resizes,
  and the player sized and scaled the frame to the first page only, so a later narrower page
  filled part of the frame and left the rest blank, and a wider one was clipped.
* a quiet app keeps its Frontend tab and its browser-telemetry check. Alloy drops an idle
  `loki.process` series after `max_idle_duration` (5m by default), and a histogram series born
  with its only observation shows no `increase()`, so minutes after the last visit to a
  low-traffic app both said no browser telemetry was found. Both now look for the LCP
  histogram over the tab's 6h window.

## 0.24.8

### Bug Fixes

* replays are drawn in the frame. rrweb-player's stylesheet offsets `.replayer-wrapper` by
  `left: 50%; top: 50%`, which only its own Svelte player cancels; this player scales the stage
  instead, so every replay was drawn half a frame right and down and mostly clipped.

## 0.24.7

### Bug Fixes

* the trace breakdown offers `http.response.status_code`. OpenTelemetry SDKs on semconv 1.23 or
  later stop sending `http.status_code`, so services instrumented with them had no HTTP status
  breakdown at all; both names are offered and the per-service probe keeps the one with data.
* the Logs tab finds pods under `pod` as well as `k8s_pod_name`. Alloy and Promtail Kubernetes
  discovery name the pod `pod`, so the pod picker stayed empty and a pod filter matched nothing
  for services shipped that way.

## 0.24.6

### Features

* the player says so when a session will play back unstyled. A `<link rel="stylesheet">` left
  in the snapshot is a cross-origin request at playback time, and against an access-proxied
  app it is answered with a redirect to a login page - reported as a CORS failure, leaving a
  replay of unstyled HTML and no explanation. The fix belongs in the recorder
  (`inlineStylesheet`), which cannot cover genuinely third-party CSS, so the notice stays
  useful rather than being a stopgap.

## 0.24.5

### Bug Fixes

* log queries and Logs Drilldown links use a LOKI service label again. `serviceNameLabel`
  names a service in Prometheus span metrics; a pipeline can emit `service` there while its
  log streams carry `service_name`, and overriding the metrics label was silently repointing
  every log query and deep link at a label Loki does not have. Loki now has its own
  `logsServiceNameLabel`, defaulting to `service_name`.
* the Loki readiness badge falls back to a `query_range` probe when `index/stats` reports
  nothing. That endpoint answers from index metadata and can return zero streams for a
  service whose logs are plainly queryable, which showed as "Logs in Loki" missing for every
  service. A probe that cannot run is now logged at WARN rather than DEBUG: a silent false
  is indistinguishable from a real absence of logs.
* `environment` is no longer carried across navigation. One link that happened to know an
  environment pinned that filter on every page after it, with nothing showing where the
  value came from. Links that need one still pass it explicitly.

## 0.24.4

### Bug Fixes

* the replay player no longer goes through @grafana/rrweb-player. That wrapper renders its
  shell and stops: `.rr-player` with an EMPTY `.rr-player__frame`, no controller, no iframe
  and no exception, because its controller is gated on an internal `replayer` variable that
  is never assigned. Reproduced outside the browser against a real 124-event session, where
  `new Replayer(events, {root})` built a working wrapper from the same events. The Replayer
  is now driven directly, with play/pause, a scrubber and a speed control, and the recorded
  viewport is scaled to fit rather than overflowing.

## 0.24.3

### Bug Fixes

* the session-replay player is no longer mounted inside a table cell. rrweb sizes its canvas
  from the container's clientWidth at mount and never re-measures, so a cell-width container
  produced an empty white rr-player__frame with the replay playing inside it at a few pixels
  across. The player now renders full width below the list, and selecting a row loads it in
  one click rather than two.
* replay events are de-duplicated on the whole event rather than on timestamp+type. A burst
  of DOM mutations routinely puts several distinct type-3 events on one millisecond, and
  collapsing those dropped real changes - the replay played back a page that never updated.

## 0.24.2

### Features

* the Profiling tab asks the datasource which profile types the SERVICE has, instead of
  offering a hardcoded Go-flavoured list. Node pushes `wall` where Go pushes `process_cpu`,
  and spells its memory type differently, so every entry in that list missed and the tab
  rendered empty for every non-Go service - including on its default selection.
* a session-replay list on the Frontend tab. Replay was reachable only from an exception
  drawer, which leaves every session recorded by a continuously-recording SDK with no way
  to be opened. Rows reuse the existing player and fetch path.

## 0.24.1

### Features

* read session replays recorded by the upstream Grafana Faro SDK, not only @nais/apm's
  chunked format. `@grafana/faro-instrumentation-replay` writes one rrweb event per line
  under `faro.session_recording.event` with the event as plain JSON in `event_data_event`;
  those are now ordered by rrweb timestamp and played like any other session. Chunks still
  win when a session has them, so the @nais/apm path is unchanged.

### Bug Fixes

* parseLogfmt no longer truncates a quoted value at its first escaped quote. Any field whose
  value is quoted text or JSON lost everything after that point, which made replay events
  undecodable and cut exception messages short.

## [0.27.2](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.27.1...nais-apm-app-v0.27.2) (2026-11-23)


### Bug Fixes

* handle Console trace timestamps and show recent traces ([#268](https://github.com/nais/grafana-apm-app/issues/268)) ([d66ab31](https://github.com/nais/grafana-apm-app/commit/d66ab31874a6e8cf334d97eb102219953b9b39ae))

## [0.27.1](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.27.0...nais-apm-app-v0.27.1) (2026-11-20)


### Bug Fixes

* hide redundant trace links in drawer logs ([#262](https://github.com/nais/grafana-apm-app/issues/262)) ([7466ac1](https://github.com/nais/grafana-apm-app/commit/7466ac1aab792fbb9c341735411b33407e014c31))
* map service labels in local Tempo log links ([#263](https://github.com/nais/grafana-apm-app/issues/263)) ([d1215ed](https://github.com/nais/grafana-apm-app/commit/d1215ed260ee309f2e7f2f7fc2640c12f158c69b))

## [0.27.0](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.26.4...nais-apm-app-v0.27.0) (2026-11-20)


### Features

* open traces in a side drawer instead of Explore ([#260](https://github.com/nais/grafana-apm-app/issues/260)) ([03c6e12](https://github.com/nais/grafana-apm-app/commit/03c6e126d37ff5a79a5a815b6270bb5caa7ea2f2))

## [0.26.4](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.26.3...nais-apm-app-v0.26.4) (2026-11-19)


### Bug Fixes

* use repository variable instead of secret for plugin signing URLs ([#258](https://github.com/nais/grafana-apm-app/issues/258)) ([234ccd3](https://github.com/nais/grafana-apm-app/commit/234ccd323260718de3f766c1a20bb9ecee843cab))

## [0.26.3](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.26.2...nais-apm-app-v0.26.3) (2026-11-18)


### Bug Fixes

* allow plugin signing for Novari and Ldir ([#255](https://github.com/nais/grafana-apm-app/issues/255)) ([b3ac825](https://github.com/nais/grafana-apm-app/commit/b3ac8259bf18e4bda35535922cb60b9aac78c9fc))

## [0.26.2](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.26.1...nais-apm-app-v0.26.2) (2026-11-17)


### Features

* choose custom metrics to chart on service overview ([b0b7e11](https://github.com/nais/grafana-apm-app/commit/b0b7e1107b5be44b9f79845712feea6093629b98))

## [0.26.1](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.26.0...nais-apm-app-v0.26.1) (2026-11-16)


### Bug Fixes

* clarify alert template descriptions ([#249](https://github.com/nais/grafana-apm-app/issues/249)) ([29df852](https://github.com/nais/grafana-apm-app/commit/29df852acd78480386bcc3002c1e78478f3de3fc))

## [0.26.0](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.10...nais-apm-app-v0.26.0) (2026-11-13)


### Features

* refresh alert templates ([#246](https://github.com/nais/grafana-apm-app/issues/246)) ([f024d9f](https://github.com/nais/grafana-apm-app/commit/f024d9fd3178a6bb8f91faa99df7912922a9a17f))

## [0.25.10](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.9...nais-apm-app-v0.25.10) (2026-11-12)


### Bug Fixes

* grant service account access to own plugin settings ([#244](https://github.com/nais/grafana-apm-app/issues/244)) ([4484f19](https://github.com/nais/grafana-apm-app/commit/4484f19e6f189ffd0337563859d2b9dcb80f32e9))

## [0.25.9](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.8...nais-apm-app-v0.25.9) (2026-11-12)


### Bug Fixes

* align alert readiness with service alert rules ([#242](https://github.com/nais/grafana-apm-app/issues/242)) ([133a58b](https://github.com/nais/grafana-apm-app/commit/133a58bcaee96af61f9c9ee971f3a2001f8ae865))

## [0.25.8](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.7...nais-apm-app-v0.25.8) (2026-11-04)


### Bug Fixes

* hide Grafana links for Mimir alert rules ([#238](https://github.com/nais/grafana-apm-app/issues/238)) ([7849183](https://github.com/nais/grafana-apm-app/commit/7849183e4f1180fae0d359b8bcd629657e2d1852))

## [0.25.7](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.6...nais-apm-app-v0.25.7) (2026-11-04)


### Bug Fixes

* grant plugin access to alert rules and datasource metadata ([#235](https://github.com/nais/grafana-apm-app/issues/235)) ([e1eb73d](https://github.com/nais/grafana-apm-app/commit/e1eb73db3f42469813e3fbb1ac9c12f2433401b2))

## [0.25.6](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.5...nais-apm-app-v0.25.6) (2026-11-03)


### Bug Fixes

* match alert team folders case-sensitively ([#234](https://github.com/nais/grafana-apm-app/issues/234)) ([f832296](https://github.com/nais/grafana-apm-app/commit/f832296839348135e93ab5ff3b667b475f294a2a))
* **queries:** block authenticated proxy redirects ([#229](https://github.com/nais/grafana-apm-app/issues/229)) ([19bca14](https://github.com/nais/grafana-apm-app/commit/19bca14e986bfdac28ed2dd04bec5737fca56cb0))

## [0.25.5](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.4...nais-apm-app-v0.25.5) (2026-11-02)


### Bug Fixes

* preselect team folder for new alert rules ([#216](https://github.com/nais/grafana-apm-app/issues/216)) ([1521dce](https://github.com/nais/grafana-apm-app/commit/1521dce4a333b0deba4361e15dcdb8b1a1d1deb5))
* update Node.js version for plugin signing to 24.5.0 ([#212](https://github.com/nais/grafana-apm-app/issues/212)) ([a86287d](https://github.com/nais/grafana-apm-app/commit/a86287df0be3f1f98e227b108e9d3810f1a2833a))

## [0.25.4](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.3...nais-apm-app-v0.25.4) (2026-11-01)


### Bug Fixes

* correct alert routing and severity labels ([#211](https://github.com/nais/grafana-apm-app/issues/211)) ([7997e94](https://github.com/nais/grafana-apm-app/commit/7997e94bc5c1aa1f734607730500750a61a44ae2))
* parse namespace from double-slash ruler group paths ([#207](https://github.com/nais/grafana-apm-app/issues/207)) ([48d5adc](https://github.com/nais/grafana-apm-app/commit/48d5adc8dbfb328639e57798c7f635b0318e7d17))
* security bumps and base URL allowlist ([#210](https://github.com/nais/grafana-apm-app/issues/210)) ([80dc79b](https://github.com/nais/grafana-apm-app/commit/80dc79b4a12fee86f0c435905c3721525b264fce))

## [0.25.3](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.2...nais-apm-app-v0.25.3) (2026-10-15)


### Performance Improvements

* reduce service inventory query load ([#202](https://github.com/nais/grafana-apm-app/issues/202)) ([3118680](https://github.com/nais/grafana-apm-app/commit/3118680c44081c18300c119217d0d8f673ecd03d))

## [0.25.2](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.1...nais-apm-app-v0.25.2) (2026-10-14)


### Bug Fixes

* clarify release commit titles ([#200](https://github.com/nais/grafana-apm-app/issues/200)) ([509c644](https://github.com/nais/grafana-apm-app/commit/509c644b435b66066d8a96e02d335f10199cc6d8))

## [0.25.1](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.25.0...nais-apm-app-v0.25.1) (2026-10-12)


### Bug Fixes

* filter logs when environments share Loki ([#195](https://github.com/nais/grafana-apm-app/issues/195)) ([fde59fb](https://github.com/nais/grafana-apm-app/commit/fde59fbc6ade98b35a49a0dc7d8fd653bcb0eba5))

## [0.25.0](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.24.0...nais-apm-app-v0.25.0) (2026-09-25)


### Features

* **alerts:** new issues → Slack via a copy-pasteable PrometheusRule ([#177](https://github.com/nais/grafana-apm-app/issues/177)) ([257c88c](https://github.com/nais/grafana-apm-app/commit/257c88cfaa7e34b8d447a0e99d9b1ed134544e02))
* **scorecard:** make every failing readiness check one click to fix ([#176](https://github.com/nais/grafana-apm-app/issues/176)) ([7abe3ad](https://github.com/nais/grafana-apm-app/commit/7abe3ad4db8cd0540f2f8cf97b0c09b6e0cad11d))


### Bug Fixes

* **build:** drop tsconfig baseUrl ahead of the TypeScript 7 bump ([#179](https://github.com/nais/grafana-apm-app/issues/179)) ([a6399fc](https://github.com/nais/grafana-apm-app/commit/a6399fc045519cb992cd6ceb751c01c5c8ebffc5))
* **deps:** pin transitive dependencies flagged by Dependabot ([#178](https://github.com/nais/grafana-apm-app/issues/178)) ([8cfbc1f](https://github.com/nais/grafana-apm-app/commit/8cfbc1f34881815ca30423c831160215c58639aa))
* show low-traffic services across selected time range ([#193](https://github.com/nais/grafana-apm-app/issues/193)) ([64d1735](https://github.com/nais/grafana-apm-app/commit/64d17355a5041a00950e3a0d2e09ada8d298a8e9))

## [0.24.0](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.23.1...nais-apm-app-v0.24.0) (2026-09-05)


### Features

* **naissync:** prune stale deploy annotations ([#173](https://github.com/nais/grafana-apm-app/issues/173)) ([dba7c66](https://github.com/nais/grafana-apm-app/commit/dba7c66c526daed24e5d4ea2697eb1c0890a5e47)), closes [#128](https://github.com/nais/grafana-apm-app/issues/128)


### Bug Fixes

* **issues:** collapse stdout copy of an OTLP-exported exception ([#171](https://github.com/nais/grafana-apm-app/issues/171)) ([1c3bab0](https://github.com/nais/grafana-apm-app/commit/1c3bab0068b39ed8056368def5619ad93ca876eb))

## [0.23.1](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.23.0...nais-apm-app-v0.23.1) (2026-09-05)


### Bug Fixes

* **issues:** anchor the server-occurrence scan so drawer details match the list ([#157](https://github.com/nais/grafana-apm-app/issues/157)) ([0bade9b](https://github.com/nais/grafana-apm-app/commit/0bade9b7cd886489955439a32f8c820a080a0b99))
* **test:** dedupe react-router so grafana-ui links see the test Router ([#169](https://github.com/nais/grafana-apm-app/issues/169)) ([6c8eb0f](https://github.com/nais/grafana-apm-app/commit/6c8eb0fc9512d91aee07973d6be5ade294301a81))

## [0.23.0](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.22.1...nais-apm-app-v0.23.0) (2026-08-03)


### Features

* **seed:** deterministic synthetic Faro telemetry generator ([#135](https://github.com/nais/grafana-apm-app/issues/135)) ([dcf3c97](https://github.com/nais/grafana-apm-app/commit/dcf3c97c6472ccc62db13929b4395bdae5a98961))


### Bug Fixes

* **build:** migrate TypeScript config for version 7 ([#155](https://github.com/nais/grafana-apm-app/issues/155)) ([fa27c8d](https://github.com/nais/grafana-apm-app/commit/fa27c8dfdd98695571f966f99186f81e7b1304ff))
* **grafana:** support Grafana 13 local development ([#152](https://github.com/nais/grafana-apm-app/issues/152)) ([dbd7dc3](https://github.com/nais/grafana-apm-app/commit/dbd7dc32df12074d9f1e5f485c544fbfaaac3a93))
* **scorecard:** mark browser telemetry not-applicable for pure backends ([#142](https://github.com/nais/grafana-apm-app/issues/142)) ([60db992](https://github.com/nais/grafana-apm-app/commit/60db992580c621ce1a3160f743e9c08efdf338c5))

## [0.22.1](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.22.0...nais-apm-app-v0.22.1) (2026-07-07)


### Documentation

* **adr:** backend stack traces via OpenTelemetry, not log-pipeline merging ([#129](https://github.com/nais/grafana-apm-app/issues/129)) ([e1c20dd](https://github.com/nais/grafana-apm-app/commit/e1c20ddc1bd0c80272f66005caee883a2deb980f))

## [0.22.0](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.21.0...nais-apm-app-v0.22.0) (2026-07-06)


### Features

* **database:** Phase 2 — Top queries (normalized, Tempo-sourced) ([#119](https://github.com/nais/grafana-apm-app/issues/119)) ([#124](https://github.com/nais/grafana-apm-app/issues/124)) ([a6c427d](https://github.com/nais/grafana-apm-app/commit/a6c427d2d10e53802ab99fef75da5688d4b248d5))
* **issues:** richer context for backend log occurrences ([#118](https://github.com/nais/grafana-apm-app/issues/118)) ([b77673b](https://github.com/nais/grafana-apm-app/commit/b77673bf6c8c4e0438fc7fd81b13e731ac0f100d))

## [0.21.0](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.20.2...nais-apm-app-v0.21.0) (2026-07-05)


### Features

* **alerting:** harden defaults= contract ([#77](https://github.com/nais/grafana-apm-app/issues/77)) + surface firing state ([#33](https://github.com/nais/grafana-apm-app/issues/33) Phase 1) ([#104](https://github.com/nais/grafana-apm-app/issues/104)) ([85b6a88](https://github.com/nais/grafana-apm-app/commit/85b6a88589913a8e617f12c051c9a8bd1b0db95d))
* **alerts:** read-only firing-alert detail drawer ([#32](https://github.com/nais/grafana-apm-app/issues/32)) ([#110](https://github.com/nais/grafana-apm-app/issues/110)) ([2996d1e](https://github.com/nais/grafana-apm-app/commit/2996d1eaaa734606a1ad6544d1840aa047d7588c))
* **frontend:** detect minified stacks + source-map doctor ([#60](https://github.com/nais/grafana-apm-app/issues/60)) ([#103](https://github.com/nais/grafana-apm-app/issues/103)) ([c402ffa](https://github.com/nais/grafana-apm-app/commit/c402ffa248f496f1a4cbcde688352cc14c2f95cc))
* **issues:** server-issue drawer parity — open the exception drawer for backend errors ([#84](https://github.com/nais/grafana-apm-app/issues/84) Phase 1) ([#93](https://github.com/nais/grafana-apm-app/issues/93)) ([458950a](https://github.com/nais/grafana-apm-app/commit/458950a34d0d3e5512781fb17359ef3d244eb0f2))


### Bug Fixes

* **queries:** close CodeQL request-forgery finding in GetAlertRules ([#102](https://github.com/nais/grafana-apm-app/issues/102)) ([20227bd](https://github.com/nais/grafana-apm-app/commit/20227bd86f147fe0c6290e69e986f027743d67af))

## [0.20.2](https://github.com/nais/grafana-apm-app/compare/nais-apm-app-v0.20.1...nais-apm-app-v0.20.2) (2026-07-05)


### Bug Fixes

* **config:** allow clearing the service account token + de-bloat the page ([#92](https://github.com/nais/grafana-apm-app/issues/92)) ([b6afbc2](https://github.com/nais/grafana-apm-app/commit/b6afbc2fd57a5cde9824a3a96b1e36e4e631aba1))

## 0.20.1 — "Legend" patch (2026-07-05)

### Fixes

- **Triage state failed with 502 in production** — the plugin's `iam.permissions` (plugin.json) declared only `datasources:query`, so Grafana's auto-provisioned managed service account had no access to the annotations API that triage reads/writes. Added `annotations:read`/`create`/`write`. Also unblocks deploy-marker annotations, which use the same service account.
- **Logs tab failed to render on issue deep-links** — a search term containing a regex metacharacter (e.g. `[` from an Issues-table "view logs" link) was regex-escaped but not string-escaped, producing an invalid `\[` LogQL string escape that Loki rejected. `LogsTab` now applies `escapeQueryString` around the regex, matching the Traces tab.

## 0.20.0 — "Legend" (2026-07-05)

### Features

- **Fingerprint-grouped exceptions** — Top Exceptions now groups by a stable, versioned fingerprint computed in the backend (exception type + normalized message) instead of the raw per-message Alloy hash: one logical error is one row even when messages carry UUIDs, URLs, or timestamps, with a "merged ×N" badge showing how many raw hashes combined. The Exception Drawer opens via a shareable `issueId` and aggregates occurrences across all member hashes; legacy `exceptionHash` links keep working. (#62)
- **Frontend tab follows the page time range** — The Frontend tab's panels were pinned to a hardcoded last-1h window; they now honor the shared `from`/`to` URL range like every other tab.
- **Top Exceptions promoted to a full-width row** — The issues table now sits directly under the health stats with the full page width, each row showing a share-of-total bar; Exception Types moved down beside the browser panels. Long issue lists paginate 10 rows at a time, and the backend caps the payload at the top 100 groups.
- **Deploy markers on charts** — RED and Frontend panels render deployment annotations (org annotations tagged `nais-apm:deploy`) as markers with version and workflow link in the tooltip; a reusable GitHub Action for writing them ships under `infra/actions`. (#64)
- **One-click alert rules** — "Create alert" in the Exception Drawer and "Alert on error rate" in the service header open Grafana's alert editor pre-filled with the right query (detected metric names, fingerprint-scoped exception spikes with a deep link back to the drawer, web-vitals degradation). Rules belong to the team, not the plugin. (#65)
- **Grafana Drilldown integration** — "Open in Logs Drilldown" from the Logs tab, and an "Open in Nais APM" link on Grafana's Explore toolbar that recognizes `service_name` in the current query.
- **Versions panel** — per-release sessions, adoption share, error-free rate, and exception counts under Top Exceptions, enriched with deploy timestamps from deploy annotations ("did this start with today's release?"). (#64)
- **Web-vitals attribution** — three new panels show the slowest LCP elements, INP interaction targets, and CLS layout-shift sources from the attribution data Faro v2 already ships.
- **Readable stack traces for console-captured exceptions** — The Exception Drawer now collapses runs of Faro SDK, vendored-dependency, and browser-native frames behind an expandable toggle and highlights the first in-app frame as the likely error origin. Exceptions captured via `console.error` get an explanatory badge: their stack shows the console call site, not where the error was thrown. Works retroactively on existing Loki data. (#66)
- **Grafana-managed alerts on the namespace page** — Namespace alert surfacing now merges Grafana unified-alerting rules (with a "Grafana alert" badge) alongside Mimir ruler rules, fetched in parallel and deduplicated by name. (#65)
- **Fuzzy service search** — The service inventory search matches partial, misspelled, and out-of-order tokens (e.g. `paymnt svc` finds `nais-payment-service`), ranked by relevance with exact prefix matches first. (#61)

- **Issue triage** — resolve, ignore, reopen, and assign exceptions, shared across all users and Grafana replicas via an append-only event log in org annotations (zero new infrastructure; the log is the audit history). The Top Exceptions list gains an Unresolved/All/Resolved/Ignored filter (default hides handled issues), per-user "mute for me", and a Regressed badge that bubbles resolved-but-recurring issues to the top after a newer deploy. The drawer gets a triage bar with assignee. (#57)
- **Automatic deploy annotations** — configure `naisApiUrl` + `naisApiToken` and the backend mirrors successful nais deployments as deploy markers, idempotently — no per-team CI step needed. (#64)
- **Unified Issues: backend errors join the list** — the Top Exceptions panel now also groups exceptions from the service's own backend logs (OTLP structured-metadata and JSON logstash shapes) through the same fingerprint pipeline, with browser/server source badges, a source filter, pod-impact counts, pre-filtered Logs deep links, and example-trace links via event-scope TraceQL (Tempo ≥ 2.6). Triage works identically for server issues. (#63)
- **Session replay & crash snapshots (opt-in)** — apps using `@nais/apm` can enable error-triggered session replay (`sessionReplay`) or lightweight masked DOM snapshots on crash (`screenshotOnError`); both default off, masked at capture time with a non-overridable privacy floor. The Exception Drawer plays recordings (seeked to just before the error) or shows the snapshot via a lazy-loaded player that non-replay users never download. (#58, #67)
- **Sessions explorer** — search sessions by user or id, see per-session error counts and metadata, and jump straight into the session's logs. (roadmap M5)
- **"New exceptions" alert template** — a fourth one-click alert rule fires per exception hash first seen in the last 30 minutes (7-day lookback, honest about its approximations in the alert text). (#65)

- **Dedicated Issues tab** — the unified triage surface (browser and server exceptions, releases, sessions) is now its own top-level tab; the Frontend tab is reordered vitals-first so each surface has a single clear job. (#69)
- **Database tab** — per-service query analytics and connection-pool health derived from database span metrics, verified across MongoDB, Oracle, and PostgreSQL apps; the empty states double as interim instrumentation docs. (#14)
- **Service health header** — the Overview page leads with an at-a-glance health signal and baseline deltas versus the previous period (a pragmatic stand-in for anomaly detection), in deploy-marker context. (#35)
- **Log patterns** — the Logs tab gains a Patterns view that clusters high-volume log lines via Loki's pattern ingester, plus a "new error patterns" card, to show the shape of an incident faster than scrolling raw logs.
- **Trace analytics** — TraceQL-metrics breakdowns group latency and error rate by span attribute ("which tag explains the p99") on Tempo instances that expose the metrics API.
- **Faceted issue search** — narrow the Issues list by app version, browser, or page; facet values are discovered from the data and offered as dropdowns, with a triage-status filter alongside. (M6)
- **Global time picker** — a single page-header time picker drives every tab and fleet page through the shared `from`/`to` URL params, replacing the per-tab pickers.
- **User feedback** — apps using `@nais/apm`'s feedback API stream user feedback to Loki; matching entries are joined to issues by fingerprint and shown inline in the Exception Drawer.
- **Custom application metrics** — zero-config auto-discovery surfaces app-defined metrics and Faro custom measurements without denylist maintenance. (#68)
- **Auto-refresh on inventory pages** — the non-Scene pages (service inventory, jobs, service map) now refresh on an interval like the Scene-based tabs. (#30)
- **SLO error budgets** — multi-window burn-rate alert-rule templates plus an error-budget panel on the Overview tab, computed from RED metrics — a self-hosted answer to cloud-only SLO tooling.
- **Profiling tab** — a capability-gated Pyroscope tab with span-to-profile links, shown only when a Pyroscope datasource is detected. (M7)
- **Service scorecards** — an observability-readiness score per service, enriched with ownership, runbook, and repository links from the nais Console API. (#73)
- **Jobs monitoring** — a cron / Naisjob inventory built from kube-state-metrics: schedules, last and next run, failure streaks, and one-click logs. (#74)
- **Global service map** — the fleet-wide service map returns with namespace clustering, replacing the all-services graph removed in 0.5.0. (#22)
- **In-plugin documentation links** — contextual links to the user docs and the `@nais/apm` SDK throughout the UI.

### Fixes

- **Session counts zeroed out on wide time ranges** — the distinct-sessions query exceeds Loki's series limit for chatty apps; it now retries over a narrowing recent window (labeled in the column header, e.g. "Sessions (last 5m)") and shows a dash instead of a misleading 0 when even that fails. Exception queries now use Grafana's `/api/ds/query` API instead of the deprecated datasource proxy.
- **Column sorting was dead while searching** — fuzzy-search relevance ranking silently overrode explicit column sorts; relevance is now only the default order during a search.

- **Infrequent dependencies missing from the service map** — The service-graph rate window now spans the full selected time range (floor 5m, cap 24h) instead of capping at 1h, so hourly batch jobs and cron-driven dependencies stay visible on wide dashboard ranges. (#36)
- **Status boards re-queried a frozen time window** — Auto-refresh on the Ops Status Board and namespace Status Board now re-resolves relative time ranges (`now-1h`) each tick instead of re-querying the window resolved at first page render forever.

- **Server issues matched real backend log shapes** — the unified Issues server side now recognizes the OTLP/semconv, JSON-body (logback/logstash, pino, slog), and unstructured plain-text log shapes seen in production, so backend exceptions actually appear instead of being silently missed; error-level lines with no titleable content surface as a single "Unparsed error logs" group rather than vanishing. (#63)
- **Connection-pool runtime metrics** — pool utilization now keys on the OTel `pool_name` label, fixing missing or merged pool rows on the Runtime tab.
- **Duplicated error panels removed** — the Overview and Frontend tabs no longer render the same error panel twice (IA review P4/P5).
- **Logs tab severity filter dropped plain-text logs** — filtering now matches Loki's `detected_level` structured metadata instead of parsing the log body as JSON, so non-JSON (plain-text, logfmt) logs are no longer silently excluded from the severity filter and volume panel.
- **Web Vitals enrichment now reports p75** (per the Core Web Vitals definition and matching the histogram panels) instead of the mean.

### Performance

- **Request coalescing and wider caching** — Concurrent cache misses for the same key (wallboards polling in lockstep) now share a single backend query fan-out; all read endpoints (health, operations, endpoints, runtime, dependencies, connected, graphql) are cached; capability probes are coalesced so cache expiry can't stampede detection queries; `/services` sparkline resolution is clamped server-side to ≤50 points per series and the inventory fetches sparklines for the visible page only; namespace service-graph queries are scoped to the namespace's services instead of fetching all fleet edges; label-values lookups are bounded to the request time range; the Exception Drawer's Loki queries use line prefilters and explicit time bounds. (#69)
- **Fewer redundant fetches** — Dependency detail no longer fetches fleet-wide sparkline series for its namespace lookup, and label-override settings no longer produce a fresh object per render (which cascaded into scene rebuilds and drawer refetch loops).

### Documentation

- **Development roadmap** — the milestone/track sequencing across the plugin, `@nais/apm` SDK, and platform tracks now lives in GitHub Milestones and roadmap tracking issue #91.
- **Stable URL contract** — `docs/url-contract.md` freezes the Exception Drawer deep-link parameters as a stable API for alert annotations and shared links, and now also documents the Issues/Database/Profiling tabs, the Jobs and Service Map fleet routes, the issue facet params, and the global header time range.
- **Resource API reference** — a documented, versioned resource API with a drift-proof OpenAPI spec. (#75)

## 0.13.4 (2026-07-01)

### Fixes

- **Exception Drawer Close Loop** — Solved a React state update race condition where closing the Exception Drawer would update parameters sequentially. Both the `exceptionHash` and `exceptionSessionId` query parameters are now deleted atomically in a single `setSearchParams` transaction, guaranteeing that the drawer closes immediately.

## 0.13.3 (2026-07-01)

### Fixes

- **Exception Drawer Close Loop** — Fixed an issue where closing the Exception Drawer caused it to instantly reopen. This was resolved by using React state refs inside the main occurrences loader to prevent changes to the active session ID query parameter from triggering full re-query loops.
- **Stable Session Sharing** — Added sync for `?exceptionSessionId` to the browser URL so that selected session timelines inside the drawer are fully stable and shareable.

## 0.13.2 (2026-07-01)

### Fixes

- **Production Plugin Config Crash** — Disabled Webpack code-splitting (chunk limit = 1) to bundle all pages and config components directly into `module.js`. This completely eliminates `ChunkLoadError` issues caused by missing or deleted chunk files (like `732.js`) in production deployments.

## 0.13.1 (2026-07-01)

### Fixes

- **Statically Linked Backend Binaries** — Statically compiled all Linux backend binaries with `CGO_ENABLED=0` to prevent execution failures (like `no such file or directory` or missing dynamic linker) inside minimal Alpine/Debian-slim Docker containers.
- **Dependency Security Fixes** — Upgraded `react-router-dom` to `6.30.4` to remediate the open redirect vulnerability (CVE-2026-40181).

## 0.13.0 (2026-07-01)

### Features

- **Session context switcher** — The Exception Drawer now allows developers to select different sessions (or occurrences) for the same exception hash directly from a Combobox dropdown. This dynamically updates both the metadata and the Session Timeline (breadcrumbs) in-place without losing context.
- **Custom event attribute rendering** — The Session Timeline now parses, extracts, and renders custom event attributes (e.g. from `faro.api.pushEvent`) formatted inline. Events with different attributes are no longer collapsed/deduplicated together to allow tracing distinct event progressions.

### Fixes

- **Console errors panel visibility** — Solved a gap where some console errors logged via Faro's console integration (captured as `kind="exception"` without a stack trace/hash) did not show up in the Top Exceptions table or the Console Errors panel. The panel query was expanded to match both `kind="log"` and `kind="exception"` console errors.
- **Duplicate event grouping** — Timeline breadcrumbs now group consecutive identical events in a row (e.g. repeated resource loads or console errors) and show a count badge (e.g. `(5x)`) to keep the history compact.

## 0.12.3 (2026-06-30)

### Features

- **Watchlist PromQL Performance Optimization** — Constrained queries for the Ops Status Board to only fetch services configured on the watchlist (including rate, error, latency, sparklines, and delta comparisons), preventing expensive cluster-wide Prometheus range queries.
- **UI Render Virtualization** — Limited the Ops Status Board service picker modal list to the top 100 entries to prevent browser stutter and rendering lag on large clusters.

### Fixes

- **React Key Collisions** — Switched service picker list elements to use unique compound keys (`${namespace}/${name}/${environment}`) to solve duplicate key warnings when services exist in multiple environments.
- **Misleading Empty State** — Hidden the "No services configured" empty state illustration if settings or watchlist loading fails with an error.
- **Attention Badge Accuracy** — Decoupled the attention badge calculation from the environment-filtered cards, ensuring critical issues are globally visible regardless of environment filters.
- **AppConfig Robustness** — Ensured `opsWatchlist` defaults to an empty array even if stored settings value is `null` or a non-array value.

## 0.12.2 (2026-06-04)

### Features

- **Inline ops service picker** — Ops Status Board can now add or remove monitored services directly from the dashboard with a Grafana modal, instead of forcing users into plugin configuration.

### Fixes

- **Watchlist diagnostics** — Ops watchlist fetch/save errors now surface a sanitized, contextual error message instead of a generic failure.
- **ServiceInventory test stability** — Reduced unnecessary async wrapping in the favorites toggle test to avoid flaky timing behavior in the full suite.

## 0.12.1 (2026-05-30)

### Fixes

- **Dependency vulnerabilities** — Patched js-cookie (CVE-2026-46625, HIGH), ws (memory disclosure), and qs (DoS) via pnpm overrides. Fixes Grafana plugin validator failure on release.

## 0.12.0 (2026-05-27)

### Features

- **Ops Status Board** — New cross-namespace monitoring page with curated watchlist, auto-rotating grid layout, and at-a-glance health indicators (error rate, latency P95, request rate). Designed for wall-mounted displays in team areas.
- **Shared ops watchlist** — Globally editable watchlist stored in plugin settings via a backend API endpoint. Any authenticated user can add/remove services without admin access. Backend uses service account token to update plugin jsonData on the user's behalf.
- **Centralized Loki support** — Cluster-scoped log queries for environments using a single centralized Loki instance instead of per-namespace datasources.

### Fixes

- **Watchlist security** — Preserve `secureJsonFields` when saving plugin settings to prevent wiping the service account token.
- **Watchlist concurrency** — Mutex-protected read-modify-write cycle prevents concurrent API calls from overwriting each other.
- **React concurrent mode safety** — Network calls moved out of state updater functions to avoid duplicate side effects.

## 0.11.0 (2026-05-19)

### Features

- **Ingress alias support** — Configurable hostname→service mapping makes on-prem (FSS) callers visible when they reach GCP services via nais ingress. For example, mapping `tilgangsmaskin.intern.nav.no → populasjonstilgangskontroll` reveals callers like oppgave and saf that were previously hidden. Backend expands caller queries with additional PromQL `or` clauses for each alias, and resolves aliased hostnames in the service map topology. Frontend adds a key-value editor in plugin settings for managing aliases.

## 0.10.1 (2026-05-07)

### Features

- **Label overrides for non-standard OTel pipelines** — Supports custom Prometheus label names (`serviceNameLabel`, `serviceNamespaceLabel`, `deploymentEnvLabel`) via plugin JSON config. Enables pipelines like Tempo's metrics generator (which emits `service` instead of `service_name`) to work without infrastructure-side relabeling. Both backend queries and frontend PromQL/LogQL are override-aware. Invalid label names are validated with regex and silently dropped. (PR #42, contributed by @m4r1u2)

### Fixes

- **CI fork PR permissions** — Fixed false-positive CI failures on pull requests from forks where the restricted `GITHUB_TOKEN` couldn't post PR comments.
- **Levitate compatibility check** — Changed to advisory mode to avoid blocking PRs on Grafana API type changes that don't affect runtime behavior.

## 0.10.0 (2026-05-06)

### Features

- **Health attention alerts** — Service overview shows an "Attention needed" section when operations or dependencies are degraded. Uses anomaly detection comparing current metrics against a previous period baseline, with both delta-based (2× increase) and absolute (≥5% error rate) thresholds.
- **Causality analysis** — When both operations and dependencies are degraded, the health alert indicates whether errors are likely cascading from downstream dependencies or appear internal. Uses volumetric comparison of dependency error volume against service error volume.
- **Per-page performance route grouping** — The Faro "Per-Page Performance" table now prefers `page_id` (from SDK's `generatePageId`) over raw `page_url` for grouping. Dynamic URL segments (e.g. `/sak/{id}/...`) are automatically normalized when the SDK provides route-level page IDs. Falls back to raw URL when `page_id` is absent. (Closes #41)

## 0.9.1 (2026-04-30)

### Fixes

- **Plugin metadata validation** — Fixed `extensions` field in plugin.json to use the object format (`addedLinks`) expected by Grafana's plugin validator, instead of the array format.

## 0.9.0 (2026-04-30)

### Features

- **Multi-hop service topology** — Explore service connections up to 3 hops deep with a depth control slider. BFS traversal from the focus service discovers transitive callers and dependencies.
- **Per-hop overflow collapsing** — Each hop level independently caps visible nodes (8 at hop 1, 6 at hop 2+), sorted by request rate. Overflow nodes are collapsed into "+N more" placeholders. Cascade hiding removes orphaned deeper nodes.
- **Hub detection and rate-weighted pruning** — Shared infrastructure nodes (e.g., Istio, Wonderwall) with 50+ connections are detected as hubs and displayed with a dashed purple border instead of expanding the full graph. Low-rate edges below 1% of parent rate are pruned to reduce noise.
- **Clickable graph nodes** — Clicking a node in the service topology graph navigates to its detail page. Service nodes go to the service overview; database, messaging, and external nodes go to the dependency page.
- **Node color coding by caller count** — Private dependencies (called by exactly one service) get a lighter blue icon badge, visually distinguishing them from shared services.
- **Fullscreen topology** — Toggle button expands the service topology graph to fill the viewport (Esc to exit).
- **Copy as Mermaid** — Export the current topology graph as a Mermaid diagram to clipboard.

### Fixes

- **Hex-suffixed service name normalization** — Preview/canary deployment names like `nav-dekoratoren-28e8c72f0abdc4109d600c` are normalized to their base name, preventing false self-loop edges.
- **BFS pruning correctness** — Fixed zero-rate pruning bypass, O(E²) infra node detection (now O(1) via pre-computed set), and non-deterministic candidate rate selection (now uses max rate across all edges).
- **Direction-aware BFS** — Callers expand leftward and targets expand rightward, producing a proper layered layout.
- **PromQL escaping** — Uses `promQLEscape` instead of `regexp.QuoteMeta` for correct PromQL regex patterns.
- **Dependency navigation from graph** — Clicking a database/messaging/external node now navigates to the dependency page instead of constructing a broken service URL.
- **ELK layout crash prevention** — Edges are included in the fallback layout pass to prevent crashes on degenerate graphs.

## 0.8.1 (2026-04-29)

### Features

- **Grouped Dependencies tab** — Dependencies are organized into sections (Attention, Databases & Messaging, Internal Services, External Services) with independent sorting per group.
- **Graph node overflow cap** — Service topology graph caps visible nodes at 8 per side, sorted by request rate, with a clickable "+N more" placeholder for overflow.
- **"View all in Dependencies tab" links** — Overview tab shows top-5 per dependency group with links that navigate to the full Dependencies tab.

### Fixes

- **K8s address classification** — Service names like `service.namespace` are now correctly classified as internal instead of external (TLD-aware hostname heuristic).
- **Topology edge completeness** — Outbound topology edges are always supplemented from span metrics, with a dynamic rate window matching the dashboard time range.
- **Favorites redirect preserves params** — Navigating to `/favorites` now preserves existing query params (env, sort, etc.) instead of dropping them.

## 0.8.0 (2026-04-29)

### Features

- **Favorite services ("My Apps")** — Star services to mark them as favorites; toggle the "My Apps" pill to filter the list to just your starred services.
- **Cross-device favorites sync** — Favorites are persisted to Grafana's per-user backend storage via `usePluginUserStorage`, so starred services follow you across browsers and devices. localStorage serves as an instant-render cache.
- **"My Apps" navigation entry** — Dedicated sidebar link that opens the service list pre-filtered to your favorites.
- **"Has errors" filter** — New pill toggle to show only services with active errors (errorRate > 0).
- **SDK/Language filter** — Multi-select dropdown to filter services by telemetry SDK language (Java, Node.js, Go, etc.).
- **URL state persistence** — All filter, sort, pagination, and favorite state is persisted to URL query parameters for shareable deep links.

### Improvements

- **Two-row toolbar layout** — Filters are split into semantic rows: Row 1 (scope) for data filters (search, namespace, environment, SDK, time range) and Row 2 (view options) for display toggles using Grafana-native FilterPill components.
- **PromValue type safety** — Replaced untyped `[2]interface{}` Prometheus value type with a proper struct and custom JSON marshaling, eliminating silent data corruption risks.
- **Shared plugin types** — Extracted `DsRef`, `EnvAwareDs`, `AppPluginSettings` into a shared `types/plugin.ts` module.
- **Context propagation** — Backend health checks now use `context.WithoutCancel` to preserve tracing spans.
- **useServiceData hook** — Extracted data-fetching hooks from ServiceOverview into a dedicated hook for testability.

## 0.7.3 (2026-04-28)

### Features

- **Pageloads & Sessions stats** — New stat panels showing total page loads (from FCP histogram) and unique sessions for the selected time range.

### Improvements

- **Accurate Pageloads count** — Uses FCP histogram bucket instead of generic measurements counter, giving a true per-page-load count.
- **Panel descriptions in plain language** — All tooltip descriptions rewritten to be understandable without prior CWV knowledge.
- **Grafana-native tooltips on bullet charts** — Help icons now use styled Grafana popovers instead of browser title attributes.
- **Per-Page Performance table** — Removed empty Measurements/TTFB columns; table auto-sizes to fill available width.
- **Top Exceptions table** — Error column auto-expands to fill table; count columns stay narrow.
- **Insights row layout** — CWV Rating, Pageloads, and Sessions panels equal width (15% each); Navigation Type gets remaining space.

## 0.7.2 (2026-04-28)

### Features

- **Pageloads & Sessions stats** — New stat panels in the Frontend tab showing total page loads (Mimir) and unique sessions (Loki) for the selected time range.

### Improvements

- **Responsive toolbar layout** — Filter inputs use flex-grow to fill available horizontal space (min 160px, max 320px) instead of fixed widths.
- **No layout shift on multi-select expand** — Toolbar uses absolute positioning so expanded pills overlap the table instead of pushing it down.
- **Top Exceptions table column widths** — Error column gets most of the horizontal space; count columns are narrow and right-aligned.

## 0.7.0 (2026-04-28)

### Breaking Changes

- **Mimir-first architecture** — Removed all Loki fallback logic. The Frontend tab now requires the Alloy Faro histogram pipeline in Mimir. Legacy gauge-based and raw-Loki-only pipelines are no longer supported.

### Features

- **CWV Rating panel** — Stat panels showing "% Good" for each Core Web Vital (LCP, FCP, CLS, INP, TTFB) computed from histogram bucket boundaries.
- **Browser Volume panel** — Pie chart showing measurement distribution by browser (Loki-based, visible when Loki data available).
- **Per-Page Performance table** — Top 20 pages ranked by traffic volume with color-coded vital thresholds.
- **Console Errors panel** — Shows top `console.error` messages when apps enable Faro `ConsoleInstrumentation`.
- **Traffic timeseries** — Combined page loads, error rate, and session starts over time.
- **Faro Kind filter in Logs tab** — When "Include browser telemetry" is on, filter by kind (Exceptions, Console Logs, Measurements, Events) using the indexed `kind` stream label.
- **Exception drill-down** — Clicking an exception navigates to the Logs tab pre-filtered to `kind=exception` with Faro telemetry enabled and the correct environment datasource.

### Improvements

- **Simplified capabilities model** — Reduced to `{ available, hasLoki, vitals, errorRate }`, removing multi-source adapter abstraction.
- **1-hour default time range** — Frontend tab defaults to `now-1h` instead of inheriting global range (prevents Loki timeouts).
- **Centralized metric definitions** — All Mimir counter/histogram names and Loki field names in `otelconfig.ts`.
- **Section builder architecture** — Six composable builders (`buildCwvRatingSection`, `buildHistogramSection`, `buildPerPageSection`, `buildErrorsSection`, `buildSupportSection`, `buildTrafficSection`).
- **Errors section layout** — Split cramped 4-panel row into two rows: Exceptions (types + messages) and Browsers (breakdown + volume).

### Bug Fixes

- **CWV Rating "Bar charts require a string field"** — Switched from barchart (needs string x-axis) to stat panels.
- **Browser Volume "Value #volume"** — Range queries resolve `legendFormat` templates; instant queries don't.
- **hasLoki detection** — Widened detection window from 1h to 6h to avoid false negatives on low-traffic apps.
- **Exception links** — Fixed navigation for empty namespaces (uses `_` placeholder), passes environment and Faro filters.

### Removed

- Legacy Alloy gauge pipeline support
- Loki-only fallback path (`adapter.ts`, multi-source resolution)
- `metricsSource` field from backend response

## 0.6.2 (2026-04-27)

### Bug Fixes

- **Multi-environment filtering in topology graph** — Backend now supports comma-separated environment values using PromQL regex matching (`=~"prod|prod-fss"`). The namespace page service map and dependencies correctly filter when multiple environments are selected.
- **E2E test reliability** — Replaced `networkidle` wait with `load` state in test fixtures to prevent timeouts from Grafana's persistent WebSocket connections.

## 0.6.1 (2026-04-27)

### Bug Fixes

- **Service topology graph respects environment filter** — The service map and namespace dependencies on the namespace page were ignoring the multi-select environment filter. Now correctly passes the selected environment to the backend when a single environment is chosen.

## 0.6.0 (2026-04-26)

### Features

- **Status Board** — New TV-friendly dashboard view showing all services in a namespace as color-coded health cards (green/yellow/red/gray). Auto-refreshes, tracks last-seen services, and auto-paginates through cards when they exceed the viewport. Accessible from the namespace page via "Status Board" button. (#29)
- **Card Size Selector** — Status Board supports S/M/L card sizes to fit more or fewer services on screen. Small cards show name + status only; large cards include sparkline trends.
- **Auto-Pagination** — Status Board automatically rotates through pages at a configurable interval (10s/30s/60s) when services exceed the viewport, perfect for wall-mounted displays.
- **Multi-Select Environment Filter** — All pages (Services, Namespace, Status Board) now support filtering by multiple environments simultaneously using a multi-select combobox.
- **Mise E2E Tasks** — Added `mise run e2e` and `mise run e2e:ui` for running Playwright tests locally with a health check gate.

### Improvements

- **Explicit Route Redirect** — Plugin root URL now properly redirects to `/services` instead of rendering the page at the root path.
- **Sandbox-Resilient Build** — `mise run all` now works in sandboxed environments (macOS sandbox, CI) by auto-detecting inaccessible parent configs and gracefully falling back for coverage/mage tools.
- **Quieter Build Output** — `mise run all` shows brief `✓ passed` on success and full output only on failure.

### Bug Fixes

- **Grid Layout** — Fixed Status Board showing 1 card per row when data loaded asynchronously (ResizeObserver now attached via callback ref outside conditional rendering).
- **Filter Trap** — Fixed issue where hiding the environment filter when only one environment existed could trap users with an active but invisible filter.
- **E2E Test Stability** — Tests now use Playwright `.or()` locator chains to handle Grafana nav rendering differences across versions 12–13.

## 0.5.4 (2026-04-26)

### Features

- **Namespace Alert Rules** — Namespace page now shows Prometheus alerting rules for the team, fetched from the Mimir ruler API. Displays firing, pending, and inactive rules with severity badges, instance counts, and relative timestamps. Source is labeled "Prometheus Alerts" so teams know where rules come from.
- **Cross-Cluster Alert Deduplication** — Same alert rule defined in multiple clusters (e.g., `dev` and `dev-fss`) is automatically merged into a single entry with combined instance counts and the earliest active timestamp.

### Improvements

- **Alerts 2-Column Layout** — Alert cards use a responsive two-column grid with subtle state-colored backgrounds instead of heavy bordered boxes.
- **Stat Panels De-Boxed** — Namespace stats (Services, Rate, Errors, Healthy) now render without borders for a cleaner look.
- **Inactive Rules Collapsed** — Inactive alert rules are collapsed by default with an expandable toggle to reduce noise.

### Bug Fixes

- **Mimir Compatibility** — Removed `type=alerting` query parameter from ruler API call (unsupported by some Mimir versions); filter alerting rules client-side instead.
- **Ruler File Path Extraction** — Fixed namespace extraction from NAIS ruler file paths (`{cluster}/{namespace}/{name}/{uuid}` format — was incorrectly extracting the cluster segment).
- **Unknown Alert States** — Unknown/unexpected alert states now sort to the bottom instead of being treated as highest priority (firing).
- **Invalid Date Handling** — Invalid or future `activeSince` timestamps now display the raw ISO string instead of "NaNd ago".
- **Description Merge** — Alert description field is now properly merged during cross-cluster deduplication.

## 0.5.3 (2026-04-25)

### Features

- **Dependencies Tab with Callers & Dependencies** — Dependencies tab now shows both Callers (upstream services) and Dependencies (downstream databases/APIs/services) in two sortable sections with independent sort state.
- **Dependencies Panel on Overview** — Compact dependencies table on the service Overview tab showing outbound dependencies alongside the Callers table.
- **Clickable Operations → Traces** — Operation rows on the Overview tab are now clickable, navigating directly to the Traces tab pre-filtered by span name and span kind.
- **Outbound Calls Section** — Operations tab (formerly "Server") now includes an "Outbound Calls (Client)" section showing HTTP client endpoints (excluding database spans which have their own section).
- **Spanmetrics Topology Fallback** — Service topology graph now falls back to spanmetrics-based edges when service graph metrics are unavailable, ensuring graphs render in all environments.
- **Namespace Health Indicators** — Enhanced namespace page with health status indicators and a "Needs Attention" section highlighting services with elevated errors or latency.

### Improvements

- **"Server" → "Operations" Tab Rename** — Renamed the Server tab to Operations to better reflect its expanded scope (inbound + outbound endpoints).
- **"Connected Services" → "Callers" Naming** — Unified terminology across the app: upstream services are "Callers", downstream services are "Dependencies".
- **Tempo Availability Gating** — "View traces" actions on the Overview tab are only shown when Tempo is available, preventing dead-end clicks.
- **UI Polish** — Replaced emoji indicators with themed components, tightened layout spacing, improved namespace table and NeedsAttention card styling.
- **Documentation** — Added design philosophy and visualization guide docs; updated all references for the Operations/Callers rename.

### Bug Fixes

- **Topology Graph for prod-fss Services** — Fixed topology graph not rendering for services in `prod-fss` and other environments without service graph metrics.
- **Service Graph Scoping** — Scoped service graph queries by service for per-service topology; skip namespace filter for per-service views.
- **Environment Edge Filtering** — Service graph edges now properly filter by environment.
- **Dependency Error Rate Display** — Fixed dependency error rate showing as 10000% instead of 100%.
- **RED Panel No Data** — Prevented RED panels from showing "No Data" during capability loading phase.

## 0.5.2 (2026-04-23)

### Features

- **Bullet Graph Visualizations** — New compact bullet graph cards for all five Core Web Vitals (LCP, FCP, CLS, INP, TTFB) with qualitative color bands and threshold markers. Works for both Mimir and Loki data sources.
- **Loki Vital Value Extraction** — Backend now queries Loki for individual vital values using weighted mean aggregation, enabling bullet graphs for Faro-in-Loki services.
- **Environment Dropdown in Config** — Plugin config page auto-detects available environments from Mimir data and presents them as a dropdown instead of a free-text input.
- **Browser Filter Dropdown** — Frontend tab includes a Browser variable selector (Chrome, Firefox, Safari, Edge, Opera, Samsung Internet) for filtering Web Vitals by browser.
- **Logs Tab Enhancements** — Pod filter, severity stream labels, and Faro log toggle added to the Logs tab.

### Bug Fixes

- **Environment Datasource Routing** — `MimirWebVitalsPanels` now receives the `environment` prop so it queries the correct Loki/Tempo datasources instead of always falling back to the default.
- **Provisioning Config Keys** — Updated provisioning file from `dev-gcp`/`prod-gcp` to match actual `k8s_cluster_name` values (`dev`, `dev-fss`, `prod`, `prod-fss`), preventing config reset on every deploy.
- **Weighted Mean for Loki Vitals** — Changed Loki vital queries from `avg(avg_over_time)` to `sum(sum_over_time) / sum(count_over_time)` for proper weighted aggregation matching Scene panel values.
- **Bullet Graph Layout Shift** — Rating text ("Needs improvement") now renders on its own line to prevent inconsistent card heights.
- **Controls Above Bullet Charts** — Bullet graphs are now embedded inside the EmbeddedScene so Browser/time controls render above them.
- **Topology Graph with Environment Filter** — Service topology graph now renders correctly regardless of environment filter selection.
- **Logs Severity Filter** — Moved severity filter from Loki stream selector to label filter pipeline and expanded matching to handle all `detected_level` case variants (e.g. `Error`, `ERROR`, `error`).

### Improvements

- **Frontend Tab Layout** — Improved table readability and dashboard layout for the Frontend tab.

## 0.5.1 (2026-04-23)

### Bug Fixes

- **E2E: Remove Stale Service Map Test** — Remove `service map page should render` e2e test that referenced the deleted `ROUTES.ServiceMap` constant (page removed in v0.5.0).
- **README: Absolute Links** — Convert all relative links in README.md to absolute GitHub URLs to satisfy the Grafana plugin validator for marketplace publishing.

## 0.5.0 (2026-04-23)

### Features

- **Namespace Overview Page** — New team/namespace page (`/namespaces/{ns}`) with aggregate stats tiles, service topology graph, services table with search/pagination, and external dependencies table with pagination. Navigate from any namespace link in ServiceInventory.
- **Server-Side Namespace Filtering** — Backend `/service-map` and new `/namespace-dependencies` endpoints filter by namespace using a service→namespace mapping from spanmetrics. Eliminates client-side filtering inaccuracies.
- **Service Topology for Large Teams** — Removed the 20-service cap on namespace topology graphs. ELK layout handles up to 300 nodes with zoom/pan controls.
- **Dependency Enrichment** — Database and messaging dependencies display enriched names like `postgresql (10.0.0.1)` or `kafka (brokers.example.com)` using `db_system` and `messaging_system` labels from Tempo's service graph metrics. No cross-fetching from spanmetrics needed.
- **Mermaid Export** — Copy button on the namespace topology graph exports the service graph as a Mermaid flowchart. Node shapes match types: cylinders for databases, hexagons for messaging, stadiums for external services.
- **Frontend Tab: Per-Page Performance** — New table grouping all five Core Web Vitals (LCP, FCP, CLS, INP, TTFB) by page URL with threshold-colored cells and measurement counts.
- **Frontend Tab: Console Errors** — New panel showing most frequent `console.error` messages from Faro logs, replacing the noisy Top Events panel.
- **Frontend Tab: Enhanced Exceptions** — Top Exceptions expanded to top 20 with full error messages, "Sessions Affected" column, and click-through Explore links to Loki.
- **Frontend Tab: Threshold Bands** — Green/yellow/red Web Vitals reference zones on INP and CLS time series panels (both Loki and Mimir paths).

### Improvements

- **Consistent Back Button** — Shared `BackButton` component across ServiceOverview, DependencyDetail, and NamespaceOverview pages.
- **Messaging System Classification** — `classifyDependency` now correctly distinguishes between Kafka, RabbitMQ, JMS, and generic messaging types, matching frontend icon rendering.
- **Shared Components** — Extracted `PageHeader`, `DataState`, section styles, and option helpers into reusable modules.
- **Environment Column** — Namespace services table shows environment column when multiple environments exist (hidden when env filter is active).
- **Framework Badge Styling** — Lighter weight (`font-weight: 400`) and subtle rounding (`border-radius: 4px`) for framework badges. Unknown frameworks now render a gray fallback badge instead of being hidden.
- **Canvas Layout** — Namespace page uses `PageLayoutType.Canvas` for a clean, headerless layout matching the service detail page.

### Bug Fixes

- **Service Node Misclassification** — Fix services receiving Kafka traffic being rendered as messaging infrastructure nodes. A node that also initiates calls is a service, not a broker.
- **Service Filter on Team Page** — Fix search filter not matching services and column alignment issues in the namespace services table.
- **Empty Service Topology** — Fix topology graph rendering as blank on namespace page. Root cause: ReactFlow `height: 100%` resolved to 0px when parent had no explicit height. Fixed by wrapping graph in container with explicit height.
- **Environment Dropdown Stuck** — Fix environment dropdown disappearing after selection. Now uses a separate unfiltered fetch for environment discovery, and always shows dropdown when a filter is active.
- **Sidecar Filtering** — Namespace page now hides known infrastructure sidecars (wonderwall, texas) consistent with ServiceInventory default behavior.
- **Empty Namespace Navigation** — Namespace links in ServiceInventory only render as clickable when namespace is non-empty, preventing broken route navigation.
- **Frontend Tab: Loki Aggregation** — Fix incorrect averages: `avg(avg_over_time(...))` computed average-per-stream then averaged those (wrong when streams have unequal sample counts). Now uses weighted mean via `sum(sum_over_time(...))/sum(count_over_time(...))`.
- **Frontend Tab: Rating Pie Chart** — Fix "Value #A" labels on the Web Vitals rating distribution pie chart. Now correctly shows "good", "needs-improvement", "poor".
- **Frontend Tab: Loki Query Parse Error** — Fix `count_over_time` failing with `unwrap` operator. The `unwrap` stage is now only applied to `sum_over_time`.
- **Frontend Tab: Explore Links** — Fix broken "Explore in Loki" links on exceptions table that produced duplicate `left=` URL parameters.

### Removed

- **Global Service Map** — Removed the global Service Map page which crashed browsers by loading all ~4000 services into a single graph. Per-service and per-namespace service maps remain functional. See [#22](https://github.com/nais/grafana-apm-app/issues/22) for the planned clustered replacement.

### Chores

- Add `.DS_Store` and `.vscode` to `.gitignore`.

## 0.4.4 (2026-04-22)

### Improvements

- **Backend Code Quality**: Extract shared request parsing (`reqparse.go`) and metric math helpers (`metricmath.go`), eliminating duplicated patterns across handlers.
- **Dependencies Module**: Split monolithic `dependencies.go` (1244 lines) into 5 focused files: handlers, classification, detail queries, connected services, and shared helpers.
- **Services Module**: Extract `aggregateServiceResults` from `fetchServiceSummaries`, splitting a 408-line function into two cohesive halves.
- **ServiceOverview Extraction**: Extract `buildServiceScene` (scene builder) and `OverviewTab` (operations, topology, connected services) — reduces ServiceOverview.tsx from 960 to 488 lines.
- **Parallel Query Pattern**: Convert manual WaitGroup/channel pattern in `queryConnectedServices` to use the existing `runInstantQueries` helper.

## 0.4.3 (2026-04-22)

### Features

- **Combobox Migration**: Migrate all 15 deprecated `Select` components to `Combobox`/`MultiCombobox` from `@grafana/ui` v12.4.2.
- **Release Script**: Add `mise run release` task for automated version bumping, CHANGELOG stamping, build verification, and git tagging.

### Bug Fixes

- **Exemplar Links**: Route trace exemplar links to the environment-resolved Tempo datasource instead of hardcoded dev Tempo.
- **Dependency Environment Filter**: Filter service graph dependencies by selected environment — prevents pre-prod dependencies from appearing when a prod environment is selected.
- **Kafka Consumer Dependencies**: Exclude Kafka consumer services (e.g., downstream subscribers) from the dependencies list — they are not dependencies of the producer and now only appear in Connected Services.
- **Connected Services Environment**: Pass environment filter to connected services queries so inbound/outbound services are scoped to the selected cluster.

## 0.4.2 (2026-04-22)

### Features

- **Panel Descriptions**: RED panels on ServiceOverview now include help text explaining what each panel measures (e.g., inbound SERVER requests vs all span kinds).

### Bug Fixes

- **Dependency Detail**: Fix dependency metrics showing zeros for addresses with standard ports (e.g., `idporten.no:443`) — queries now use regex matching to handle both normalized and raw address forms.
- **Service Detail Navigation**: Fix error when clicking connected services that have no namespace — the `_` wildcard placeholder was converted to empty string, producing double-slashes in API URLs that Grafana couldn't route to the plugin backend.
- **RED Panel Flashing**: Reduce unnecessary panel re-renders on ServiceOverview by stabilizing Scenes `useMemo` dependencies — destructure datasource/metric objects into primitive strings to prevent object identity changes from recreating the entire `EmbeddedScene`.

## 0.4.1 (2026-04-22)

### Features

- **Framework Detection**: Use `telemetry_sdk_language` from span metrics as fallback when framework-specific metric probing doesn't match. Adds Python, .NET, Java, and Go badges for services without framework-specific runtime metrics. Specific detection (Spring Boot, Ktor) still takes priority. Closes #20.

### Bug Fixes

- **Traces Tab**: Fix bad request when filtering by duration — move `duration >=`/`<=` inside the TraceQL span selector instead of using unsupported pipeline syntax.
- **Service Inventory**: Shrink Type column to fit badge width instead of fixed 120px. Remove Faro badge to prevent row wrapping.

## 0.4.0 (2026-04-22)

### Features

- **Dependency Detail**: Database dependencies now show target database and operation (`db_name · db_operation`) in a dedicated "Target" column in the operations table.
- **Dependency Detail**: Messaging dependencies now show topic names (`messaging.destination.name`) in a dedicated "Topic" column in the operations table.
- **Exemplars**: RED panels on ServiceOverview and DependencyDetail pages now display exemplar data points — click to jump directly to the originating trace.
- **Service Map**: Explicit handling of `virtual_node` connection type for external dependency classification.

### Bug Fixes

- **Service Inventory**: Services with only CLIENT, PRODUCER, or CONSUMER spans (Kafka consumers, batch jobs, event-driven workers) now appear in the inventory with full RED metrics and sparklines. Previously, only services with SERVER spans were discovered. Server-based services are unchanged — they continue using SERVER-only metrics for clean inbound request data.

## 0.3.1 (2026-04-22)

### Bug Fixes

- **Dependency Detail**: Fix query parse error for dependency names containing dots (e.g., `dmv18-scan.adeo.no`) — PromQL regex matchers now correctly double-escape special characters.

### CI

- Strip plugin signature in E2E tests so Grafana loads the plugin on localhost.
- Generate release notes from CHANGELOG.md instead of Grafana boilerplate.

## 0.3.0 (2026-04-22)

### Features

- **Sidecar Filtering**: Sidecars (wonderwall, texas) are identified and hidden by default in the service inventory with a toggle to show them. Sidecar badges and visual de-emphasis in connected services and service map views.
- **Framework Detection**: Improved detection for Go (`go_info`) and Spring Boot (`application_started_time_seconds`). Node.js correctly takes priority over Go when both metrics are present. Sidecar containers (wonderwall, texas) are excluded from Go detection — they share the pod's `app` label, which falsely marked Node.js apps as Go.
- **Environment Grouping**: When filtering by namespace, services are automatically grouped by environment with visual section headers — helps teams see their apps across prod/dev/staging.
- **Namespace Column**: Namespace column is automatically hidden when a namespace filter is active to reduce redundancy.
- **Percentile Help**: Added tooltip on the Server tab explaining how histogram bucket boundaries affect P95/P99 accuracy, with link to configuration docs.

### Bug Fixes

- **Error Rate Calculation**: 5 call sites used raw division instead of `calculateErrorRate()`, risking NaN/Inf display. All now use the canonical helper with validation and clamping.
- **Input Sanitization**: Defense-in-depth `MustSanitizeLabel()` applied to environment parameter in frontend metrics handler.
- **Client-side Filtering**: Fixed filtering on Dependencies and ServiceInventory pages not responding to user input.
- **Dependency Detail**: Fixed external services missing data — address normalization, deduplication, and P95 calculation for external dependencies.
- **Trace Search**: Search `http.route` in addition to span name for trace lookups, improving hit rate.
- **Error Sparklines**: Error sparkline column now renders actual time-series charts instead of static bars.
- **Pod Count**: Runtime pod count deduplicates by instance/pod, fixing inflated container counts on the Server tab.
- **Duplicate Rows**: Fixed service list showing duplicate rows from inconsistent metric labels.
- **URL Sanitization**: Fixed corrupted environment params from browser history on all pages.
- **Navigation & Auth**: Fixed critical bugs in navigation, auth header forwarding, and regex patterns.
- **External Dependencies**: Include external domains in global dependencies list.

### Refactoring

- Consolidated duplicate model types across packages and reduced verbose code patterns.
- Added critical tests for API contract, metric math, and model serialization.

### Documentation

- Comprehensive metrics pipeline and operator configuration guide.
- Documented all metrics, traces, and log data with origins.

### CI

- Fix release workflow to publish instead of leaving as draft.
- E2E workflow only starts Grafana, not full LGTM stack.
- Heatmap height and topology layout improvements.

## 0.2.1 (2026-04-22)

### Features

- **Auth**: Auto-managed service account via Grafana's `externalServiceAccounts` feature (Grafana 10.3+). When enabled, the plugin authenticates automatically with zero configuration — no manual token needed.
- **Auth**: 3-tier auth fallback: auto-managed token → manual service account token → forwarded user headers
- **Auth**: Added IAM permissions (`datasources:query`) to `plugin.json` for zero-config auth
- **Config Page**: Updated authentication section to document both auto-managed and manual token options
- **Environment**: Dependencies page now respects the selected environment filter — spanmetrics queries filter by `k8s_cluster_name` for accurate per-environment dependency data
- **Environment**: Added environment dropdown to the global Dependencies page
- **Environment**: Environment selection is preserved through dependency navigation (list → detail → upstream services → back)
- **Environment**: Faro frontend detection now uses environment-specific Loki when an environment filter is active
- **Environment**: Info banner on Traces/Logs tabs when no environment is selected and per-environment datasources are configured

### Utilities

- **Datasources**: New `useConfiguredEnvironments()` and `useHasEnvironmentOverrides()` hooks for reading plugin environment config

## 0.2.0 (2026-04-21)

### Features

- **Auth**: Service account token support for deployments behind OAuth2 proxies (Wonderwall/Nais). The plugin backend now authenticates internal datasource proxy calls using a Grafana service account token stored in `secureJsonData`, fixing 401 errors when Grafana runs behind an OAuth2 sidecar.
- **Config Page**: Prerequisites alert with links to OTel Collector spanmetrics and servicegraph connector documentation
- **Config Page**: Detailed descriptions for all configuration sections — datasource purposes, environment overrides, authentication, and auto-detection behavior
- **Config Page**: Warning alert when auto-detect finds no span metrics, with troubleshooting guidance
- **Config Page**: Detection results now show Tempo, Loki, and service graph connectivity status

### Bug Fixes

- **Auth**: Centralized `applyAuth()` on PrometheusClient ensures consistent auth across all internal API calls (queries, label lookups, health checks)
- **Auth**: Preserve `X-Grafana-Org-Id` header when using service account token to maintain correct org context

### CI

- Remove invalid `publish: true` input from release workflow
- Update e2e action versions (e2e-version v1.2.1, wait-for-grafana v1.0.2, upload-report-artifacts v1.0.1)
- Remove deprecated `config.apps` usage from datasource config resolution
- Fix golangci-lint revive false positive for standard `plugin` package name

## 0.1.2 (2026-04-21)

### Bug Fixes

- **Endpoint Table**: Fix truncated endpoint names showing identical text via colgroup column widths and 2-line clamp
- **Heatmap**: Duration distribution now syncs with page time picker by merging into shared EmbeddedScene
- **Heatmap**: Add minInterval to prevent sparse data in short time windows
- **Dependencies**: Dependency detail charts fall back to spanmetrics (`server_address`, `http_host`) when service graph metrics are unavailable
- **Traces**: Traces tab now uses shared page time range instead of hardcoded 1-hour window
- **Dependencies**: Fix impact column bar+label alignment in dependencies tab
- **Backend**: Use localhost for internal API calls and propagate auth headers for production proxy

### Features

- **Service Inventory**: Add time range picker dropdown to toolbar
- **Config**: Datasource configuration uses dropdown selectors populated from Grafana API, with auto-detection of default/sole datasources and environment override patterns
- **Tooling**: Convert Makefile to mise task runner with hierarchical tasks (`frontend:*`, `backend:*`, `deploy:*`)
- **Tooling**: Add local deployment tasks (`deploy`, `deploy:up`, `deploy:down`, `deploy:restart`, `deploy:logs`, `deploy:status`, `deploy:demo`)
- **Tooling**: Pre-commit hook runs full check+test+build pipeline via `mise run all`

### CI

- Fix workflow file issue: use `env` context instead of `secrets` in step-level `if:` condition
- Add gitleaks secrets scan and plugin.json validation to mise check pipeline
- Backend tests now enforce Go coverage ≥ 10% threshold (matching CI)

## 0.1.1 (2026-04-21)

### Bug Fixes

- **Cache**: Hard limit prevents unbounded memory growth past maxSize
- **Cache**: Add org ID to cache keys to prevent cross-tenant data leaks
- **Cache**: Lazy cleanup of expired entries on read
- **PromQL**: Use `regexp.QuoteMeta` instead of `url.PathEscape` for regex escaping

### Performance

- **Runtime**: Limit query fan-out to 3 concurrent categories (~30 peak queries)
- **Frontend**: Vitals queries run in parallel instead of sequentially
- **Service Graph**: ELK layout skipped for graphs over 300 nodes (grid fallback)
- **Service Graph**: Proper `setTimeout` cleanup in useEffect
- **Health Checks**: Shared HTTP client for connection reuse
- **Health Checks**: Drain response body to prevent connection pool leaks
- **Capabilities**: Reduce detached context timeout from 60s to 30s

### CI

- Bump grafana/plugin-actions to v1.1.0
- Bump magefile/mage-action to v4.0.0
- Bump actions/setup-node to v6.4.0

## 0.1.0 (2026-04-20)

First public release of Nais APM — a self-hosted APM plugin
powered by OpenTelemetry data from Mimir, Loki, and Tempo.

### Features

- **Service Inventory** — auto-discovered table of all instrumented services with health
  sparklines, SDK language icons, namespace/environment filters, search, sort, and pagination
- **Service Overview** — per-service RED panels (Rate, Errors, Duration) with configurable
  percentile selectors (P50/P75/P90/P95/P99) and exemplar overlays
- **Operations Breakdown** — top operations table and duration distribution histogram
- **Service Map** — topology graph showing inter-service dependencies with error highlighting,
  collapsible dormant nodes, and ELK.js auto-layout
- **Dependencies** — downstream dependency inventory with impact scoring, upstream callers,
  per-dependency operation breakdown, and RED time-series panels on detail pages
- **Connected Services** — inbound/outbound service tables on service detail pages
- **Cross-Signal Navigation** — click any data point to jump to correlated traces or logs
  in Grafana Explore; clickable endpoint rows navigate to filtered traces
- **Trace Exploration** — search and browse traces scoped to a service with status filtering
- **Log Exploration** — service-scoped log viewer with severity filtering, text search,
  and log volume histogram
- **Server Tab** — HTTP/gRPC/database endpoint breakdown with protocol-specific metadata
- **Frontend Tab** — Core Web Vitals (LCP, FCP, CLS, INP, TTFB), P75 trends, per-page
  performance table, browser breakdown, and duration histogram for Faro-instrumented services
- **Runtime Tab** — container resource utilization, Go runtime metrics, JVM memory pools,
  GC types, and thread counts
- **Auto-Detection** — automatically discovers span metric names, duration units, and
  available capabilities from your data
- **Capability-Driven UI** — tabs and panels only appear when the underlying data exists
- **Environment Filter** — filter all views by deployment environment
- **Deep Linking** — tab selection and filter state persisted in URL via `?tab=` params

### Security

- PromQL label value sanitization on both backend (Go) and frontend (TypeScript)
- Input validation with allowlists on all user-controlled query parameters
- TraceQL query escaping for service names and search terms
- HTTP method enforcement on all API endpoints
- Bounded response reading (10 MB limit) to prevent OOM from large Prometheus responses
- Security vulnerability patches for transitive dependencies (protobufjs, dompurify,
  immutable, serialize-javascript)

### Technical

- Go backend using Grafana Plugin SDK with datasource proxy integration
- React frontend using @grafana/scenes for panel rendering
- Grafana >= 12.0.0 required (tested on 12.0–12.4 and 13.0–13.1)
- E2E tests across 6 Grafana versions including Grafana 13 carousel overlay handling
- CI pipeline with plugin validator, Playwright reports published to GitHub Pages
- Apache 2.0 license
