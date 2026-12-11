#!/usr/bin/env bash
# Rolls out a broken payment release in the showcase stack, so the Backend tab, What changed,
# Deployment compare, Jobs & handlers, the Security tab and the AI investigation have something
# to find:
#
#   scripts/showcase/incident.sh           payment 1.5.0: new image (one more CVE), half the payments fail
#   scripts/showcase/incident.sh recover   payment 1.5.1: the fix, payments succeed again
#   VERSION=1.6.0 scripts/showcase/incident.sh   the same with another version
#
# Run from anywhere; it uses the apm-showcase compose project.
set -euo pipefail
cd "$(dirname "$0")/../.."
compose() { docker compose -p apm-showcase -f docker-compose.demo.yaml -f docker-compose.showcase.yaml "$@"; }

mode="${1:-incident}"
case "$mode" in
  incident) version="${VERSION:-1.5.0}"; failure=on ;;
  recover) version="${VERSION:-1.5.1}"; failure=off ;;
  *) echo "usage: $0 [incident|recover]" >&2; exit 2 ;;
esac

# The platform side: a new ReplicaSet, pods and image scan (scripts/showcase/fakegen.py).
docker exec showcase-fakegen python3 -c "
import urllib.request
req = urllib.request.Request('http://localhost:9100/deploy?service=payment&version=$version', method='POST')
print(urllib.request.urlopen(req).read().decode())"

# The service itself: its spans carry the new version.
PAYMENT_VERSION="$version" compose up -d payment

# The release's behaviour: the demo's payment failure flag (flagd reads the file at start).
# python3 can be a stub that only opens a store (Windows): take the first that runs.
py=python3
"$py" -c 1 2>/dev/null || py=python
"$py" - "$failure" <<'PY'
import json, sys
path = "config/showcase/flagd.json"
with open(path) as f:
    flags = json.load(f)
on = sys.argv[1] == "on"
# Older demo images read the boolean flag, newer ones the share of failed charges.
flags["flags"]["paymentServiceFailure"]["defaultVariant"] = "on" if on else "off"
flags["flags"]["paymentFailure"]["defaultVariant"] = "50%" if on else "off"
with open(path, "w") as f:
    json.dump(flags, f, indent=2)
    f.write("\n")
PY
docker restart flagd >/dev/null
echo "payment $version rolled out, paymentServiceFailure=$failure"
