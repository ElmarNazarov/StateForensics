# StateForensics task runner. Go/Rust/web toolchains run in pinned containers (ADR-0001).
set shell := ["bash", "-cu"]
set export

MSYS_NO_PATHCONV := "1"
# Forward slashes so the bind mount survives bash on Windows as well as Linux/macOS.
root := replace(justfile_directory(), "\\", "/")
go_image := "golang:1.27"
rust_image := "rust:1.100-trixie"
target_vol := env_var_or_default("SF_TARGET_VOL", "sf-target")
# Go packages only: node_modules (apps/web, tests/parity/node) may contain stray .go files from npm packages.
go_pkgs := "./cmd/... ./internal/... ./benchmarks/... ./examples/... ./tests/parity"
py_image := "python:3.12-slim"
node_image := "node:22-bookworm"
redpanda_image := "redpandadata/redpanda:v25.2.10"
clickhouse_image := "clickhouse/clickhouse-server:25.8"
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

# PostgreSQL tests against a throwaway container: the storage contract, migrations and the
# service-level retention, audit chain and backup tests (these need the engine). A skipped
# PostgreSQL test fails the recipe.
go-test-pg: engine
    docker network create sf-test >/dev/null 2>&1 || true
    docker rm -f sf-test-pg >/dev/null 2>&1 || true
    docker run -d --name sf-test-pg --network sf-test -e POSTGRES_PASSWORD=test -e POSTGRES_DB=sf postgres:17-alpine >/dev/null
    sleep 6
    docker run --rm --network sf-test -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v {{target_vol}}:/target -e SF_ENGINE_BIN=/target/release/sf-engine -e GOFLAGS -e SF_TEST_PG_DSN=postgres://postgres:test@sf-test-pg:5432/sf?sslmode=disable -w /src {{go_image}} sh scripts/dev/go-test-pg.sh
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

# S3 CAS contract against a throwaway S3-compatible (MinIO) container. SF_MINIO_IMAGE
# overrides the pinned image; the credentials are throwaway test values.
minio_image := env_var_or_default("SF_MINIO_IMAGE", "bitnamilegacy/minio:2025.4.22")
go-test-s3: engine
    docker network create sf-test >/dev/null 2>&1 || true
    docker rm -f sf-test-minio >/dev/null 2>&1 || true
    docker run -d --name sf-test-minio --network sf-test -e MINIO_ROOT_USER=sftestaccess -e MINIO_ROOT_PASSWORD=sftestsecret-not-real {{minio_image}} >/dev/null
    sleep 8
    docker run --rm --network sf-test -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v {{target_vol}}:/target -e SF_ENGINE_BIN=/target/release/sf-engine -e GOFLAGS -e SF_TEST_S3_ENDPOINT=http://sf-test-minio:9000 -e SF_TEST_S3_ACCESS_KEY=sftestaccess -e SF_TEST_S3_SECRET_KEY=sftestsecret-not-real -w /src {{go_image}} go test -count=1 -run S3 ./internal/cas/ ./internal/backupstore/ ./internal/service/; rc=$?; docker rm -f -v sf-test-minio >/dev/null; exit $rc

# Team profile: Kafka read-only consumer against a throwaway local Redpanda broker.
go-test-kafka:
    docker network create sf-test >/dev/null 2>&1 || true
    docker rm -f sf-test-kafka >/dev/null 2>&1 || true
    docker run -d --name sf-test-kafka --network sf-test {{redpanda_image}} redpanda start --mode dev-container --smp 1 --kafka-addr PLAINTEXT://0.0.0.0:9092 --advertise-kafka-addr PLAINTEXT://sf-test-kafka:9092 >/dev/null
    for i in $(seq 1 30); do docker exec sf-test-kafka rpk cluster health 2>/dev/null | grep -q 'Healthy:.*true' && break; sleep 2; done
    docker run --rm --network sf-test -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -e GOFLAGS=-buildvcs=false -e SF_TEST_KAFKA_BROKERS=sf-test-kafka:9092 -w /src {{go_image}} go test -count=1 -run KafkaLive ./internal/sources/; rc=$?; docker rm -f sf-test-kafka >/dev/null; exit $rc

