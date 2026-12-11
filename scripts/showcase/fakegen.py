#!/usr/bin/env python3
"""Synthetic platform telemetry for the showcase stack.

The OpenTelemetry demo shop sends real traces, logs and span metrics. What a Kubernetes
cluster would add around it does not exist in Docker, so this makes it up, consistently and
for the same service names:

  /metrics (scraped by the Prometheus agent)
    kube-state-metrics and cAdvisor series: pods, ReplicaSets (deploys), nodes, autoscaler,
      restarts with their reason, CPU and memory with requests and limits
    Trivy Operator: per-image vulnerability counts and the Critical/High CVEs
    Node.js runtime metrics (prom-client names) and NestJS job/handler counters for the
      Node services
  Loki (pushed)
    Falco runtime events, Kubernetes Warning events, and the loaded-packages report lines

POST /deploy?service=payment&version=1.5.0 rolls a service out: a new ReplicaSet, new pods
and a new image (with its own CVEs). scripts/showcase/incident.sh calls it.

Standard library only. Every value is invented; nothing here describes a real system.
"""

import hashlib
import json
import math
import os
import random
import threading
import time
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

NAMESPACE = os.environ.get("NAMESPACE", "opentelemetry-demo")
ENVIRONMENT = os.environ.get("ENVIRONMENT", "production")
LOKI = os.environ.get("LOKI_PUSH_URL", "http://loki:3100/loki/api/v1/push")
PORT = int(os.environ.get("PORT", "9100"))
# The cluster label a cluster's log shippers add (the Prometheus agent adds it to the metrics).
CLUSTER = os.environ.get("CLUSTER", "demo-eu-1")
REGISTRY = "registry.example.com/shop"
NODES = ["node-pool-a-7xk2p", "node-pool-a-9fq4m", "node-pool-b-2hd8c"]
START = time.time()

rnd = random.Random(42)


def h(*parts, n=10):
    return hashlib.sha256("|".join(map(str, parts)).encode()).hexdigest()[:n]


def digest(service, version):
    return "sha256:" + hashlib.sha256(f"{service}@{version}".encode()).hexdigest()


# --- The services ---------------------------------------------------------------------------

# name: language, replicas, version, CPU request (cores), memory request and limit (MiB),
# typical working set (MiB)
SERVICES = {
    "frontend": ("nodejs", 3, "2.3.1", 0.25, 256, 512, 210),
    "payment": ("nodejs", 2, "1.4.2", 0.1, 128, 256, 120),
    "checkout": ("go", 2, "3.1.0", 0.1, 64, 128, 38),
    "cart": ("dotnet", 2, "2.0.4", 0.2, 160, 320, 140),
    "product-catalog": ("go", 2, "1.9.3", 0.1, 32, 64, 22),
    "currency": ("cpp", 1, "1.2.0", 0.05, 32, 64, 12),
    "shipping": ("rust", 1, "1.4.1", 0.05, 32, 64, 9),
    "quote": ("php", 1, "1.1.7", 0.05, 64, 128, 41),
    "email": ("ruby", 1, "1.3.0", 0.05, 128, 256, 88),
    "recommendation": ("python", 2, "2.2.0", 0.1, 160, 256, 150),
    "ad": ("java", 1, "1.6.2", 0.2, 384, 512, 330),
    "accounting": ("dotnet", 1, "1.0.9", 0.1, 160, 256, 120),
    "fraud-detection": ("java", 1, "1.2.5", 0.2, 384, 512, 300),
    "image-provider": ("nginx", 1, "1.27.3", 0.02, 16, 32, 6),
}
NODE_SERVICES = ["frontend", "payment"]


class Pod:
    def __init__(self, name, node, started):
        self.name = name
        self.node = node
        self.started = started
        self.restarts = 0
        self.last_reason = ""
        self.last_terminated = 0.0


