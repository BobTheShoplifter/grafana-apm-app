# Showcase stack

Every page of the app with realistic, anonymous data: for screenshots, demos and testing
changes against something richer than unit tests. Nothing in it describes a real system.

## What runs

- **The OpenTelemetry demo shop** (`docker-compose.demo.yaml`): about fifteen services in
  Go, Java, .NET, Python, Node, Rust, C++, Ruby and PHP with a load generator, Postgres,
  Valkey, and Kafka between checkout and the accounting and fraud-detection consumers. Real
  traces, logs and span metrics, through an OpenTelemetry Collector.
- **Grafana, Mimir, Tempo and Loki**, single-binary, with Tempo's local-blocks processor for
  TraceQL metrics. Only Grafana is published.
- **`scripts/showcase/fakegen.py`**: what a Kubernetes cluster would add, for the same service
  names: kube-state-metrics and cAdvisor series (pods, ReplicaSets and deploys, restarts with
  their reason, CPU and memory against requests and limits, an autoscaler), Trivy Operator's
  scans (counts and Critical/High CVEs per image), Node.js runtime metrics and NestJS job and
  handler counters for `frontend` and `payment`, Falco runtime events, Kubernetes Warning
  events and the loaded-packages reports.
- **postgres_exporter and redis_exporter** on the demo's own databases.

## Run it

```bash
pnpm install && pnpm run build
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/gpx_apm_linux_amd64 ./pkg
docker compose -p apm-showcase -f docker-compose.demo.yaml -f docker-compose.showcase.yaml up -d
```

Open <http://localhost:3400> (anonymous admin; `SHOWCASE_PORT` changes the port). Give it an
hour: charts fill from the moment the stack starts.

**AI investigation:** put `ANTHROPIC_API_KEY=...` in `showcase.env` or `.env` (both gitignored) before
`up`, or `up -d grafana` again after adding it.

## The incident

```bash
scripts/showcase/incident.sh          # payment 1.5.0: a new image with one more CVE, payments fail
scripts/showcase/incident.sh recover  # payment 1.5.1: the fix
```

After the incident the app shows:

- a deploy marker on payment's and checkout's charts, the error spike, and the version in
  Deployment compare;
- What changed: the rollout, a failing readiness probe, and an engineer's shell in the new
  pod (Falco);
- Jobs & handlers: the refund consumer failing, its latency up;
- Node.js runtime: the heap climbing toward its limit, event-loop delay up;
- Security: the new image's extra CVE (`jsonwebtoken`), loaded at runtime;
- an AI investigation of checkout or payment that ties it together.

Before it, the window already holds: an OOMKilled restart of recommendation, Falco alerts
(a binary dropped and run in image-provider, a sensitive file read in product-catalog,
shells in frontend), and an exposed secret in image-provider's image.

## Stop

```bash
docker compose -p apm-showcase -f docker-compose.demo.yaml -f docker-compose.showcase.yaml down -v
```