# Team profile: optional ClickHouse analytical index against a throwaway local server.
go-test-clickhouse:
    docker network create sf-test >/dev/null 2>&1 || true
    docker rm -f sf-test-ch >/dev/null 2>&1 || true
    docker run -d --name sf-test-ch --network sf-test -e CLICKHOUSE_USER=sf -e CLICKHOUSE_PASSWORD=test-only -e CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 {{clickhouse_image}} >/dev/null
    for i in $(seq 1 30); do docker exec sf-test-ch clickhouse-client --user sf --password test-only -q 'SELECT 1' >/dev/null 2>&1 && break; sleep 2; done
    docker run --rm --network sf-test -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -e GOFLAGS=-buildvcs=false -e SF_TEST_CLICKHOUSE_URL=http://sf-test-ch:8123 -e SF_TEST_CLICKHOUSE_USER=sf -e SF_TEST_CLICKHOUSE_PASSWORD=test-only -w /src {{go_image}} go test -count=1 -run ClickHouse ./internal/analytics/; rc=$?; docker rm -f sf-test-ch >/dev/null; exit $rc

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

# --- Spec-driven development gates ------------------------------------------------
# The requirement registry, master specification and traceability matrix live outside this
# repository. Set SF_INTERNAL_DIR to a checkout of them (same relative layout) for the full
# checks; the default is <repo>/.internal (git-ignored). Without it, checks that need those
# files print SKIPPED and the rest run against specs/revision-manifest.json.
internal_dir := replace(env_var_or_default("SF_INTERNAL_DIR", ""), "\\", "/")
spec_internal := if internal_dir == "" { "" } else { "-v '" + internal_dir + ":/internal' -e SF_INTERNAL_DIR=/internal " }
spec_run := "docker run --rm -v '" + root + ":/src' " + spec_internal + "-v sf-pip:/root/.cache/pip -w /src " + py_image + " sh scripts/spec/run.sh"

spec-check:
    {{spec_run}} check.py

spec-trace:
    {{spec_run}} trace.py

spec-contract-check:
    {{spec_run}} contracts.py

# Regenerate specs/revision-manifest.json from the internal specification (needs SF_INTERNAL_DIR
# or <repo>/.internal; prints SKIPPED otherwise). spec-check reports drift between the two.
spec-manifest:
    {{spec_run}} manifest.py

# Expected to fail until every requirement is independently accepted (SD-09).
spec-release-check: spec-check spec-trace spec-contract-check
    {{spec_run}} release_check.py

# --- Cross-surface parity (SF-T-32) ------------------------------------------------
# One API, one scenario: REST, CLI, Go/TypeScript/Python SDKs and MCP over stdio and HTTP
# with the Go, TypeScript and Python MCP client SDKs must agree on results, errors and refusals.
parity-test: engine
    ENGINE_VOL={{target_vol}} sh tests/parity/run.sh "{{root}}"

# --- Benchmark -------------------------------------------------------------------
# Labelled suite v2 (default): 80 public + 24 locked holdout cases (writes measured artifacts).
# partial_feed is labelled SOURCE_GAP throughout (spec §8.3, D-006-17); lock labelled-v2-holdout.lock.
bench split="all": engine
    {{go_run}} go run ./benchmarks/sfbench -split {{split}} -out benchmarks/results

# The original labelled suite v1 (lock benchmarks/holdout.lock), kept runnable as evidence.
bench-v1 split="all": engine
    {{go_run}} go run ./benchmarks/sfbench -suite labelled-v1 -split {{split}} -out benchmarks/results

# Persistence and recovery measurements (SF-NFR-17 lease recovery, SF-NFR-18 backup/restore)
# with production lease/reaper timings; writes benchmarks/results/sfops-*.json|md.
bench-ops *args:
    {{go_run}} go run ./benchmarks/sfops -out benchmarks/results {{args}}

# Same suite, plus export and fresh offline replay of every exportable finding (SF-NFR-11).
bench-replay split="all": engine
    {{go_run}} go run ./benchmarks/sfbench -split {{split}} -replay -out benchmarks/results

# Fuzzy candidate suite (SF-NFR-07): precision/recall of review candidates against ground truth.
bench-fuzzy split="all": engine
    {{go_run}} go run ./benchmarks/sfbench -suite fuzzy -split {{split}} -out benchmarks/results

# Performance targets (sfperf). The container is limited to SF_BENCH_CPUS (default 8, the
# SF-NFR-01 reference vCPU count); the artifact records CPUs, memory, commit and images.
bench_cpus := env_var_or_default("SF_BENCH_CPUS", "8")
# Optional container memory limit (e.g. 12g): a run that exceeds it fails inside the
# container and still writes a failure artifact instead of exhausting the Docker host.
bench_memory := env_var_or_default("SF_BENCH_MEMORY", "")
bench_mem_flag := if bench_memory == "" { "" } else { "--memory " + bench_memory + " --memory-swap " + bench_memory }
perf_run := "docker run --rm --cpus " + bench_cpus + " " + bench_mem_flag + " -v '" + root + ":/src' -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v " + target_vol + ":/target -e SF_ENGINE_BIN=/target/release/sf-engine -e SF_GO_IMAGE=" + go_image + " -e SF_RUST_IMAGE=" + rust_image + " -e SF_COMMIT -w /src " + go_image

