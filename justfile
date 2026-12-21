# StateForensics task runner. Go/Rust/web toolchains run in pinned containers (ADR-0001).
set shell := ["bash", "-cu"]
set export

MSYS_NO_PATHCONV := "1"
# Forward slashes so the bind mount survives bash on Windows as well as Linux/macOS.
root := replace(justfile_directory(), "\\", "/")
go_image := "golang:1.27"
rust_image := "rust:1.100-trixie"
target_vol := env_var_or_default("SF_TARGET_VOL", "sf-target")
# Go packages only: apps/web/node_modules may contain stray .go files from npm packages.
go_pkgs := "./cmd/... ./internal/... ./benchmarks/... ./examples/..."
py_image := "python:3.12-slim"
node_image := "node:22-bookworm"
golangci_image := "golangci/golangci-lint:v2.16.0"
ruff_version := "0.17.8"
mypy_version := "2.5.0"

go_run := "docker run --rm -v '" + root + ":/src' -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v " + target_vol + ":/target -e SF_ENGINE_BIN=/target/release/sf-engine -e GOFLAGS -e CARGO_BUILD_JOBS -w /src " + go_image
rust_run := "docker run --rm -v '" + root + ":/src' -v sf-cargo:/usr/local/cargo/registry -v " + target_vol + ":/target -e CARGO_TARGET_DIR=/target -e CARGO_BUILD_JOBS -e CARGO_INCREMENTAL=0 -e CARGO_PROFILE_DEV_DEBUG=0 -w /src " + rust_image
py_run := "docker run --rm -v '" + root + ":/src' -v sf-pip:/root/.cache/pip -w /src " + py_image
node_run := "docker run --rm -v '" + root + ":/src' -v sf-npm:/root/.npm -w /src " + node_image

default:
    @just --list

# --- Rust engine -------------------------------------------------------------
rust-fmt:
    {{rust_run}} sh -c "rustup component add rustfmt >/dev/null 2>&1; cargo fmt --all -- --check"

rust-lint:
    {{rust_run}} sh -c "rustup component add clippy >/dev/null 2>&1; cargo clippy --workspace --all-targets -- -D warnings"

rust-test:
    {{rust_run}} cargo test --workspace

engine:
    {{rust_run}} cargo build --release -p sf-engine

# --- Go control plane ---------------------------------------------------------
go-test: engine
    {{go_run}} go test {{go_pkgs}}

# PostgreSQL contract tests against a throwaway container.
go-test-pg:
    docker network create sf-test >/dev/null 2>&1 || true
    docker rm -f sf-test-pg >/dev/null 2>&1 || true
    docker run -d --name sf-test-pg --network sf-test -e POSTGRES_PASSWORD=test -e POSTGRES_DB=sf postgres:17-alpine >/dev/null
    sleep 6
    docker run --rm --network sf-test -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -e SF_TEST_PG_DSN=postgres://postgres:test@sf-test-pg:5432/sf?sslmode=disable -w /src {{go_image}} go test -run PG ./internal/...
    docker rm -f sf-test-pg >/dev/null

# Read-only SQL snapshot connector tests (T-04) against throwaway PostgreSQL and MySQL
# containers: READ ONLY transaction, consistent boundary, unchanged data and the least-privilege
# check for both engines. SF_REQUIRE_LIVE_TESTS=1 makes a missing database a failure, not a
# skip. Container and network names start with SF_SQL_TEST_PREFIX (default sf-sql-test).
sql_prefix := env_var_or_default("SF_SQL_TEST_PREFIX", "sf-sql-test")

go-test-sql-live:
    #!/usr/bin/env bash
    set -euo pipefail
    p="{{sql_prefix}}"
    cleanup() { docker rm -f "$p-pg" "$p-mysql" >/dev/null 2>&1 || true; docker network rm "$p-net" >/dev/null 2>&1 || true; }
    trap cleanup EXIT
    cleanup
    docker network create "$p-net" >/dev/null
    docker run -d --name "$p-pg" --network "$p-net" -e POSTGRES_PASSWORD=test-admin -e POSTGRES_DB=erp postgres:17-alpine >/dev/null
    docker run -d --name "$p-mysql" --network "$p-net" -e MYSQL_ROOT_PASSWORD=test-admin -e MYSQL_DATABASE=erp mysql:8.4 >/dev/null
    for i in $(seq 1 60); do docker exec "$p-pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1 && break; sleep 2; done
    for i in $(seq 1 120); do docker exec "$p-mysql" mysqladmin ping -h 127.0.0.1 -uroot -ptest-admin --silent >/dev/null 2>&1 && break; sleep 2; done
    docker run --rm --network "$p-net" -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -e GOFLAGS -e SF_REQUIRE_LIVE_TESTS=1 \
      -e "SF_TEST_SQL_PG_DSN=postgres://postgres:test-admin@$p-pg:5432/erp?sslmode=disable" \
      -e "SF_TEST_SQL_MYSQL_DSN=root:test-admin@tcp($p-mysql:3306)/erp" \
      -w /src {{go_image}} go test -count=1 -v -run SQLLive ./internal/sources/

go-vet:
    {{go_run}} go vet {{go_pkgs}}

# gofmt must report no files (the CI lint job runs the same check).
go-fmt-check:
    {{go_run}} sh -c 'out=$(gofmt -l cmd internal benchmarks examples); if [ -n "$out" ]; then echo "gofmt needed:"; echo "$out"; exit 1; fi'

