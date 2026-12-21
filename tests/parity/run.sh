#!/usr/bin/env sh
# Cross-surface parity (SF-T-32, SF-FR-34/35): one API, one scenario, every surface.
#
#   1. builds static linux binaries of the API, CLI and MCP server;
#   2. starts the API (loopback only, no embedded worker, throwaway data volume) and the MCP
#      Streamable HTTP server in the API container's network namespace, so every client below
#      reaches both on 127.0.0.1 and nothing listens beyond the containers' loopback;
#   3. seeds synthetic projects, rule sets and tokens (full, read-only, scoped to another
#      project, revoked, unknown);
#   4. drives the scenario through REST, the Go client, the CLI, the TypeScript SDK, the Python
#      SDK, and the MCP server over stdio and HTTP with the Go, TypeScript and Python MCP
#      client SDKs;
#   5. compares every outcome (tests/parity/compare.py).
#
# The API validates rule sets with the engine: ENGINE_VOL names the docker volume holding
# release/sf-engine (`just engine` builds it into $SF_TARGET_VOL).
#
# Usage: sh tests/parity/run.sh [repo-root]   (just parity-test)
set -eu
ROOT=${1:-$(pwd)}
ENGINE_VOL=${ENGINE_VOL:-${SF_TARGET_VOL:-sf-target}}
cd "$ROOT"
export MSYS_NO_PATHCONV=1
GO_IMAGE=golang:1.27
NODE_IMAGE=node:22-bookworm
PY_IMAGE=python:3.12-slim
API=sf-parity-api
MCP=sf-parity-mcp
DATA=sf-parity-data
OUT=var/parity

cleanup() {
  docker rm -f "$API" "$MCP" >/dev/null 2>&1 || true
  docker volume rm "$DATA" >/dev/null 2>&1 || true
}
logs() {
  echo "--- API log (tail)"; docker logs --tail 40 "$API" 2>&1 || true
  echo "--- MCP log (tail)"; docker logs --tail 40 "$MCP" 2>&1 || true
}
trap cleanup EXIT
cleanup
rm -rf "$OUT"
mkdir -p "$OUT/bin"

echo "== build"
docker run --rm -v "$ROOT:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 -w /src "$GO_IMAGE" \
  sh -c "go build -o $OUT/bin/api ./cmd/api && go build -o $OUT/bin/stateforensics ./cmd/cli && go build -o $OUT/bin/stateforensics-mcp ./cmd/mcp"

echo "== client dependencies (before anything listens)"
docker run --rm -v "$ROOT:/src" -v sf-npm:/root/.npm -w /src "$NODE_IMAGE" sh -c \
  "cd sdk/typescript && npm ci --no-audit --no-fund --silent && npm run --silent build && cd ../../tests/parity/node && npm ci --no-audit --no-fund --silent"
docker run --rm -v "$ROOT:/src" -v sf-pip:/root/.cache/pip -w /src "$PY_IMAGE" \
  pip install -q --root-user-action=ignore --disable-pip-version-check --target "$OUT/pydeps" -r tests/parity/python/requirements.txt

echo "== start API and MCP HTTP server"
docker run -d --name "$API" -v "$ROOT:/src:ro" -v "$DATA:/data" -v "$ENGINE_VOL:/target:ro" -w /src \
  -e SF_DATA_DIR=/data -e SF_LISTEN=127.0.0.1:8080 -e SF_BOOTSTRAP_ADMIN=parity-admin -e SF_EMBEDDED_WORKER=0 \
  -e SF_ENGINE_BIN=/target/release/sf-engine \
  "$GO_IMAGE" "$OUT/bin/api" >/dev/null
docker run -d --name "$MCP" --network "container:$API" -v "$ROOT:/src:ro" -w /src \
  -e SF_SERVER=http://127.0.0.1:8080 -e SF_MCP_PAGE_SIZE=1 \
  "$PY_IMAGE" "$OUT/bin/stateforensics-mcp" -http 127.0.0.1:8090 >/dev/null

in_net() { docker run --rm --network "container:$API" -v "$ROOT:/src" -w /src "$@"; }
fail=0
echo "== seed"
in_net -v "$DATA:/data:ro" "$PY_IMAGE" python -I tests/parity/seed.py /data/bootstrap-admin.token || { logs; exit 1; }

echo "== Go: REST, Go client, CLI, MCP stdio/HTTP (Go MCP client)"
in_net -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -e GOFLAGS=-buildvcs=false -e SF_PARITY_DIR=/src/$OUT "$GO_IMAGE" \
  go test -count=1 -run TestSurfaceParity ./tests/parity/ || fail=1

echo "== TypeScript: SDK, MCP stdio/HTTP (official TypeScript MCP client)"
in_net "$NODE_IMAGE" node tests/parity/node/driver.mjs || fail=1

echo "== Python: SDK, MCP stdio/HTTP (official Python MCP client)"
in_net "$PY_IMAGE" python -I tests/parity/python/driver.py || fail=1

echo "== compare"
docker run --rm -v "$ROOT:/src" -w /src "$PY_IMAGE" python -I tests/parity/compare.py || fail=1
[ "$fail" = 0 ] || { logs; exit 1; }
