# Feature guide

What each part of the app shows, where to find it, and what data it needs. The screenshots come
from the [OpenTelemetry demo](https://github.com/open-telemetry/opentelemetry-demo) with a bad
payment deploy (1.7.0) injected. Setup details are in [configuration.md](configuration.md), metric
and label names in [metrics-reference.md](metrics-reference.md), and the deep links in
[url-contract.md](url-contract.md).

Every chart and table that reads span metrics counts **every** request, not a sample, for any
range from 5 minutes to 35 days. Only trace lists and the trace scatter are samples.

## Service list

Every service with its type, p95, error share and rate, with sparklines. A service whose newest
version is failing shows a red _Faulty deploy_ pill (see [Faulty deploys](#faulty-deploys)).

![Service list](img/services.png)

## Backend tab

The whole service on one page (`tab=backend`):

- **Change flags** at the top: errors up since a deploy, p95 far above the same time last week, an
  error type new in the range. Each opens the evidence.
- Requests and errors, errors by status code, latency percentiles with last week dashed, and the
  **% of time spent** in the service itself and in each database, cache, HTTP host or queue it calls.
- Every endpoint in a sortable table, the deployed versions with **Compare**, a dependency map,
  requests per pod, a latency histogram, code hotspots from profiles, the slowest database
  queries, traces (newest or slowest), error groups, jobs and handlers, and runtime charts.
- Deploys are markers on every chart; click a point for [What changed](#what-changed).

![Backend tab](img/backend.png)

**Needs:** span metrics (calls and duration histogram). Per-version numbers need
`service.version` as a span-metrics dimension.

## What changed

Click a point on any chart, or **What changed**, to list everything that changed around that
moment, nearest first: deploys, config-only rollouts, Argo Rollouts phases, scaling, restarts
with their reason, node changes and drains, evictions, Kubernetes Warning events, ConfigMap edits,
Argo CD syncs and Falco runtime events. A faulty deploy is marked critical. The namespace page
lists the whole namespace's changes.

![What changed](img/what-changed.png)

**Needs:** kube-state-metrics; optionally Argo Rollouts and Argo CD metrics, Kubernetes events in
Loki, Falco events in Loki. The list says which sources are missing. See
[Change tracking](metrics-reference.md#change-tracking-what-changed).

## Deployment comparison

**Compare** on a deploy (or the "since {version}" change flag) opens one deploy before against
after, in equally long windows around the moment the version first served a request: requests,
error rate, p50/p95/p99, the endpoints that got worse or better, error types new after the deploy,
and the CPU profile after the deploy against before it, by function. URL: `tab=backend&deploy={version}`.

**Needs:** `service.version` on span metrics; Pyroscope for the profile diff. Stack frames link to
the file and line at the deployed commit when the app ships source maps and its commit
([Source code links](configuration.md#source-code-links)).

## Faulty deploys

A version that started serving within the last hour and fails at least 5% of its server requests
in the last 10 minutes, at least three times (plus one point) what the service's other versions
failed in the last hour, is marked faulty:

- a red _Faulty deploy_ pill in the service list and the service header, naming the versions it
  was compared with (normally just the previous one);
- the deploy marked critical in What changed, so an AI investigation sees it;
- a red deploy marker on the charts.

`GET /faulty-deploys` serves the check for every service at once, and the same PromQL fits a
metric alert rule (see the endpoint in [api/openapi.yaml](api/openapi.yaml)).

**Needs:** `service.version` on span metrics.

## Error groups with triage

Every error in the window is counted and grouped by exception type and the top frames of its
stack trace, with the endpoints, newest message and traces. A group can be resolved (in the latest
version), ignored, reopened or assigned. A resolved group that is thrown again shows as
**Regressed** at the top. The resolved groups are exported as the gauge
`apm_error_group_resolved{namespace, service, fingerprint}` on Grafana's plugin metrics endpoint
(`/metrics/plugins/nais-apm-app`), so a metric alert can fire on a regression. Scrape that path
with `honor_labels: true` (`honorLabels: true` on a ServiceMonitor endpoint): a Kubernetes scrape
of Grafana adds its own `namespace` and `service` target labels, and without it the gauge's
arrive as `exported_namespace` and `exported_service`.

![Error groups](img/error-groups.png)

**Needs:** error spans with exception events in Tempo; triage state is stored as described in
[triage.md](triage.md).

## Jobs & handlers and runtime

Every cron job, event, queue, RabbitMQ, RPC and WebSocket handler with calls, errors and
p50/p95/p99, counted from every call, also work that is never traced. Below it, runtime and
container charts over time: event loop delay and utilization, GC pauses, heap against its limit,
CPU, memory, restarts and OOM kills, replicas.

![Jobs and handlers](img/jobs-handlers.png)

![Runtime](img/runtime.png)

**Needs:** `nestjs_handler_calls_total` / `nestjs_handler_duration_seconds` for the handlers
([metrics-reference.md](metrics-reference.md#nestjs-jobs-and-handlers)); the runtime's own metrics
and cAdvisor / kube-state-metrics for the charts.

## Security

A **Security** tab on each service and a **Security** page for every running container, both
optional: they show when Trivy Operator's metrics or Falco's events exist.

- Vulnerabilities in the images the service's pods ran (by digest): Critical, High, Medium and Low,
  exposed secrets, how many are fixable, the Critical and High trend over the window, and the CVE
  list with package, installed and fixed version, score and advisory link.
- CVEs in packages the service's processes actually load are marked **Loaded**.
- The images of the window side by side, to compare a deploy with the one before.
- Runtime threats: the Falco rules that fired in the service's containers, with priority, count,
  pods and MITRE ATT&CK tags.

![Security tab](img/security-service.png)

![Security page](img/security-fleet.png)

**Needs:** see [Security (Trivy Operator and Falco)](configuration.md#security-trivy-operator-and-falco).

## Databases

Every MySQL, Redis and Postgres server from its own exporter: health (down, busy, locks, replica
lag, near its connection or memory limit), load, latency, connections against the limit and the
services that use it. A server's page has its charts and **Top statements** from every client,
with the services that run each statement and their latest runs.

![Databases](img/databases.png)

**Needs:** see [Database exporters](configuration.md#database-exporters).

## Queues

Every queue, Kafka topic and Socket.IO destination with publish and process rates, failures,
processing time, time in queue, backlog and consumers, and which services publish and consume. A
_No consumers_ pill means messages are waiting and the consumers are gone. Dead-letter queues are
badged, and a queue's page links its dead-letter and retry queues.

![Queues](img/queues.png)

**Needs:** messaging spans in span metrics; the broker's own metrics for backlog and consumers
([Queue broker metrics](configuration.md#queue-broker-metrics)).

## AI investigation

**Investigate** on a service reads its metrics, traces, logs, deploys, what changed, error groups,
profiles, database queries, queues and the Security tab, read-only through Grafana's datasource
proxy, streams its progress, and writes up the summary, evidence, likely cause and next steps,
with the queries behind each finding. **Explain this** on a chart asks it about that chart.

![Investigation summary](img/investigation.png)

![Investigation cause and next steps](img/investigation-cause.png)

**Needs:** an Anthropic API key in the plugin configuration (or `secureJsonData.anthropicApiKey`),
optionally `jsonData.investigation` (`model`, `effort`, `maxRounds`, `context`), and egress from
Grafana to `api.anthropic.com`. Runs are limited to Editors and Admins (Viewers do not see
**Investigate** or **Explain this**), and the data they read is sent to Anthropic. A run looks at
7 days at most: a longer time range is cut to its last 7 days, and the drawer says so. The report shows an image as a link to it and loads nothing from a URL the model
wrote, so text planted in logs or spans cannot send what the model read elsewhere.

## Weekly report

**Weekly report** on the namespace page or a service page: this week against last week per
service (requests, errors, p95 and p99), the endpoints that got worse, deploys, error budget used
and new error types. **Copy as Markdown** pastes it into a chat. It says _Not compared_ until span
metrics cover all of last week.
