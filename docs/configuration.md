# Configuration

How to set up datasources, authentication, and per-environment overrides for
the Nais APM app. For the full list of expected metrics and labels, see
[metrics-reference.md](metrics-reference.md).

---

## Datasources

The plugin needs three Grafana datasources:

| Signal  | Type       | Default UID | Purpose                                                       |
| ------- | ---------- | ----------- | ------------------------------------------------------------- |
| Metrics | Prometheus | `mimir`     | Span metrics, service graph, browser metrics, runtime metrics |
| Traces  | Tempo      | `tempo`     | Trace detail, exemplar links                                  |
| Logs    | Loki       | `loki`      | Faro browser telemetry, application logs                      |

### Setup

1. Go to the plugin's **Configuration** page
2. Enter datasource UIDs for Mimir, Tempo, and Loki
3. Click **Auto-detect capabilities** to verify connectivity and detect metric names
4. Save

---

## Auto-Detection

On startup (and when you click **Auto-detect**), the plugin probes Mimir to
discover which metrics exist. This determines which features are enabled.

### What Gets Detected

| Setting              | Values                                                               | How                                                                                                       |
| -------------------- | -------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| Metric namespace     | `traces_span_metrics`, `traces_spanmetrics`, `spanmetrics`, _(bare)_ | Probes `{ns}_calls_total` in order                                                                        |
| Duration unit        | `ms` or `s`                                                          | Probes `{ns}_duration_milliseconds_bucket` then `{ns}_duration_seconds_bucket` then `{ns}_latency_bucket` |
| Service graph prefix | `traces_service_graph` or `service_graph`                            | Probes `{pfx}_request_total`                                                                              |