# golangci-lint with the repository config (.golangci.yml), pinned image.
go-lint:
    docker run --rm -v '{{root}}:/src' -v sf-gomod:/go/pkg/mod -v sf-golangci:/root/.cache -e GOFLAGS=-buildvcs=false -w /src {{golangci_image}} golangci-lint run {{go_pkgs}}

go-build:
    {{go_run}} sh -c 'mkdir -p bin/linux bin/windows && CGO_ENABLED=0 go build -buildvcs=false -o bin/linux/stateforensics ./cmd/cli && for c in api worker connector mcp labsvc; do CGO_ENABLED=0 go build -buildvcs=false -o bin/linux/stateforensics-$c ./cmd/$c || exit 1; done && GOOS=windows CGO_ENABLED=0 go build -buildvcs=false -o bin/windows/stateforensics.exe ./cmd/cli'

# Run an example scenario (default: S1, examples/erp-demo) with the built Linux CLI and engine
# in a container, so it works on hosts that cannot run native binaries.
example name="erp-demo": engine go-build
    docker run --rm -v '{{root}}:/src' -v {{target_vol}}:/target -e SF_ENGINE_BIN=/target/release/sf-engine -w /src {{go_image}} sh -c 'SF=/src/bin/linux/stateforensics sh examples/{{name}}/run.sh'

# --- Python AI ----------------------------------------------------------------
py-test:
    {{py_run}} sh -c "pip install -q 'pydantic>=2.7,<3' pytest && (cd ai && python -m pytest -q -p no:cacheprovider) && (cd sdk/python && python -m pytest -q -p no:cacheprovider)"

# Ruff (lint + format check, ruff.toml) and mypy for ai/, sdk/python and the repo scripts.
py-lint:
    {{py_run}} sh -c "pip install -q ruff=={{ruff_version}} mypy=={{mypy_version}} 'pydantic>=2.7,<3' pytest && ruff check ai sdk/python scripts/license scripts/coverage && ruff format --check ai sdk/python scripts/license scripts/coverage && (cd ai && mypy src) && (cd sdk/python && mypy src) && mypy scripts/license/check.py scripts/coverage/summarize.py && python -m unittest scripts/license/test_check.py"

# All static checks: gofmt, golangci-lint, Ruff, mypy, rustfmt, clippy.
lint: go-fmt-check go-lint py-lint rust-fmt rust-lint

# --- Web + TS SDK ---------------------------------------------------------------
web-test:
    {{node_run}} sh -c "cd sdk/typescript && npm ci --no-audit --no-fund && npm test && cd ../../apps/web && npm ci --no-audit --no-fund && npm run lint && npm test && npm run build"

# --- Spec-driven development gates (§16.4) ---------------------------------------
spec_run := "docker run --rm -v '" + root + ":/src' -v sf-pip:/root/.cache/pip -w /src " + py_image + " sh scripts/spec/run.sh"

spec-check:
    {{spec_run}} check.py

spec-trace:
    {{spec_run}} trace.py

spec-contract-check:
    {{spec_run}} contracts.py

# Expected to fail until every requirement is independently accepted (SD-09).
spec-release-check: spec-check spec-trace spec-contract-check
    {{spec_run}} release_check.py

# --- Benchmark -------------------------------------------------------------------
# Labelled suite: 80 public + 24 locked holdout cases (writes measured artifacts).
bench split="all": engine
    {{go_run}} go run ./benchmarks/sfbench -split {{split}} -out benchmarks/results

# --- Everything --------------------------------------------------------------------
test: spec-check spec-contract-check rust-test go-test py-test web-test

# Helm lint/template (defaults and replicas>1 + S3) and Compose config checks.
deploy-check:
    sh scripts/dev/deploy-check.sh

# Known vulnerabilities in Rust, Go and npm dependencies (same checks as the CI audit job).
audit:
    {{rust_run}} sh -c "cargo install cargo-audit --version 0.23.0 --locked -q && cargo audit"
    {{go_run}} sh -c "go install golang.org/x/vuln/cmd/govulncheck@v1.11.0 && govulncheck ./cmd/... ./internal/..."
    {{node_run}} sh -c "cd apps/web && npm audit --omit=dev --audit-level=high && cd ../../sdk/typescript && npm audit --omit=dev --audit-level=high"

# Dependency licence policy (scripts/license/allowlist.toml); fails on a disallowed licence.
license-check:
    sh scripts/license/run.sh

# CycloneDX and SPDX SBOMs of the source tree into build/sbom/ (syft, pinned image).
sbom:
    sh scripts/dev/sbom.sh

# Test coverage for Rust, Go, web lib and Python into build/coverage/ (SF-NFR-19).
coverage:
    sh scripts/coverage/run.sh

# Same, and record the measured artifact benchmarks/results/coverage-<date>.json.
coverage-record:
    sh scripts/coverage/run.sh --record

demo:
    docker compose -f deploy/compose/docker-compose.yml up --build -d

# Service-level end-to-end tests (S1) against the containerized engine build.
go-test-service: engine
    docker run --rm -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v {{target_vol}}:/target -e SF_ENGINE_BIN=/target/release/sf-engine -w /src golang:1.27 go test ./internal/service/ ./internal/lab/

# Formatting, lints, vet and the full test suite: what every change must pass.
verify: lint go-vet test