# SF-NFR-01: parse + exact match + compare of N synthetic rows per side (default 1M).
bench-scale rows="1000000": engine
    SF_COMMIT="$(git rev-parse --short HEAD)$(git diff --quiet HEAD -- . ':!benchmarks/results' || echo -dirty)" {{perf_run}} go run ./benchmarks/sfperf scale -rows {{rows}} -out benchmarks/results

# SF-NFR-04: event-to-classification latency (and investigation latency) on the local profile.
bench-latency background="100000" iterations="30": engine
    SF_COMMIT="$(git rev-parse --short HEAD)$(git diff --quiet HEAD -- . ':!benchmarks/results' || echo -dirty)" {{perf_run}} go run ./benchmarks/sfperf latency -background {{background}} -iterations {{iterations}} -out benchmarks/results

# SF-NFR-16: metadata API p95 with N concurrent clients (Go load generator, loopback).
bench-api clients="50" duration="60s": engine
    SF_COMMIT="$(git rev-parse --short HEAD)$(git diff --quiet HEAD -- . ':!benchmarks/results' || echo -dirty)" {{perf_run}} go run ./benchmarks/sfperf api -clients {{clients}} -duration {{duration}} -out benchmarks/results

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

# Runtime proof that the lab containers have no egress and cannot reach the core network.
lab-isolation-check:
    sh scripts/dev/lab-isolation-check.sh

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

# Keyboard-only web review (SF-T-31) with axe-core, real API + lab fixture, isolated network.
web-e2e:
    sh scripts/dev/web-e2e.sh

# Service-level end-to-end tests (S1) against the containerized engine build.
go-test-service: engine
    docker run --rm -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v {{target_vol}}:/target -e SF_ENGINE_BIN=/target/release/sf-engine -w /src golang:1.27 go test ./internal/service/ ./internal/lab/

# Formatting, lints, vet and the full test suite: what every change must pass.
verify: lint go-vet test

# --- Distribution checks ------------------------------------------------------------
# Secret scan of the full git history (gitleaks, pinned image, .gitleaks.toml); run from a
# regular clone, not a git worktree.
secret-scan:
    sh scripts/dev/secret-scan.sh

# Alert rules: promtool check rules and the promtool unit tests (alerts.test.yaml).
alerts-test:
    sh scripts/dev/alerts-test.sh

# Clean install of the Compose demo as the README documents it, then down -v. Uses the
# Compose project SF_COMPOSE_PROJECT (default sf-clean-install) so an existing demo stack
# and its volumes stay untouched; needs 127.0.0.1:8080 free.
compose-clean-install:
    COMPOSE_PROJECT_NAME="${SF_COMPOSE_PROJECT:-sf-clean-install}" bash scripts/dev/compose-clean-install.sh

# Helm chart on a running kind cluster (kind, kubectl, helm on PATH): builds the image,
# installs, checks health, the API and helm test.
helm-kind cluster="sf-ci":
    docker build -f deploy/docker/Dockerfile -t stateforensics:ci .
    KIND_CLUSTER={{cluster}} SF_IMAGE=stateforensics:ci bash scripts/dev/helm-kind.sh

# Cross-cutting suites (tests/contract, tests/e2e, tests/security, tests/recovery): every
# contract suite against every implementation, the CLI end to end, cross-project and at-rest
# security, worker loss, graceful drain. Their PostgreSQL parts run in go-test-pg.
test-suites: engine
    {{go_run}} go vet ./tests/internal/... ./tests/contract/... ./tests/e2e/... ./tests/security/... ./tests/recovery/...
    {{go_run}} go test -count=1 ./tests/internal/... ./tests/contract/... ./tests/e2e/... ./tests/security/... ./tests/recovery/...

# Unit tests of the spec gates: feature readiness (SD-03), the test-first rule (SD-05) and both
# modes of the gates (internal specification present, and public mode); synthetic fixtures only.
spec-test:
    {{py_run}} sh -c "apt-get update -qq >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends git >/dev/null && pip install -q pyyaml pytest && python -m pytest -q -p no:cacheprovider scripts/spec"

# Hand-authored unseen-failure holdout (benchmarks/unseen/cases, pinned by
# benchmarks/unseen-holdout.lock): failure families the generator does not produce.
# Writes benchmarks/results/sfbench-unseen-*.json|md.
bench-unseen *args: engine
    {{go_run}} go run ./benchmarks/sfbench -suite unseen -out benchmarks/results {{args}}

# Validate the unseen fixtures (sources, ingest, rule sets) without reconciling.
bench-unseen-check: engine
    {{go_run}} go run ./benchmarks/sfbench -suite unseen -check