class Service:
    def __init__(self, name, spec):
        self.name = name
        self.lang, self.replicas, self.version, self.cpu_req, self.mem_req, self.mem_limit, self.mem_base = spec
        self.replicasets = []  # (name, created, version)
        self.pods = []
        self.cpu = {}  # pod -> cumulative CPU seconds
        # Started a day or two ago, at a different time for each.
        self._rollout(self.version, START - rnd.uniform(26, 50) * 3600)

    def _rollout(self, version, at):
        rs = f"{self.name}-{h(self.name, version)}"
        self.replicasets.append((rs, at, version))
        self.version = version
        self.pods = [Pod(f"{rs}-{h(rs, i, n=5)}", NODES[(i + len(self.name)) % len(NODES)], at + i * 7)
                     for i in range(self.replicas)]
        self.cpu = {p.name: 0.0 for p in self.pods}

    def deploy(self, version):
        self._rollout(version, time.time())

    @property
    def rs(self):
        return self.replicasets[-1][0]


services = {n: Service(n, s) for n, s in SERVICES.items()}
lock = threading.Lock()

# A restart a while ago, so What changed and the Restarts card have something: recommendation was
# OOMKilled 40 minutes before the stack started.
_reco = services["recommendation"].pods[0]
_reco.restarts, _reco.last_reason, _reco.last_terminated = 1, "OOMKilled", START - 40 * 60

# --- Trivy: the CVEs of each image ----------------------------------------------------------

# Real advisories, at package versions they affect, so the list reads like a real scan.
# (id, severity, package, installed, fixed, score, title, package type)
NODE_CVES = [
    ("CVE-2021-23337", "High", "lodash", "4.17.20", "4.17.21", 7.2, "lodash: command injection via template", "node-pkg"),
    ("CVE-2022-24999", "High", "qs", "6.10.1", "6.10.3, 6.9.7", 7.5, "qs: prototype pollution via the __proto__ key", "node-pkg"),
    ("CVE-2024-37890", "High", "ws", "8.16.0", "8.17.1, 7.5.10", 7.5, "ws: denial of service with many HTTP headers", "node-pkg"),
    ("CVE-2022-25883", "High", "semver", "7.3.8", "7.5.2, 6.3.1", 7.5, "semver: regular expression denial of service", "node-pkg"),
    ("CVE-2023-45133", "Critical", "@babel/traverse", "7.22.5", "7.23.2", 9.3, "babel: arbitrary code execution when compiling crafted code", "node-pkg"),
]
# Only in payment 1.5.0: the new release pulls an old jsonwebtoken back in.
NODE_CVES_150 = [
    ("CVE-2022-23540", "High", "jsonwebtoken", "8.5.1", "9.0.0", 7.6, "jsonwebtoken: insecure default algorithm in verify()", "node-pkg"),
]
GO_CVES = [
    ("CVE-2023-44487", "High", "golang.org/x/net", "v0.15.0", "0.17.0", 7.5, "HTTP/2 rapid reset can cause excessive work", "gobinary"),
    ("CVE-2023-39325", "High", "golang.org/x/net", "v0.15.0", "0.17.0", 7.5, "net/http, x/net/http2: rapid stream resets cause excessive work", "gobinary"),
]
JAVA_CVES = [
    ("CVE-2022-42889", "Critical", "org.apache.commons:commons-text", "1.9", "1.10.0", 9.8, "commons-text: variable interpolation allows code execution", "jar"),
]


def cves_for(service, version):
    s = services[service]
    if s.lang == "nodejs":
        out = list(NODE_CVES)
        if service == "payment" and version >= "1.5.0":
            out += NODE_CVES_150
        return out
    if s.lang == "go":
        return list(GO_CVES)
    if s.lang == "java":
        return list(JAVA_CVES)
    return []


