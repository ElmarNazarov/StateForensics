#!/usr/bin/env sh
# Keyboard-only end-to-end review of the web UI (SF-T-31) with axe-core checks, against the
# real API, engine and lab fixture from the release image (deploy/docker/Dockerfile).
#
# The API and the lab fixture run on a throwaway Docker network marked --internal (no route
# out); Playwright joins that network and talks only to them. File sources read the synthetic
# examples/ files (erp-demo, ambiguous), mounted read-only as the import root.
#
#   sh scripts/dev/web-e2e.sh                 # builds stateforensics:e2e first
#   SF_E2E_SKIP_BUILD=1 sh scripts/dev/web-e2e.sh
set -eu
export MSYS_NO_PATHCONV=1
cd "$(dirname "$0")/../.."
root=$(pwd -W 2>/dev/null || pwd)
image=${SF_E2E_IMAGE:-stateforensics:e2e}
pw_image=mcr.microsoft.com/playwright:v1.66.1-noble
id=$$
net=sf-e2e-net-$id
api=sf-e2e-api-$id
lab=sf-e2e-lab-$id

if [ "${SF_E2E_SKIP_BUILD:-0}" != 1 ]; then
  docker build -f deploy/docker/Dockerfile -t "$image" .
fi

cleanup() {
  status=$?
  if [ "$status" != 0 ]; then docker logs "$api" 2>&1 | tail -40 || true; fi
  docker rm -f "$api" "$lab" >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
  exit "$status"
}
trap cleanup EXIT INT TERM

# Test dependencies are installed before the browser joins the isolated network.
docker run --rm -v "$root:/src" -w /src/apps/web-e2e "$pw_image" npm ci --no-audit --no-fund

# A throwaway lab key for this run only (the lab refuses unsigned calls).
lab_secret=$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')
docker network create --internal "$net" >/dev/null
docker run -d --name "$lab" --network "$net" --network-alias lab \
  --entrypoint /usr/local/bin/stateforensics-labsvc -e SF_LAB_LISTEN=0.0.0.0:8099 -e SF_LAB_SECRET="$lab_secret" "$image" >/dev/null
# Plain HTTP on the internal test network only (no route out, nothing published on the host):
# the browser reaches the API over http://api:8080, so the session cookie cannot be Secure.
docker run -d --name "$api" --network "$net" --network-alias api \
  -e SF_BOOTSTRAP_ADMIN=admin -e SF_LISTEN=0.0.0.0:8080 -e SF_LISTEN_PUBLISHED_LOOPBACK_ONLY=true -e SF_LAB_SECRET="$lab_secret" \
  -e SF_LAB_PROFILES=compose-demo@1=http://lab:8099 -e SF_LAB_ALLOW_HOSTS=lab \
  -v "$root/examples:/imports:ro" "$image" >/dev/null

token=""
for _ in $(seq 1 60); do
  token=$(docker exec "$api" cat /data/bootstrap-admin.token 2>/dev/null || true)
  [ -n "$token" ] && break
  sleep 1
done
[ -n "$token" ] || { echo "API did not write the bootstrap token" >&2; exit 1; }

docker run --rm --network "$net" --ipc=host -v "$root:/src" -w /src/apps/web-e2e \
  -e SF_E2E_BASE_URL=http://api:8080 -e SF_E2E_ADMIN_TOKEN="$token" -e CI="${CI:-}" \
  "$pw_image" npx playwright test
