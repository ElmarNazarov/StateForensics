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
redpanda_image := "redpandadata/redpanda:v25.2.10"
clickhouse_image := "clickhouse/clickhouse-server:25.8"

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

go-build:
    {{go_run}} sh -c "mkdir -p bin && for c in cli api worker connector mcp labsvc; do CGO_ENABLED=0 go build -o bin/linux/$c ./cmd/$c || exit 1; done && GOOS=windows CGO_ENABLED=0 go build -o bin/windows/stateforensics.exe ./cmd/cli"

# --- Python AI ----------------------------------------------------------------
py-test:
    {{py_run}} sh -c "pip install -q 'pydantic>=2.7,<3' pytest && (cd ai && python -m pytest -q -p no:cacheprovider) && (cd sdk/python && python -m pytest -q -p no:cacheprovider)"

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

demo:
    docker compose -f deploy/compose/docker-compose.yml up --build -d

# Service-level end-to-end tests (S1) against the containerized engine build.
go-test-service: engine
    docker run --rm -v "{{root}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v {{target_vol}}:/target -e SF_ENGINE_BIN=/target/release/sf-engine -w /src golang:1.27 go test ./internal/service/ ./internal/lab/

# Formatting, lints, vet and the full test suite: what every change must pass.
verify: rust-fmt rust-lint go-vet test