def other_counts(service, version):
    """Medium, Low and Unknown counts (not listed one by one)."""
    r = random.Random(int(h(service, version), 16))
    base = {"nodejs": 40, "go": 12, "java": 30, "dotnet": 18, "python": 25}.get(services[service].lang, 8)
    return {"Medium": base + r.randint(0, 9), "Low": base // 2 + r.randint(0, 5), "Unknown": r.randint(0, 6)}


# Which packages the Node processes load. @babel/traverse and semver are build tools: in the
# image, never loaded.
BASE_PACKAGES = [
    "@grpc/grpc-js@1.10.9", "@grpc/proto-loader@0.7.13", "@opentelemetry/api@1.9.0",
    "@opentelemetry/sdk-node@0.52.1", "@opentelemetry/instrumentation-http@0.52.1",
    "@opentelemetry/exporter-trace-otlp-grpc@0.52.1", "express@4.21.2", "body-parser@1.20.3",
    "qs@6.10.1", "lodash@4.17.20", "ws@8.16.0", "pino@9.3.2", "pino-std-serializers@7.0.0",
    "uuid@10.0.0", "long@5.2.3", "protobufjs@7.3.2", "debug@4.3.6", "ms@2.1.3", "mime-types@2.1.35",
    "cookie@0.6.0", "send@0.19.0", "on-finished@2.4.1", "statuses@2.0.1", "http-errors@2.0.0",
    "card-validator@10.0.0", "simple-card-validator@1.1.0", "@openfeature/server-sdk@1.15.0",
    "@openfeature/flagd-provider@0.13.0", "semver-compare@1.0.0",
]


def loaded_packages(service, version):
    pkgs = list(BASE_PACKAGES)
    if service == "payment" and version >= "1.5.0":
        pkgs.append("jsonwebtoken@8.5.1")
    if service == "frontend":
        pkgs += ["next@14.2.15", "react@18.3.1", "react-dom@18.3.1", "styled-components@6.1.12"]
    return sorted(pkgs)


# --- Metrics --------------------------------------------------------------------------------

class Counters:
    """Cumulative counters advanced on every scrape."""

    def __init__(self):
        self.values = {}
        self.last = time.time()

    def add(self, key, amount):
        self.values[key] = self.values.get(key, 0.0) + amount


counters = Counters()


def esc(v):
    return str(v).replace("\\", "\\\\").replace('"', '\\"').replace("\n", "\\n")


def lbl(**kv):
    return "{" + ",".join(f'{k}="{esc(v)}"' for k, v in kv.items()) + "}"


def wave(period_s, phase=0.0):
    return math.sin((time.time() - START) / period_s * 2 * math.pi + phase)


def since_deploy(s):
    return time.time() - s.replicasets[-1][1]


def render():
    out = []
    now = time.time()
    dt = max(1.0, now - counters.last)
    counters.last = now

    def m(name, labels, value):
        out.append(f"{name}{lbl(**labels)} {value}")

    for node in NODES:
        m("kube_node_info", dict(node=node, kernel_version="6.12.8", os_image="Ubuntu 24.04", kubelet_version="v1.33.4",
                                 container_runtime_version="containerd://2.0.5"), 1)
        m("kube_node_created", dict(node=node), int(START - 9 * 86400 - NODES.index(node) * 3600))
        m("kube_node_spec_unschedulable", dict(node=node), 0)

    with lock:
        for s in services.values():
            ns = NAMESPACE
            m("kube_deployment_spec_replicas", dict(namespace=ns, deployment=s.name), s.replicas)
            for rs, created, version in s.replicasets:
                m("kube_replicaset_created", dict(namespace=ns, replicaset=rs), int(created))
                m("kube_replicaset_owner", dict(namespace=ns, replicaset=rs, owner_kind="Deployment", owner_name=s.name,
                                                owner_is_controller="true"), 1)
                running = rs == s.rs
                m("kube_replicaset_status_replicas", dict(namespace=ns, replicaset=rs), s.replicas if running else 0)
                # Trivy keeps a report per ReplicaSet while it exists.
                d = digest(s.name, version)
                base = dict(namespace=ns, name=f"replicaset-{rs}-{s.name}", resource_kind="ReplicaSet", resource_name=rs,
                            container_name=s.name, image_registry="registry.example.com", image_repository=f"shop/{s.name}",
                            image_tag=version, image_digest=d)
                cves = cves_for(s.name, version)
                counts = {"Critical": 0, "High": 0}
                for c in cves:
                    counts[c[1]] = counts.get(c[1], 0) + 1
                counts.update(other_counts(s.name, version))
                for sev, n in counts.items():
                    m("trivy_image_vulnerabilities", dict(base, severity=sev), n)
                m("trivy_image_exposedsecrets", dict(base, severity="High"), 1 if s.name == "image-provider" else 0)
                for (cid, sev, pkg, inst, fixed, score, title, ptype) in cves:
                    m("trivy_vulnerability_id", dict(base, vuln_id=cid, severity=sev, resource=pkg, installed_version=inst,
                                                     fixed_version=fixed, vuln_score=score, vuln_title=title,
                                                     package_type=ptype, published_date="2023-10-16T00:00:00Z"), 1)

            for i, p in enumerate(s.pods):
                pl = dict(namespace=ns, pod=p.name, container=s.name)
                m("kube_pod_info", dict(namespace=ns, pod=p.name, node=p.node, created_by_kind="ReplicaSet",
                                        created_by_name=s.rs, host_ip=f"10.0.{NODES.index(p.node)}.{10 + i}"), 1)
                m("kube_pod_created", dict(namespace=ns, pod=p.name), int(p.started))
                m("kube_pod_container_info", dict(pl, image=f"{REGISTRY}/{s.name}:{s.version}",
                                                  image_spec=f"{REGISTRY}/{s.name}:{s.version}",
                                                  image_id=f"{REGISTRY}/{s.name}@{digest(s.name, s.version)}",
                                                  container_id=f"containerd://{h(p.name, n=24)}"), 1)
                m("kube_pod_container_status_running", pl, 1)
                m("kube_pod_container_status_restarts_total", pl, p.restarts)
                if p.last_reason:
                    m("kube_pod_container_status_last_terminated_reason", dict(pl, reason=p.last_reason), 1)
                    m("kube_pod_container_status_last_terminated_timestamp", pl, int(p.last_terminated))
                    m("kube_pod_container_status_last_terminated_exitcode", pl, 137 if p.last_reason == "OOMKilled" else 1)
                for res, req, lim, unit in (("cpu", s.cpu_req, s.cpu_req * 4, "core"),
                                            ("memory", s.mem_req * 2**20, s.mem_limit * 2**20, "byte")):
                    m("kube_pod_container_resource_requests", dict(pl, resource=res, unit=unit, node=p.node), req)
                    m("kube_pod_container_resource_limits", dict(pl, resource=res, unit=unit, node=p.node), lim)
                load = 1 + 0.35 * wave(3600, i) + rnd.uniform(-0.05, 0.05)
                busy = s.cpu_req * 0.6 * load
                if s.name == "payment" and s.version >= "1.5.0":
                    busy *= 1.8
                s.cpu[p.name] = s.cpu.get(p.name, 0.0) + busy * dt
                m("container_cpu_usage_seconds_total", pl, round(s.cpu[p.name], 3))
                counters.add(("throttle", p.name), max(0.0, busy - s.cpu_req * 3.5) * dt)
                m("container_cpu_cfs_throttled_seconds_total", pl, round(counters.values[("throttle", p.name)], 3))
                mem = s.mem_base * (1 + 0.06 * wave(1800, i)) * 2**20
                if s.name == "payment" and s.version >= "1.5.0":
                    mem *= 1 + min(0.6, since_deploy(s) / 3600)  # the new release leaks
                m("container_memory_working_set_bytes", pl, int(mem))
                m("container_memory_usage_bytes", pl, int(mem * 1.15))

            if s.name == "frontend":
                desired = 3 + (1 if wave(5400) > 0.6 else 0)
                hpa = dict(namespace=ns, horizontalpodautoscaler=s.name)
                m("kube_horizontalpodautoscaler_info", dict(hpa, scaletargetref_kind="Deployment", scaletargetref_name=s.name), 1)
                m("kube_horizontalpodautoscaler_spec_min_replicas", hpa, 3)
                m("kube_horizontalpodautoscaler_spec_max_replicas", hpa, 8)
                m("kube_horizontalpodautoscaler_status_desired_replicas", hpa, desired)
                m("kube_horizontalpodautoscaler_status_current_replicas", hpa, desired)

        for name in NODE_SERVICES:
            node_runtime(services[name], m, dt)
        nest_handlers(services["payment"], m, dt)
    return "\n".join(out) + "\n"


def node_runtime(s, m, dt):
    leak = 1 + (min(0.8, since_deploy(s) / 2400) if s.name == "payment" and s.version >= "1.5.0" else 0)
    for i, p in enumerate(s.pods):
        rl = dict(app=s.name, namespace=NAMESPACE, deployment_environment=ENVIRONMENT, pod=p.name, instance=f"{p.name}:9464")
        used = s.mem_base * 0.55 * (1 + 0.15 * abs(wave(600, i))) * leak * 2**20
        m("nodejs_heap_size_used_bytes", rl, int(used))
        m("nodejs_heap_size_total_bytes", rl, int(used * 1.3))
        m("nodejs_heap_size_limit_bytes", rl, int(s.mem_limit * 0.75 * 2**20))
        m("nodejs_external_memory_bytes", rl, int(18 * 2**20))
        m("process_resident_memory_bytes", rl, int(used * 1.9))
        lag = 0.011 + 0.004 * abs(wave(900, i)) + (0.02 if s.name == "payment" and s.version >= "1.5.0" else 0)
        m("nodejs_eventloop_delay_p50_seconds", rl, round(lag * 0.6, 5))
        m("nodejs_eventloop_delay_p90_seconds", rl, round(lag * 0.9, 5))
        m("nodejs_eventloop_delay_p99_seconds", rl, round(lag * 1.6, 5))
        m("nodejs_eventloop_delay_mean_seconds", rl, round(lag * 0.65, 5))
        m("nodejs_eventloop_utilization_ratio", rl, round(0.18 + 0.1 * abs(wave(1200, i)), 3))
        m("nodejs_active_handles", rl, 42 + i)
        m("nodejs_active_requests", rl, 3 + int(abs(wave(300, i)) * 4))
        m("nodejs_version_info", dict(rl, version="v24.11.1", major="24", minor="11", patch="1"), 1)
        counters.add(("cpu", p.name), 0.08 * dt * (2 if leak > 1 else 1))
        m("process_cpu_seconds_total", rl, round(counters.values[("cpu", p.name)], 3))
        m("process_open_fds", rl, 37 + i)
        m("process_max_fds", rl, 1048576)
        for kind, rate in (("minor", 0.8), ("major", 0.05), ("incremental", 0.3)):
            key = ("gc", p.name, kind)
            counters.add(key + ("count",), rate * dt)
            counters.add(key + ("sum",), rate * dt * (0.002 if kind != "major" else 0.03) * leak)
            gl = dict(rl, kind=kind)
            m("nodejs_gc_duration_seconds_count", gl, round(counters.values[key + ("count",)], 2))
            m("nodejs_gc_duration_seconds_sum", gl, round(counters.values[key + ("sum",)], 4))


# Payment's entry points other than HTTP: (type, controller, handler, calls/s, p50 s, error share)
HANDLERS = [
    ("cron", "SettlementJob", "settleBatch", 1 / 60, 0.42, 0.0),
    ("cron", "ExchangeRateRefresher", "refresh", 1 / 30, 0.08, 0.002),
    ("rmq", "RefundConsumer", "handle", 0.6, 0.035, 0.004),
    ("event", "FraudCheckListener", "onPaymentAuthorized", 1.4, 0.006, 0.0),
    ("ws", "PaymentStatusGateway", "subscribe", 0.9, 0.003, 0.0),
]
BUCKETS = [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]


def nest_handlers(s, m, dt):
    bad = s.version >= "1.5.0"
    labels = dict(app=s.name, namespace=NAMESPACE, deployment_environment=ENVIRONMENT)
    for typ, ctrl, handler, rate, p50, err in HANDLERS:
        if bad and typ == "rmq":
            err = 0.12  # refunds fail against the broken payment path
        calls = rate * dt
        for outcome, share in (("success", 1 - err), ("error", err)):
            if share <= 0:
                continue
            key = ("calls", typ, ctrl, handler, outcome)
            counters.add(key, calls * share)
            m("nestjs_handler_calls_total", dict(labels, type=typ, controller=ctrl, handler=handler, outcome=outcome),
              round(counters.values[key], 2))
            for le in BUCKETS + ["+Inf"]:
                frac = 1.0 if le == "+Inf" else 1 / (1 + math.exp(-(math.log(le) - math.log(p50 * (1.6 if bad else 1))) * 2.2))
                bkey = ("dur", typ, ctrl, handler, outcome, le)
                counters.add(bkey, calls * share * frac)
                m("nestjs_handler_duration_seconds_bucket",
                  dict(labels, type=typ, controller=ctrl, handler=handler, outcome=outcome, le=le),
                  round(counters.values[bkey], 2))
    if bad:
        counters.add(("exc", "rmq", "PaymentDeclinedError"), 0.6 * 0.12 * dt)
    counters.add(("exc", "cron", "TimeoutError"), 0.0005 * dt)
    for (_, typ, exc), v in [(k, v) for k, v in counters.values.items() if k[0] == "exc"]:
        m("nestjs_exceptions_total", dict(labels, type=typ, exception=exc, expected="false"), round(v, 2))


# --- Loki -----------------------------------------------------------------------------------

def push(streams):
    body = json.dumps({"streams": streams}).encode()
    req = urllib.request.Request(LOKI, data=body, headers={"Content-Type": "application/json"})
    try:
        urllib.request.urlopen(req, timeout=10).read()
    except Exception as e:  # Loki may still be starting
        print("loki push failed:", e, flush=True)


def ns_time(t):
    return str(int(t * 1e9))


FALCO_FIELDS = "evt_type={evt} user={user} user_uid={uid} process={proc} parent={parent} command={cmd} terminal={term} " \
               "container_id={cid} container_name={container} container_image_repository=registry.example.com/shop/{container} " \
               "container_image_tag={tag} k8s_pod_name={pod} k8s_ns_name={ns}"


def falco(t, service, pod_index, rule, priority, message, tags, **f):
    s = services[service]
    pod = s.pods[pod_index % len(s.pods)]
    fields = dict(evt="execve", user="root", uid=0, proc="sh", parent="runc", cmd="sh", term=34816,
                  cid=h(pod.name, n=12), container=service, tag=s.version, pod=pod.name, ns=NAMESPACE)
    fields.update(f)
    when = time.strftime("%H:%M:%S", time.gmtime(t)) + f".{int((t % 1) * 1e9):09d}"
    line = f"{when}: {priority} {message} | " + FALCO_FIELDS.format(**fields)
    return {"stream": {"source": "syscall", "rule": rule, "priority": priority, "k8s_ns_name": NAMESPACE,
                       "k8s_pod_name": pod.name, "hostname": pod.node, "tags": tags, "cluster": CLUSTER},
            "values": [[ns_time(t), line]]}


def k8s_event(t, kind, name, reason, msg):
    line = json.dumps({"type": "Warning", "kind": kind, "name": name, "reason": reason, "msg": msg, "namespace": NAMESPACE})
    return {"stream": {"job": "kubernetes-events", "namespace": NAMESPACE, "cluster": CLUSTER},
            "values": [[ns_time(t), line]]}


def package_lines(t, service):
    s = services[service]
    pkgs = loaded_packages(service, s.version)
    streams = []
    for pod in s.pods:
        batch = int(t * 1000)
        line = json.dumps({"time": time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(t)) + "Z", "level": "info",
                           "message": "Loaded packages", "context": "observe", "event": "loaded_packages",
                           "batch": batch, "part": 1, "parts": 1, "total": len(pkgs), "packages": pkgs})
        streams.append({"stream": {"namespace": NAMESPACE, "container": service, "pod": pod.name,
                                   "job": "kubernetes-pods", "service_name": service, "cluster": CLUSTER},
                        "values": [[ns_time(t), line]]})
    return streams


