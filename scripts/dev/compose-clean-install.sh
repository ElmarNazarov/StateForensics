#!/usr/bin/env bash
# Clean install of the Compose demo exactly as the README "Team mode" section documents it,
# from a fresh checkout: docker compose up --build -d, wait until the stack is healthy, read
# the bootstrap admin token, then the documented first steps through the API (sign in with
# the token, create a project, list it, web UI). The stack and its volumes are removed at the
# end (docker compose down -v). Used by the CI job compose-clean-install.
#
#   scripts/dev/compose-clean-install.sh
#
# COMPOSE_PROJECT_NAME selects the Compose project (default stateforensics, as documented);
# set another name to keep an existing local demo stack and its volumes untouched. The API
# port 127.0.0.1:8080 must be free.
set -euo pipefail
cd "$(dirname "$0")/../.."
export MSYS_NO_PATHCONV=1 # Git Bash: keep container paths such as /data/... unchanged
export COMPOSE_PROJECT_NAME=${COMPOSE_PROJECT_NAME:-stateforensics}
compose=(docker compose -f deploy/compose/docker-compose.yml)
base=http://127.0.0.1:8080
fail() { echo "FAIL: $*" >&2; exit 1; }
# grep on a captured body: with pipefail, curl | grep -q fails when grep exits early.
has() { local i=; [ "$1" = -i ] && { i=-i; shift; }; grep -q $i -- "$2" <<<"$1"; }
cleanup() {
  rc=$?
  if [ $rc -ne 0 ]; then "${compose[@]}" ps || true; "${compose[@]}" logs --tail=80 || true; fi
  "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
  exit $rc
}
trap cleanup EXIT

echo "== docker compose up --build -d"
"${compose[@]}" up --build -d

echo "== wait until healthy"
for _ in $(seq 1 90); do
  has "$(curl -fsS "$base/readyz" 2>/dev/null)" '"ready"' && break
  sleep 2
done
has "$(curl -fsS "$base/healthz")" '"ok"' || fail "/healthz"
has "$(curl -fsS "$base/readyz")" '"ready"' || fail "/readyz"
for svc in db api worker connector lab lab-shipping; do
  state=$("${compose[@]}" ps --format '{{.Service}} {{.State}}' | awk -v s="$svc" '$1 == s {print $2}')
  [ "$state" = running ] || fail "service $svc is '$state', want running"
done

echo "== bootstrap admin token (README: docker compose exec api cat /data/bootstrap-admin.token)"
token=$("${compose[@]}" exec -T api cat /data/bootstrap-admin.token) || fail "cannot read the bootstrap admin token"
token=$(printf '%s' "$token" | tr -d '\r\n')
[ -n "$token" ] || fail "no bootstrap admin token"
auth=(-H "Authorization: Bearer $token")
resp=$(curl -s -w '\n%{http_code}' "$base/v1/projects")
code=${resp##*$'\n'}
[ "$code" = 401 ] || fail "GET /v1/projects without a token answered $code, want 401"

echo "== first steps: create and list a project, web UI"
created=$(curl -fsS "${auth[@]}" -H 'Content-Type: application/json' -d '{"name":"clean-install"}' "$base/v1/projects") || fail "POST /v1/projects"
echo "$created" | grep -q '"prj_' || fail "project not created: $created"
has "$(curl -fsS "${auth[@]}" "$base/v1/projects")" 'clean-install' || fail "the new project is not listed"
has -i "$(curl -fsS "$base/")" '<html' || fail "web UI not served on $base"

echo "== CLI against the server (image includes the CLI)"
"${compose[@]}" exec -T api stateforensics --server http://127.0.0.1:8080 --token "$token" project list | grep -q 'clean-install' \
  || fail "CLI project list does not show the project"

echo
echo "compose clean install OK"