See [metrics-reference.md — Auto-Detection](metrics-reference.md#auto-detection--capabilities)
for the full probe order.

### Manual Override

If auto-detection fails (e.g., restricted Mimir access), you can set the
namespace and duration unit manually on the plugin configuration page.

---

## Per-Environment Datasource Overrides

If you run separate Tempo/Loki instances per environment (e.g., `dev-gcp`,
`prod-gcp`), you can configure per-environment overrides. When a user selects
an environment filter, trace and log links will route to the matching
datasource instead of the default.

Each override maps an environment name (matching `deployment.environment`) to
a Tempo UID and/or Loki UID:

```json
{
  "tracesDataSource": {
    "uid": "tempo",
    "type": "tempo",
    "byEnvironment": {
      "dev-gcp": { "uid": "dev-gcp-tempo", "type": "tempo" },
      "prod-gcp": { "uid": "prod-gcp-tempo", "type": "tempo" }
    }
  },
  "logsDataSource": {
    "uid": "loki",
    "type": "loki",
    "byEnvironment": {
      "dev-gcp": { "uid": "dev-gcp-loki", "type": "loki" },
      "prod-gcp": { "uid": "prod-gcp-loki", "type": "loki" }
    }
  }
}
```

When a user selects an environment filter, the app resolves the matching
datasource UID. If no override exists, the default datasource is used.

Trace queries are not filtered by environment: an environment's traces are its
own only when its Tempo override is a datasource no other environment uses.
Otherwise the Traces, Backend and Database tabs say that what they read from
traces covers every environment.

### Alert notification environment

Grafana alert templates use the selected **data environment** to filter
metrics/logs and build APM links. Notification policies can use different
environment names. Configure `alertRoutingEnvironments` in plugin `jsonData`
(or the **Alert routing env** field under Per-Environment Datasources) to
translate only the alert's `env` label:

```yaml
alertRoutingEnvironments:
  dev: dev-gcp
  prod: prod-gcp
```

In NAV Cloud, `dev-fss` and `prod-fss` already match the Console notification
policy names and need no overrides. An unmapped environment uses its data name
as the `env` label. Check Grafana's **Preview routing** for the selected team and
environment before saving; the mapping does not change existing alert rules or
rules with a directly selected contact point.

### Queue broker metrics

The Queues page reads the message broker's own metrics when it exports them
(RabbitMQ's Prometheus plugin: `rabbitmq_detailed_queue_messages_ready`,
`..._messages_unacked` and `..._consumers` from `/metrics/detailed`, or the same
`rabbitmq_queue_*` gauges with a `queue` label from per-object metrics). These
series carry the broker's labels, not the environment of the services that use
it. When they carry the environment label too, the page uses it. Otherwise,
`queueBrokerSelectors` in plugin `jsonData` ties each environment to the
broker's series with PromQL label matchers:

```yaml
queueBrokerSelectors:
  prod: 'cluster="prod-eu"'
  dev: 'cluster="dev-eu", namespace="rabbitmq"'
```

Without an entry, a queue's backlog and consumer count are matched by queue
name on every broker, and the page says so. Queues only the broker knows (no
producer or consumer spans) are listed when they hold messages or had
consumers in the window, only for "All environments" or a scoped environment.

### Database exporters

The Databases page and a service's Database tab read the database servers' own
exporters when they are scraped into the metrics store: mysqld_exporter
(`mysql_*`), redis_exporter (`redis_*`) and CloudNativePG (`cnpg_*`). Nothing
needs configuring; a store without them simply shows no servers of that kind.
What helps:

- **Which services use a server** is only shown when certain. A label on the
  exporter's scrape target carrying the address the apps connect to (e.g. a
  relabel that copies the target's address into an `address` label) ties a
  server exactly; without it, in-cluster service names and, for MySQL, the
  statements the server ran are used, and anything else is left untied with
  the reason.
- **A server's name** is the database's address when its exporter's series
  carry it: an address label (`address`, `addr`, or a name ending in
  `_address` or `_addr`, such as `db_address`), or postgres_exporter's own
  `server` label on `pg_static`. Otherwise it is the exporter's job (a
  multi-target exporter's target address for its targets). Loopback
  addresses and addresses on the exporter's own port are not used. The name
  is for display: the server's id in URLs does not change with it.
- **MySQL statements** come from `performance_schema` digests
  (`--collect.perf_schema.eventsstatements`). The exporter cuts digest texts
  at `--collect.perf_schema.eventsstatements.digest_text_limit` (120 by
  default); long statements cut at the same point cannot be matched to the
  services that run them, so a higher limit (e.g. 1024) matches more. Table
  and index I/O need `--collect.perf_schema.tableiowaits` and `indexiowaits`.
- **CloudNativePG** clusters are told apart by the Kubernetes cluster label of
  their series. CloudNativePG sets its own `cluster` label on
  `cnpg_collector_up`; the other series keep the store's one.

### Security (Trivy Operator and Falco)

The Security page and a service's Security tab are optional: they appear when
either source is found, and each part shows only with its source.

- **Vulnerabilities** come from [Trivy Operator](https://github.com/aquasecurity/trivy-operator)'s
  Prometheus metrics (`trivy_image_vulnerabilities`, `trivy_image_exposedsecrets`).
  A service's images are the digests its pods ran (kube-state-metrics'
  `kube_pod_container_info` `image_id`, for the container named after the
  service), so old ReplicaSets that still hold a report do not count.
- **The CVE list** (package, installed and fixed version, score) needs the
  operator's per-vulnerability metric, `operator.metricsVulnIdEnabled: true`.
  It is one series per CVE per image; to keep the cost down, keep only the
  severities you want listed with a metric relabeling on its ServiceMonitor
  (the counts always cover every severity):

  ```yaml
  serviceMonitor:
    endpointAdditionalProperties:
      metricRelabelings:
        - sourceLabels: [__name__, severity]
          regex: 'trivy_vulnerability_id;(Medium|Low|Unknown|)'
          action: drop
  ```

- **Loaded at runtime:** a CVE is marked loaded when the service's processes report loading
  that package version: log lines with `"event":"loaded_packages"` and a `packages` array of
  `name@version` (at most 100 per line, one `batch` id per report), read from the service's
  container logs over the last 75 minutes. The Node instrumentation used here logs them a
  minute after start and then hourly; any runtime can log the same shape. Only CVEs in an
  application's dependencies (npm, Python, Java, Go, ... packages) are marked: the image's OS
  packages are never in a report, so theirs are marked neither loaded nor not loaded. When the
  Trivy metrics carry no `package_type` label (trivy-operator's default), a CVE is marked only
  when the report names its package at some version; the others are left unmarked.
- **Runtime threats** are [Falco](https://falco.org) events shipped to Loki by
  falcosidekick's Loki output, which labels each with `rule`, `priority`,
  `k8s_ns_name` and `k8s_pod_name`. An event is tied to a service by the
  `container_name=` field of its text (Falco's default `append_output` adds the
  container fields). Events of priority Warning and above also show in What
  changed.
- **Scoping to an environment:** neither source carries the environment label.
  `clusterSelectors` in plugin `jsonData` adds label matchers per environment
  to the metrics and log queries alike (`queueBrokerSelectors` is used when an
  environment has no entry); without either, the namespace alone scopes them:

  ```yaml
  clusterSelectors:
    prod: 'cluster="prod-eu"'
  ```

---

## Authentication

When Grafana runs behind an OAuth2 proxy (e.g., Wonderwall on Nais), the
plugin backend cannot use forwarded browser cookies for internal API calls
because the cookies belong to the proxy, not to Grafana itself.

### Option 1 — Auto-managed (recommended, Grafana 10.3+)

Enable Grafana's `externalServiceAccounts` feature toggle and set
`auth.managed_service_accounts_enabled = true` in `grafana.ini`. The plugin
will automatically receive a managed service account token — no manual
configuration needed.

### Option 2 — Manual service account token

1. Go to **Administration > Service accounts** and create a new account
2. Assign **Viewer** role (only read access to datasources is needed)
3. Generate a token (starts with `glsa_`)
4. Paste it into the **Grafana Service Account Token** field on the plugin
   configuration page

### When Auth Is Not Needed

Auth is not needed for local development with anonymous auth or when Grafana
handles authentication directly (no OAuth2 proxy in front).

The plugin uses a 3-tier fallback: auto-managed token → manual token →
forwarded user headers.

---

## Deploy Annotations

Time-series panels on the Backend (RED) and Frontend tabs render deploy markers from
Grafana **organization annotations** tagged `nais-apm:deploy`,
`service:<app>`, `namespace:<ns>`, `env:<env>`, and `version:<sha>`. The
plugin queries the built-in `grafana` annotations datasource filtered by the
`nais-apm:deploy` and `service:` tags (plus `env:` when an environment filter
is selected); the marker tooltip shows the annotation text, which carries the
deployed version and a link to the triggering workflow. To produce these
annotations from CI, use the reusable GitHub Action in
[`infra/actions/apm-deploy-annotation`](../infra/actions/apm-deploy-annotation/action.yml)
after a successful deploy — it POSTs one annotation to `/api/annotations`
using a service-account token with the `annotations:create` permission. No
plugin configuration is required; markers appear as soon as annotations exist.

---

## Source Code Links

Stack frames (error tracking on the Backend tab, the exception drawer) and profile functions
(code hotspots, a deploy's "What changed in the code") open the file and line in the
repository **at the commit that ran**, on GitHub or GitLab. A frame links only when all of
this is known; otherwise it stays plain text — never a branch, never a guess.

**The commit** comes from the telemetry of the version (`service.version`), first match wins:

1. the OpenTelemetry resource attributes `vcs.ref.head.revision` (and
   `vcs.repository.url.full`) on its spans, e.g.
   `OTEL_RESOURCE_ATTRIBUTES=vcs.ref.head.revision=<sha>,vcs.repository.url.full=https://github.com/example/orders`;
2. Pyroscope's source-code labels on its profiles: `service_git_ref`, `service_repository`
   and `service_root_path` (the service's directory in a monorepo);
3. `service.version` itself, when it is a full 40-character commit sha (bare, or `sha-<sha>`).
   An image digest (`sha256:…`, `sha-<12 hex>`) is not a commit and gives no link.

**The repository** is the telemetry's when it names one, else the plugin setting
(`jsonData.sourceCode`, under *Source code links* on the configuration page):

```json
"sourceCode": {
  "repositoryTemplate": "https://github.com/example/{service}",
  "repositories": {
    "orders": { "url": "https://github.com/example/shop", "path": "services/orders" },
    "payments/refunds": { "url": "https://gitlab.com/example/refunds" }
  }
}
```

**The path** is the frame's file mapped into the repository: the usual container app
directories (`/app/`, `/usr/src/app/`, `/workspace/`, …) and paths relative to the working
directory are repository paths; Go module paths under the repository's own path are too.
Dependencies, the runtime and **compiled output** (`dist/`, `build/`, `.next/`) never link:
their lines are not the source's. For Node services that means:

- stack traces: start Node with `--enable-source-maps` (e.g. `NODE_OPTIONS=--enable-source-maps`)
  and ship the `.map` files in the image, so frames name `src/*.ts` and its lines;
- profiles: give the Pyroscope Node SDK a source mapper
  (`sourceMapper: await SourceMapper.create(['.'])`), with the same `.map` files.

The views say so when a service's frames are compiled JavaScript. A version's commit is
looked up once (one span of the version, one Pyroscope label query) and kept for a day.

---

## Framework Detection Troubleshooting

The service list shows a **type badge** (Ktor, Spring, Node.js, Go) next to
services where the framework can be detected from Prometheus metrics. If your
service doesn't show a badge:

1. **No Prometheus scraping** — detection metrics come from application-emitted
   Prometheus metrics (not OTel span metrics). Your pod must be scraped by
   Prometheus with `app` and `namespace` labels.
2. **Missing instrumentation library** — for JVM apps, you need Micrometer
   (typically via Spring Boot Actuator or Ktor metrics plugin). For Node.js,
   `prom-client` or the OTel Prometheus exporter. For Go, `prometheus/client_golang`.
3. **Label mismatch** — the `app` label on your Prometheus metrics must match
   the `service_name` on your OTel span metrics. In Nais, both default to the
   application name from `nais.yaml`.

See [metrics-reference.md — Framework Detection](metrics-reference.md#framework-detection)
for the full list of detection metrics.

---

## Metrics Pipeline

The plugin reads pre-aggregated **span metrics** and **service graph metrics**
from Mimir, not raw traces. These can be produced two ways:

### Option A: Tempo metrics-generator (recommended)

Tempo's built-in [metrics-generator](https://grafana.com/docs/tempo/latest/metrics-generator/)
derives metrics from ingested traces and remote-writes them to Mimir. This is
the approach used in production at Nav.

### Option B: OTel Collector connectors

The OTel Collector can generate equivalent metrics using the
[spanmetrics](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/connector/spanmetricsconnector)
and [servicegraph](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/connector/servicegraphconnector)
connectors. This is the approach used in the local dev setup.

See [metrics-reference.md](metrics-reference.md) for detailed collector
configuration and the full set of required dimensions.