SHELL_TAGS = ",T1059,container,maturity_stable,mitre_execution,shell"
API_TAGS = ",T1565,container,k8s,maturity_stable,mitre_discovery,network"


def backfill():
    """Events from the hours before the stack started, so the first view is not empty."""
    streams = []
    for hours_ago in (5.5, 3.2, 1.1):
        t = START - hours_ago * 3600
        streams.append(falco(t, "frontend", 0, "Terminal shell in container", "Notice",
                             "A shell was spawned in a container with an attached terminal",
                             SHELL_TAGS, cmd="sh -c ls /app/.next", parent="runc"))
    for k in range(18):
        t = START - 6 * 3600 + k * 1200
        streams.append(falco(t, "checkout", k, "Contact K8S API Server From Container", "Notice",
                             "Unexpected connection to K8s API Server from container", API_TAGS,
                             evt="connect", proc="checkout", cmd="checkout", user="<NA>", uid=65532, parent="containerd-shim"))
    streams.append(falco(START - 2.4 * 3600, "product-catalog", 0, "Read sensitive file untrusted", "Warning",
                         "Sensitive file opened for reading by non-trusted program",
                         ",T1555,container,filesystem,host,maturity_stable,mitre_credential_access",
                         evt="openat", proc="cat", cmd="cat /etc/shadow", parent="sh"))
    streams.append(falco(START - 4.1 * 3600, "image-provider", 0, "Drop and execute new binary in container", "Critical",
                         "Executing binary not part of base image",
                         ",PCI_DSS_11.5.1,TA0003,container,maturity_stable,mitre_persistence,process",
                         proc="kworkerd", cmd="/tmp/kworkerd -o pool.example.net:3333", parent="sh", user="nginx", uid=101))
    reco = services["recommendation"].pods[0]
    streams.append(k8s_event(START - 40 * 60, "Pod", reco.name, "OOMKilling",
                             "Memory cgroup out of memory: Killed process (python)"))
    streams.append(k8s_event(START - 39 * 60, "Pod", reco.name, "BackOff", "Back-off restarting failed container recommendation"))
    for svc in NODE_SERVICES:
        streams += package_lines(START - 50 * 60, svc)
    push(streams)


