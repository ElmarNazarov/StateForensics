#!/usr/bin/env sh
# Runtime check of the recovery lab's network isolation (SF-NFR-13, SF-FR-28).
#
# Starts the lab services of deploy/compose/docker-compose.yml on their real networks
# (the "lab" network is internal: true) with a statically built stateforensics-labsvc, then
# probes from INSIDE the running lab containers:
#   1. the lab network is internal and each lab container is attached to it alone;
#   2. the lab container has no default route, cannot resolve public names and cannot open
#      a connection to a public address;
#   3. the lab container cannot reach a service on the core network, which a runner-side
#      probe (attached to core and lab like the api and worker) does reach (positive control);
#   4. the runner-side probe reaches both lab profiles, gets the isolation handshake, and an
#      unsigned call is refused.
# Needs only Docker (with Compose v2.24+ for !reset). Leaves nothing running.
set -u
export MSYS_NO_PATHCONV=1
ROOT=$(cd "$(dirname "$0")/../.." && (pwd -W 2>/dev/null || pwd))
cd "$ROOT" || exit 2
GO_IMAGE=${GO_IMAGE:-golang:1.27}
P=sf-labiso
DC="docker compose -p $P -f deploy/compose/docker-compose.yml -f deploy/compose/lab-isolation.check.yml"
fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }
cleanup() { $DC down -v --remove-orphans >/dev/null 2>&1; docker volume rm sf-labiso-bin >/dev/null 2>&1; }
trap cleanup EXIT
cleanup

docker volume create sf-labiso-bin >/dev/null
docker run --rm -v "$ROOT:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build \
  -v sf-labiso-bin:/out -w /src -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false "$GO_IMAGE" \
  go build -o /out/stateforensics-labsvc ./cmd/labsvc || { echo "FAIL build stateforensics-labsvc"; exit 1; }
ok "built stateforensics-labsvc"

$DC up -d lab lab-shipping probe-core probe-runner >/dev/null 2>&1 || { $DC up -d lab lab-shipping probe-core probe-runner; echo "FAIL compose up"; exit 1; }
# Wait for the lab handshake from the runner side.
i=0
until $DC exec -T probe-runner wget -q -T 2 -O /dev/null http://lab:8099/v1/lab/profile 2>/dev/null; do
  i=$((i+1)); [ $i -ge 30 ] && break; sleep 1
done
until $DC exec -T probe-runner wget -q -T 2 -O /dev/null http://probe-core:8080/ 2>/dev/null; do
  i=$((i+1)); [ $i -ge 45 ] && break; sleep 1
done

# 1. Topology as Docker built it.
[ "$(docker network inspect ${P}_lab --format '{{.Internal}}' 2>/dev/null)" = "true" ] \
  && ok "lab network is internal (no gateway)" || bad "lab network must be internal"
for s in lab lab-shipping; do
  c=$($DC ps -q $s)
  nets=$(docker inspect "$c" --format '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}' 2>/dev/null | tr -d ' \n')
  [ "$nets" = "${P}_lab" ] && ok "$s is attached to the lab network only" || bad "$s networks: $nets"
done

# 2./3. Probes from inside the running lab containers.
inlab() { $DC exec -T "$s" "$@" >/dev/null 2>&1; }
# reached SERVICE URL: true when SERVICE got any HTTP response from URL (a redirect or an
# error status still proves a connection was opened).
reached() { $DC exec -T "$1" wget -S -T 5 -O /dev/null "$2" 2>&1 | grep -q 'HTTP/1\.[01] [0-9]'; }
for s in lab lab-shipping; do
  inlab sh -c 'ip route | grep -q "^default"' && bad "$s has a default route" || ok "$s has no default route"
  inlab nslookup example.com && bad "$s resolved a public name" || ok "$s cannot resolve public names"
  reached "$s" http://1.1.1.1/ && bad "$s reached a public address on port 80" || ok "$s cannot reach a public address (port 80)"
  reached "$s" http://probe-core:8080/ && bad "$s reached a core-network service" || ok "$s cannot reach a core-network service"
done

# Positive controls from the runner side (same networks as api/worker).
reached probe-runner http://probe-core:8080/ \
  && ok "control: runner reaches the core-network service" || bad "control: runner must reach the core-network service"
if reached probe-runner http://1.1.1.1/; then
  ok "control: the host has outbound connectivity (the lab's lack of egress is due to isolation)"
else
  echo "note the host itself has no outbound connectivity; the public-egress probes above prove less"
fi

# 4. Runner -> lab: handshake reachable, unsigned calls refused.
for s in lab lab-shipping; do
  prof=$($DC exec -T probe-runner wget -q -T 5 -O - http://$s:8099/v1/lab/profile 2>/dev/null)
  printf '%s' "$prof" | grep -q '"network":"isolated"' && ok "runner reaches $s (handshake: isolated)" || bad "runner must reach the $s handshake: $prof"
  resp=$($DC exec -T probe-runner wget -S -T 5 -O /dev/null http://$s:8099/v1/lab/trial-1-run/state 2>&1)
  printf '%s' "$resp" | grep -Eq 'HTTP/1\.[01] 40[13]' && ok "$s refuses an unsigned call" || bad "$s must refuse an unsigned call: $resp"
done

[ $fail -eq 0 ] && echo "lab-isolation-check OK" || { echo "lab-isolation-check FAILED"; exit 1; }
