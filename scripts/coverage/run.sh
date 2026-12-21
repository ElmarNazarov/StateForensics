#!/bin/sh
# Measures test coverage for Rust (cargo-llvm-cov), Go (go test -coverpkg), the web lib
# (node --test --experimental-test-coverage) and the Python packages (coverage.py), each in
# its pinned toolchain image, then summarises into build/coverage/summary.json.
#   sh scripts/coverage/run.sh                 # measure + summary
#   sh scripts/coverage/run.sh --record        # also write benchmarks/results/coverage-<date>.json
# Used by `just coverage` and the CI coverage job (SF-NFR-19).
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) root=$(cd "$root" && pwd -W) ;; esac
export MSYS_NO_PATHCONV=1
vol=${SF_TARGET_VOL:-sf-target}
jobs=${CARGO_BUILD_JOBS:-4}
mkdir -p "$root/build/coverage"

# Rust: instrumented workspace tests; the release engine for the Go tests is built separately.
docker run --rm -v "$root:/src" -v sf-cargo:/usr/local/cargo/registry -v sf-cargotools:/opt/cargo-tools \
  -v "$vol:/target" -e CARGO_BUILD_JOBS="$jobs" -e CARGO_INCREMENTAL=0 -w /src rust:1.100-trixie sh -c '
    set -e
    export PATH=/opt/cargo-tools/bin:$PATH
    rustup component add llvm-tools-preview >/dev/null 2>&1
    test -x /opt/cargo-tools/bin/cargo-llvm-cov || cargo install cargo-llvm-cov --version 0.9.4 --locked --root /opt/cargo-tools
    CARGO_TARGET_DIR=/target/cov cargo llvm-cov --workspace --locked --json --summary-only --output-path build/coverage/rust.json
    CARGO_TARGET_DIR=/target cargo build --release --locked -p sf-engine'

# Go: -coverpkg credits code exercised by tests in other packages (service tests drive storage).
# The PostgreSQL contract tests run against a throwaway container, as in CI.
net=sf-cov-$$
pg=sf-cov-pg-$$
cleanup() { docker rm -f "$pg" >/dev/null 2>&1 || true; docker network rm "$net" >/dev/null 2>&1 || true; }
trap cleanup EXIT
docker network create "$net" >/dev/null
docker run -d --name "$pg" --network "$net" -e POSTGRES_PASSWORD=test -e POSTGRES_DB=sf postgres:17-alpine >/dev/null
for _ in $(seq 1 60); do docker exec "$pg" pg_isready -U postgres -d sf >/dev/null 2>&1 && break; sleep 1; done
docker run --rm --network "$net" -v "$root:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v "$vol:/target" \
  -e SF_ENGINE_BIN=/target/release/sf-engine -e GOFLAGS=-buildvcs=false \
  -e SF_TEST_PG_DSN="postgres://postgres:test@$pg:5432/sf?sslmode=disable" -w /src golang:1.27 sh -c '
    go test -covermode=atomic -coverpkg=./cmd/...,./internal/... -coverprofile=build/coverage/go.out \
      ./cmd/... ./internal/... ./benchmarks/... ./examples/... > build/coverage/go-test.txt 2>&1 \
      || { tail -50 build/coverage/go-test.txt; exit 1; }'

# Web: the tested lib modules (components have no unit-test harness yet; reported as such).
docker run --rm -v "$root:/src" -v sf-npm:/root/.npm -w /src/apps/web -e NEXT_TELEMETRY_DISABLED=1 node:22-bookworm sh -c '
    npm ci --no-audit --no-fund >/dev/null &&
    node --test --experimental-test-coverage --test-reporter=spec --test-reporter-destination=stdout \
      --test-reporter=lcov --test-reporter-destination=../../build/coverage/web.lcov lib/*.test.ts'

# Python: AI assistance and the SDK.
docker run --rm -v "$root:/src" -v sf-pip:/root/.cache/pip -w /src python:3.12-slim sh -c '
    pip install -q "pydantic>=2.7,<3" pytest coverage==7.18.0 >/dev/null 2>&1 &&
    (cd ai && coverage run --data-file=/tmp/ai.cov --source=src -m pytest -q -p no:cacheprovider &&
      coverage json --data-file=/tmp/ai.cov -o ../build/coverage/py-ai.json) &&
    (cd sdk/python && coverage run --data-file=/tmp/sdk.cov --source=src -m pytest -q -p no:cacheprovider &&
      coverage json --data-file=/tmp/sdk.cov -o ../../build/coverage/py-sdk.json)'

rev=$(git -C "$root" describe --always --dirty 2>/dev/null || echo unknown)
docker run --rm -v "$root:/src" -e SF_SOURCE_REV="$rev" -w /src python:3.12-slim python scripts/coverage/summarize.py "$@"