def background():
    backfill()
    last_packages = time.time()
    while True:
        time.sleep(60)
        now = time.time()
        streams = []
        if rnd.random() < 0.25:
            streams.append(falco(now, "checkout", int(now), "Contact K8S API Server From Container", "Notice",
                                 "Unexpected connection to K8s API Server from container", API_TAGS,
                                 evt="connect", proc="checkout", cmd="checkout", user="<NA>", uid=65532,
                                 parent="containerd-shim"))
        if now - last_packages >= 3000:
            last_packages = now
            for svc in NODE_SERVICES:
                streams += package_lines(now, svc)
        if streams:
            push(streams)


def deploy(service, version):
    with lock:
        s = services[service]
        old = s.rs
        s.deploy(version)
    now = time.time()
    streams = []
    new_pod = services[service].pods[0].name
    streams.append(k8s_event(now + 20, "Pod", new_pod, "Unhealthy", "Readiness probe failed: HTTP probe failed with statuscode: 503"))
    streams += package_lines(now + 60, service)
    if service == "payment":
        # Someone opens a shell in the new pod to look at the failures.
        streams.append(falco(now + 600, service, 0, "Terminal shell in container", "Notice",
                             "A shell was spawned in a container with an attached terminal", SHELL_TAGS,
                             cmd="sh -c tail -n 200 /tmp/payment.log", parent="runc"))
    push(streams)
    return {"service": service, "version": version, "replicaset": services[service].rs, "replaced": old}


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path.startswith("/metrics"):
            body = render().encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/plain; version=0.0.4")
            self.end_headers()
            self.wfile.write(body)
        else:
            self.send_response(404)
            self.end_headers()

    def do_POST(self):
        u = urlparse(self.path)
        q = parse_qs(u.query)
        if u.path == "/deploy" and q.get("service", [""])[0] in services and q.get("version"):
            body = json.dumps(deploy(q["service"][0], q["version"][0])).encode()
            self.send_response(200)
        else:
            body = b'{"error":"POST /deploy?service=<name>&version=<v>"}'
            self.send_response(400)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


if __name__ == "__main__":
    threading.Thread(target=background, daemon=True).start()
    print(f"fakegen on :{PORT}", flush=True)
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