# Unit tests of the adapters/ and labs/ catalog drift check (scripts/spec/layout.py, run by spec-check).
spec-layout-test:
    {{spec_run}} test_layout.py

# Live read-only tests of the stream adapters against throwaway containers (removed on exit):
# the RabbitMQ mirror queue (rabbitmq:4.0.9) and a real Debezium pipeline (PostgreSQL 17,
# Debezium 3.3 on Kafka Connect, Redpanda). Same script as the CI job stream-live.
go-test-rabbitmq:
    sh scripts/dev/stream-live.sh rabbit

go-test-debezium:
    sh scripts/dev/stream-live.sh debezium

go-test-stream-live:
    sh scripts/dev/stream-live.sh all

# Helm chart (team profile) on a throwaway kind cluster of 1 control plane + 3 workers with
# Calico: spread across nodes, NetworkPolicy isolation of the lab and lab workers probed from
# inside the pods, lab worker secret scope, and a killed worker node. Creates and deletes the
# cluster itself (kind, kubectl, helm, jq on PATH).
helm-multinode:
    docker build -f deploy/docker/Dockerfile -t stateforensics:ci .
    SF_IMAGE=stateforensics:ci SF_MN_REPORT=build/helm-multinode.json bash scripts/dev/helm-multinode.sh

# The Go test suite as Windows binaries under Wine in Docker (the CI job cli-windows runs it
# natively on Windows). Optional package patterns narrow it down.
go-test-windows *pkgs:
    bash scripts/dev/go-test-windows.sh {{pkgs}}

# SF-NFR-18 backup and restore drill on the team profile: PostgreSQL metadata, S3-compatible
# (MinIO) CAS and an S3 backup bucket in throwaway containers named SF_DRILL_PREFIX-* (removed
# with their volumes afterwards). scales are fractions of the declared reference dataset
# (benchmarks/sfops/drill.go); results above the largest scale are extrapolated and labelled
# so. Writes benchmarks/results/nfr18-backup-*.json|md. Credentials are throwaway test values.
drill_prefix := env_var_or_default("SF_DRILL_PREFIX", "sf-drill")

bench-backup-drill scales="0.05,0.1,0.25": engine
    #!/usr/bin/env bash
    set -euo pipefail
    p="{{drill_prefix}}"
    cleanup() { docker rm -f -v "$p-pg" "$p-minio" >/dev/null 2>&1 || true; docker network rm "$p-net" >/dev/null 2>&1 || true; }
    trap cleanup EXIT
    cleanup
    docker network create "$p-net" >/dev/null
    docker run -d --name "$p-pg" --network "$p-net" -e POSTGRES_PASSWORD=drill-only -e POSTGRES_DB=sf postgres:17-alpine >/dev/null
    docker run -d --name "$p-minio" --network "$p-net" -e MINIO_ROOT_USER=sfdrillaccess -e MINIO_ROOT_PASSWORD=sfdrillsecret-not-real {{minio_image}} >/dev/null
    for i in $(seq 1 60); do docker exec "$p-pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1 && break; sleep 2; done
    sleep 8
    docker run --rm --network "$p-net" -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v {{target_vol}}:/target \
      -e SF_ENGINE_BIN=/target/release/sf-engine -e GOFLAGS=-buildvcs=false \
      -e SF_BENCH_PG_DSN="postgres://postgres:drill-only@$p-pg:5432/sf?sslmode=disable" -e SF_BENCH_S3_ENDPOINT="http://$p-minio:9000" \
      -e SF_BENCH_S3_ACCESS_KEY=sfdrillaccess -e SF_BENCH_S3_SECRET_KEY=sfdrillsecret-not-real \
      -e SF_BENCH_PG_IMAGE=postgres:17-alpine -e SF_BENCH_MINIO_IMAGE={{minio_image}} \
      -w /src {{go_image}} go run ./benchmarks/sfops -scales {{scales}} -store pg -cas s3 -backup-target s3 -out benchmarks/results

# Second version of the unseen-failure holdout (benchmarks/unseen-v2/cases, pinned by
# benchmarks/unseen-v2-holdout.lock); every fixture is valid against its declared source spec.
# Writes benchmarks/results/sfbench-unseen-v2-*.json|md.
bench-unseen-v2 *args: engine
    {{go_run}} go run ./benchmarks/sfbench -suite unseen-v2 -out benchmarks/results {{args}}

# Validate the v2 fixtures without reconciling; ingest quarantine or gaps fail the check unless
# the case declares them as its intended mechanic.
bench-unseen-v2-check: engine
    {{go_run}} go run ./benchmarks/sfbench -suite unseen-v2 -check
