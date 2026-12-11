# Nais APM

APM for teams that already run the LGTM stack. This is the **Legend** release
of Nais APM.

If you have OpenTelemetry data flowing into Mimir, Tempo, and Loki, this Grafana
plugin turns it into a full APM experience — service inventory, RED dashboards,
dependency maps, and one-click navigation between metrics, traces, and logs.
No proprietary agents. No cloud lock-in. Just a plugin on top of the stack you
already operate.

![A tour of the APM app on demo data: the Backend tab, AI investigation, what changed, error groups, jobs and handlers, security and the service list](docs/img/tour.png)

_Screenshots on this page come from the [OpenTelemetry demo](https://github.com/open-telemetry/opentelemetry-demo)
with a bad payment deploy (1.7.0) injected, so they show the app catching a real-looking incident._

### New in this fork

- **Backend tab** — the whole service on one page: requests, errors by status code, latency with last week as a dashed line, % of time spent per database, cache, host or queue, every endpoint, deploys, error groups, traces, profiles and runtime. Every request is counted (span metrics, not samples), for any range from 5 minutes to 35 days.
- **Faulty deploys** — a version deployed in the last hour that fails far more of its requests than the service's other versions gets a red _Faulty deploy_ pill in the service list and on the service page, with the numbers it was compared with.
- **What changed** — click any point on a chart to list everything that changed around it: deploys, rollouts, scaling, restarts, node drains, Kubernetes warnings, ConfigMap edits and Argo CD syncs, nearest first.
- **Deployment comparison** — one deploy, before against after: error rate, p50/p95/p99, the endpoints that got worse, error types new since the deploy, and the CPU profile diff.
- **Error groups with triage** — every error counted and grouped by exception type and stack; resolve, ignore or assign a group, and a resolved group that comes back is marked _Regressed_.
- **Jobs & handlers** — every cron job, event, queue, RabbitMQ and WebSocket handler with calls, errors and p50/p95/p99, including work that is never traced.
- **Security** — vulnerabilities from Trivy Operator's scans of the images a service runs, which vulnerable packages its processes actually load, and the Falco alerts that fired in its containers; plus a fleet-wide Security page.
- **Databases and queues** — every MySQL, Redis and Postgres server from its own exporter (health, load, connections, top statements and who runs them), and every queue or Kafka topic with producers, consumers, backlog and time in queue.
- **AI investigation** — an _Investigate_ button that reads the service's metrics, traces, logs, deploys and error groups read-only and writes up the cause with the evidence behind it. _Explain this_ on any chart asks it about that chart.
- **Weekly report** — this week against last week per service, ready to paste into Slack.

See the [Tour](#tour) below for screenshots, and the [feature guide](docs/features.md) for what each feature needs.

![Service Inventory](https://raw.githubusercontent.com/nais/grafana-apm-app/main/src/img/screenshot-service-inventory.png)

## Features

### Error tracking

- **Issues** — frontend _and_ backend errors grouped by a stable, owned fingerprint (versioned, computed query-time, HA-safe) so dynamic message content doesn't splinter issues; source badges, occurrence/session counts, faceted search (version/browser/page)
- **Triage** — resolve / ignore / assign / mute with regression detection ("did this come back after the latest deploy?"), stored HA-safe as an append-only annotation event log (no plugin database — see [docs/adr/0001](https://github.com/nais/grafana-apm-app/blob/main/docs/adr/0001-state-in-grafana-shared-db.md))
- **Exception drawer** — real stack traces (console-capture frames de-polluted), in-app frame highlighting, breadcrumbs, deep links to traces/logs, and joined user feedback
- **Session replay & crash snapshots** — opt-in rrweb recording with a non-overridable privacy masking floor, self-hosted player in the drawer
- **Alerting** — pre-filled Grafana alert rules for error-rate, exception spikes, web-vitals, new/regressed exceptions, and SLO burn-rate
- **Releases** — adoption %, error-free rate, and deploy-marker enrichment per app version

### Observability breadth

- **Overview** — instant health header (RED with baseline deltas vs the previous period) + service scorecard (observability-readiness score and ownership)
- **Database** — query analytics from span metrics (rate/error/p95 per operation and host) plus connection-pool health, with an instrumentation-requirements empty state
- **Log patterns** — top error patterns from Loki's pattern ingester with new-pattern detection (the incident-triage view)
- **Trace analytics** — TraceQL-metrics breakdowns ("which attribute explains the p99")
- **SLO / error budgets** — 30-day compliance, remaining-budget bar, and current burn rate with a target selector
- **Backend** — merges Endpoints (RED — rate/errors/duration per operation) with Runtime (container resources, JVM/Go/Node internals) in one server-side view
- **Frontend** — Core Web Vitals with threshold bands, per-page performance, web-vitals attribution, and a compact browser-scoped issues row
- **User feedback** _(preview — internal pilot only)_ — `@nais/apm` `captureFeedback` joined to issues in the drawer; free-text into shared Loki, so gated on the personvernombud process and a no-personal-information input warning
- **Jobs** — CronJob/Naisjob monitoring from kube-state-metrics (schedule, last run, failure streak)
- **Databases** — every MySQL, Redis and CloudNativePG server from its own exporter: health pills, load, connections against the limit, the services that use it (only when the tie is certain), MySQL Top statements from every client with the services that run them, hottest tables and unused indexes, Redis command latency, Postgres databases
- **Profiling** — Pyroscope flame graphs, capability-gated (appears only when a Pyroscope datasource exists)

### Topology & navigation

- **Service Inventory / Namespace Overview** — auto-discovery with health sparklines, framework badges, fuzzy search
- **Service Map** — namespace-clustered global topology (drills down to per-namespace maps) + per-service graphs with error highlighting; Mermaid export
- **Dependencies & Operations** — upstream callers, downstream dependencies with impact scoring, and per-protocol endpoint breakdowns (HTTP/gRPC/db/messaging/GraphQL) with click-through to traces
- **Global time picker** — one time range and refresh in the page header, shared across every tab
- **Cross-signal navigation** — click any spike to jump to the relevant traces or logs in Explore
- **Environment filtering** — per-environment Tempo/Loki datasource overrides
- **Zero config** — auto-detects span metric names, duration units, and available capabilities from your data
- **AI investigation** _(optional)_ — an **Investigate** button on each service: Claude queries the service's metrics, logs and traces read-only, streams its progress, and writes up what is wrong and why, citing the queries behind each finding

![Service Overview](https://raw.githubusercontent.com/nais/grafana-apm-app/main/src/img/screenshot-service-overview.png)
![Server Endpoints](https://raw.githubusercontent.com/nais/grafana-apm-app/main/src/img/screenshot-service-server.png)
![Frontend Observability](https://raw.githubusercontent.com/nais/grafana-apm-app/main/src/img/screenshot-service-frontend.png)

## Tour

All on demo data from the OpenTelemetry demo, during an injected bad payment deploy.

**Service list.** Health at a glance; the bad payment version carries a _Faulty deploy_ pill.

![Service list with a faulty deploy pill on payment](docs/img/services.png)

**Backend tab.** The change flag at the top says what moved and since which deploy; deploys are markers on every chart.

![Backend tab of the payment service](docs/img/backend.png)

**What changed.** Everything around a moment, nearest first, with the faulty deploy marked critical.

![What changed drawer listing deploys and Kubernetes events](docs/img/what-changed.png)

**Error groups.** Every error counted and grouped; a resolved group that is thrown again shows as _Regressed_.

![Error groups with triage filters and a regressed group](docs/img/error-groups.png)

**Jobs & handlers and runtime.** Cron, event, queue and WebSocket handlers counted from every call; Node.js event loop, GC, heap and container resources over time.

![Jobs and handlers table and Node.js runtime charts](docs/img/jobs-handlers.png)

![Runtime and container resources](docs/img/runtime.png)

**Security.** CVEs in the running image with the packages the processes really load, and the whole fleet on one page.

![Security tab of the payment service](docs/img/security-service.png)

![Fleet security page](docs/img/security-fleet.png)

**Databases and queues.**

![Database servers page](docs/img/databases.png)

![Queues page](docs/img/queues.png)

**AI investigation.** Reads the numbers, traces, deploys and error groups, then names the cause and what to do next.

![AI investigation summary and evidence](docs/img/investigation.png)

![AI investigation likely cause and next steps](docs/img/investigation-cause.png)

## How it works

The plugin reads **derived metrics** from Mimir/Prometheus — not raw traces.
Your OTel pipeline (Tempo metrics-generator or OTel Collector spanmetrics/servicegraph
connectors) produces pre-aggregated span metrics and service graph metrics that
the plugin queries for dashboards. Traces come from Tempo, logs from Loki.

See [docs/configuration.md](https://github.com/nais/grafana-apm-app/blob/main/docs/configuration.md) for setup details and
[docs/metrics-reference.md](https://github.com/nais/grafana-apm-app/blob/main/docs/metrics-reference.md) for the full list of
expected metrics and labels.

## Prerequisites

- **Grafana** >= 13.0.0
- **Mimir** (or Prometheus) with span-derived metrics
- **Tempo** for distributed traces
- **Loki** for logs _(optional — needed for log correlation, Faro frontend data, issues/triage, and log patterns)_
- **nais API (Console) token** _(optional — needed for deploy/release tracking, regression detection, and the service scorecard's ownership card)_. See [Platform dependencies](#platform-dependencies) below; without it those features degrade silently (deploy markers/scorecard ownership simply don't appear).
- **Loki pattern ingester** _(optional — enables the Log Patterns view; the plugin falls back to client-side sampling when it's off)_
- **kube-state-metrics** exposed to tenant Grafana _(optional — powers the Jobs page; the page hides itself when the metrics aren't present)_
- **Pyroscope** datasource _(optional — the Profiling tab appears only when one is configured)_

### Platform dependencies

Several features reach the **nais API (Console) GraphQL endpoint** from the
plugin backend, authenticated with a bearer token:

- **Deploy/release tracking & regression detection** (`naissync.go`) — polls
  Console for deployments and writes deploy annotations.
- **Service scorecard ownership card** (`scorecard.go`) — resolves team, Slack
  channel, repo, and ingress URLs.

This requires two things in the platform:

1. **A Console API URL + token.** Set these either on the plugin **Configuration
   page** (the "nais API (optional)" fieldset) or via Grafana **provisioning**
   (`jsonData.naisApiUrl` + `secureJsonData.naisApiToken`). Both features are
   gated on the token and no-op cleanly when it is absent.
2. **Network policy (netpol) egress from the Grafana workload** to the nais API
   host. On nais this means an outbound-access rule allowing Grafana to reach
   the Console API endpoint; without it the backend's HTTPS calls time out and
   the dependent features stay empty (they never block the rest of the plugin).

See [infra/README.md](https://github.com/nais/grafana-apm-app/blob/main/infra/README.md) for the full platform-dependency list
and [docs/adr/0001](https://github.com/nais/grafana-apm-app/blob/main/docs/adr/0001-state-in-grafana-shared-db.md) for why triage
state needs Grafana annotation retention kept at keep-forever.

## Installation

Install the plugin in your Grafana instance:

```sh
grafana-cli plugins install nais-apm-app
```

Or set it as an environment variable for Docker deployments:

```sh
GF_INSTALL_PLUGINS=nais-apm-app
```

Then enable the plugin under **Administration > Plugins** in Grafana.

## Configuration

1. Go to the plugin's **Configuration** page
2. Enter datasource UIDs for Mimir, Tempo, and Loki
3. Click **Auto-detect capabilities** to verify connectivity and detect metric names
4. Save
5. _(Optional)_ To enable deploy/release tracking and the scorecard ownership
   card, fill the **nais API (optional)** fieldset (URL + token) — or provision
   `jsonData.naisApiUrl` / `secureJsonData.naisApiToken` — and ensure netpol
   egress from Grafana to the nais API host (see [Platform dependencies](#platform-dependencies))
6. _(Optional)_ To enable the AI investigation, set an Anthropic API key in the
   **AI investigation (optional)** fieldset — or provision
   `secureJsonData.anthropicApiKey` and, if needed, `jsonData.investigation`
   (`model`, `effort`, `maxRounds`, `context`). Grafana needs egress to
   `api.anthropic.com`. Runs are limited to Editors and Admins, use only
   read-only queries through Grafana's datasource proxy, and send the data they
   read to Anthropic.

For per-environment datasource overrides, authentication setup, and
troubleshooting, see [docs/configuration.md](https://github.com/nais/grafana-apm-app/blob/main/docs/configuration.md).

## Quick start (development)

```bash
git clone https://github.com/nais/grafana-apm-app.git
cd grafana-apm-app
pnpm install
mise run dev
```

Open `http://localhost:3000/a/nais-apm-app/services`.

`mise run dev` builds the plugin once, starts the full local stack, and watches
frontend changes. Use `mise run deploy` after changing Go code.

For Delve debugging, use the explicit debug task. It starts Grafana as root,
enables `SYS_PTRACE`, and exposes port 2345; do not use it outside local
development.

```bash
mise run dev:debug
```

If your Grafana provisioning uses external datasources, start only Grafana:

```bash
mise run dev:grafana
```

Override the Grafana port when 3000 is already in use:

```bash
GRAFANA_PORT=3001 mise run dev:grafana
```

Run local E2E tests against the selected port. Use one worker when Docker
memory is constrained:

```bash
GRAFANA_PORT=3001 PLAYWRIGHT_WORKERS=1 mise run e2e
```

For a demo with realistic traffic from the [OpenTelemetry Demo](https://opentelemetry.io/docs/demo/) microservices:

```bash
docker compose -f docker-compose.demo.yaml up
```

### Commands

The project uses [mise](https://mise.jdx.dev/) as task runner:

| Command                      | Description                                    |
| ---------------------------- | ---------------------------------------------- |
| `mise run all`               | Full check, test, and build pipeline           |
| `mise run check`             | Lint, typecheck, format, secrets, and metadata |
| `mise run test`              | Jest and Go tests with race detection          |
| `mise run build`             | Production frontend and backend build          |
| `mise run dev`               | Full stack with frontend watch mode            |
| `mise run dev:grafana`       | Grafana only with frontend watch mode          |
| `mise run dev:debug`         | Full stack with Delve and frontend watch mode  |
| `mise run deploy`            | Build and reload the plugin in Grafana only    |
| `mise run deploy:up`         | Build and start the full stack                 |
| `mise run deploy:up:grafana` | Build and start Grafana only                   |
| `mise run e2e`               | E2E against `GRAFANA_PORT` or `GRAFANA_URL`    |
| `mise run clean`             | Remove build artifacts and coverage            |

### Plugin signing

Allowed Grafana instance URLs are maintained in the GitHub Actions repository
variable `GRAFANA_PLUGIN_ROOT_URLS` as a single comma-separated line, without spaces,
line breaks, or a trailing comma. CI and both release workflows use this variable directly.

For manual local signing (`pnpm run sign`), set the `GRAFANA_PLUGIN_ROOT_URLS` environment
variable too. Signing stops if the value is missing.

## Architecture

```
src/
├── pages/
│   ├── ServiceInventory.tsx    # Service list with sparklines and health indicators
│   ├── ServiceOverview.tsx     # Per-service RED panels, traces, logs, operations
│   ├── NamespaceOverview.tsx   # Team/namespace page with stats, topology, services
│   ├── Dependencies.tsx        # Downstream dependency inventory
│   ├── DependencyDetail.tsx    # Per-dependency RED panels and operation breakdown
│   └── tabs/                   # Tab components for service detail
│       ├── ServerTab.tsx       # Operations: HTTP/gRPC/DB/client endpoint breakdown
│       ├── RuntimeTab.tsx      # Container, JVM, Go, Node.js runtime metrics
│       ├── FrontendTab.tsx     # Web Vitals, page performance, browser breakdown
│       ├── DependenciesTab.tsx # Per-service dependency list
│       ├── TracesTab.tsx       # Trace search and exploration
│       └── LogsTab.tsx         # Log viewer with severity filtering
├── components/
│   ├── AppConfig/              # Plugin configuration page
│   └── ServiceGraph/           # React Flow service map with ELK.js layout
├── api/
│   └── client.ts               # TypeScript API client for the Go backend
└── utils/                      # Query builders, formatters, constants
```

**Backend** (`pkg/`) — Go backend plugin that proxies and aggregates queries to
Mimir, Tempo, and Loki. Handles service discovery, capability detection, and
service graph data aggregation.

**Frontend** (`src/`) — React app using `@grafana/scenes` for panel rendering and
`@grafana/ui` for components.

## Documentation

**User docs** live on the Nais documentation site under
[doc.nais.io/observability/apm](https://doc.nais.io/observability/apm/) — how to
instrument, triage issues, create alerts, enable session replay, and collect
user feedback. Start with the
[Get started tutorial](https://doc.nais.io/observability/apm/tutorials/get-started/)
or [Track frontend errors](https://doc.nais.io/observability/apm/tutorials/track-frontend-errors/).

**Frontend SDK:** the [`@nais/apm`](https://github.com/nais/apm) client
instruments browser apps for the Frontend tab (errors, session replay, user
feedback) — see the [client API reference](https://doc.nais.io/observability/apm/reference/apm-client-api/).

**Operator/developer docs** for this repo:

| Document                                                                                                 | Contents                                                                    |
| -------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------- |
| [docs/configuration.md](https://github.com/nais/grafana-apm-app/blob/main/docs/configuration.md)         | Datasource setup, per-environment overrides, authentication, auto-detection |
| [docs/metrics-reference.md](https://github.com/nais/grafana-apm-app/blob/main/docs/metrics-reference.md) | Complete metrics, labels, dimensions, and query patterns reference          |
| [CONTRIBUTING.md](https://github.com/nais/grafana-apm-app/blob/main/CONTRIBUTING.md)                     | Development setup, code structure, testing, quality gates                   |
| [CHANGELOG.md](https://github.com/nais/grafana-apm-app/blob/main/CHANGELOG.md)                           | Release history                                                             |

## Contributing

See [CONTRIBUTING.md](https://github.com/nais/grafana-apm-app/blob/main/CONTRIBUTING.md).

## License

[Apache-2.0](https://github.com/nais/grafana-apm-app/blob/main/LICENSE)
