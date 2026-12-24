#!/usr/bin/env sh
# Re-creates the README screenshots from a real run of the web UI against the real API, engine
# and lab fixture. Data is the synthetic examples/erp-demo. Same isolation as
# scripts/dev/web-e2e.sh: a throwaway --internal Docker network with no route out.
#
#   sh docs/assets/readme/capture/run.sh     # uses the image stateforensics:local (built by just demo)
#
# Raw screenshots land in apps/web-e2e/test-results/readme/; postprocess.py turns them into
# the optimised PNGs and the animated GIF in docs/assets/readme/.
set -eu
export MSYS_NO_PATHCONV=1
cd "$(dirname "$0")/../../../.."
root=$(pwd -W 2>/dev/null || pwd)
image=${SF_IMAGE:-stateforensics:local}
pw_image=mcr.microsoft.com/playwright:v1.66.1-noble
py_image=python:3.12-slim
id=$$
net=sf-readme-net-$id
api=sf-readme-api-$id
lab=sf-readme-lab-$id

cleanup() {
  status=$?
  if [ "$status" != 0 ]; then docker logs "$api" 2>&1 | tail -40 || true; fi
  docker rm -f "$api" "$lab" >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
  rm -rf apps/web-e2e/readme-capture apps/web-e2e/playwright.readme.config.ts
  exit "$status"
}
trap cleanup EXIT INT TERM

mkdir -p apps/web-e2e/readme-capture
cp docs/assets/readme/capture/readme-screenshots.spec.ts apps/web-e2e/readme-capture/
cp docs/assets/readme/capture/playwright.readme.config.ts apps/web-e2e/
rm -rf apps/web-e2e/test-results/readme

docker run --rm -v "$root:/src" -w /src/apps/web-e2e "$pw_image" npm ci --no-audit --no-fund

lab_secret=$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')
docker network create --internal "$net" >/dev/null
docker run -d --name "$lab" --network "$net" --network-alias lab \
  --entrypoint /usr/local/bin/stateforensics-labsvc -e SF_LAB_LISTEN=0.0.0.0:8099 -e SF_LAB_SECRET="$lab_secret" "$image" >/dev/null
docker run -d --name "$api" --network "$net" --network-alias api \
  -e SF_BOOTSTRAP_ADMIN=admin -e SF_LISTEN=0.0.0.0:8080 -e SF_LISTEN_PUBLISHED_LOOPBACK_ONLY=true -e SF_LAB_SECRET="$lab_secret" \
  -e SF_LAB_PROFILES=compose-demo@1=http://lab:8099 -e SF_LAB_ALLOW_HOSTS=lab \
  -v "$root/examples/erp-demo:/imports:ro" "$image" >/dev/null

token=""
for _ in $(seq 1 60); do
  token=$(docker exec "$api" cat /data/bootstrap-admin.token 2>/dev/null || true)
  [ -n "$token" ] && break
  sleep 1
done
[ -n "$token" ] || { echo "API did not write the bootstrap token" >&2; exit 1; }

docker run --rm --network "$net" --ipc=host -v "$root:/src" -w /src/apps/web-e2e \
  -e SF_E2E_BASE_URL=http://api:8080 -e SF_E2E_ADMIN_TOKEN="$token" \
  "$pw_image" npx playwright test -c playwright.readme.config.ts

docker run --rm -v "$root:/src" -v sf-pip:/root/.cache/pip -w /src "$py_image" \
  sh -c "pip install -q pillow==12.0.0 && python docs/assets/readme/capture/postprocess.py apps/web-e2e/test-results/readme docs/assets/readme"
