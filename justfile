# StateForensics task runner. Go/Rust/web toolchains run in pinned containers (ADR-0001).
set shell := ["bash", "-cu"]
set export

MSYS_NO_PATHCONV := "1"
root := justfile_directory()
go_image := "golang:1.27"
rust_image := "rust:1.100-trixie"
py_image := "python:3.12-slim"
node_image := "node:22-bookworm"

go_run := "docker run --rm -v " + root + ":/src -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v sf-target:/target -e SF_ENGINE_BIN=/target/release/sf-engine -w /src " + go_image
rust_run := "docker run --rm -v " + root + ":/src -v sf-cargo:/usr/local/cargo/registry -v sf-target:/target -e CARGO_TARGET_DIR=/target -w /src " + rust_image
py_run := "docker run --rm -v " + root + ":/src -v sf-pip:/root/.cache/pip -w /src " + py_image
node_run := "docker run --rm -v " + root + ":/src -v sf-npm:/root/.npm -w /src " + node_image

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
    {{go_run}} go test ./...

# PostgreSQL contract tests against a throwaway container.
go-test-pg:
    docker network create sf-test >/dev/null 2>&1 || true
    docker rm -f sf-test-pg >/dev/null 2>&1 || true
    docker run -d --name sf-test-pg --network sf-test -e POSTGRES_PASSWORD=test -e POSTGRES_DB=sf postgres:17-alpine >/dev/null
    sleep 6
    docker run --rm --network sf-test -v {{root}}:/src -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -e SF_TEST_PG_DSN=postgres://postgres:test@sf-test-pg:5432/sf?sslmode=disable -w /src {{go_image}} go test -run PG ./internal/...
    docker rm -f sf-test-pg >/dev/null

go-vet:
    {{go_run}} go vet ./...

go-build:
    {{go_run}} sh -c "mkdir -p bin && for c in cli api worker connector mcp labsvc; do CGO_ENABLED=0 go build -o bin/linux/$c ./cmd/$c || exit 1; done && GOOS=windows CGO_ENABLED=0 go build -o bin/windows/stateforensics.exe ./cmd/cli"

# --- Python AI ----------------------------------------------------------------
py-test:
    {{py_run}} sh -c "pip install -q -e 'ai[dev]' -e 'sdk/python[dev]' && ruff check ai sdk/python && mypy ai/stateforensics_ai && pytest -q ai/tests sdk/python/tests"

# --- Web + TS SDK ---------------------------------------------------------------
web-test:
    {{node_run}} sh -c "cd sdk/typescript && npm ci --no-audit --no-fund && npm test && cd ../../apps/web && npm ci --no-audit --no-fund && npm run lint && npm test && npm run build"

# --- Spec-driven development gates (§16.4) ---------------------------------------
spec-check:
    python scripts/spec/check.py

spec-trace:
    python scripts/spec/trace.py

spec-contract-check:
    python scripts/spec/contracts.py

spec-release-check: spec-check spec-trace spec-contract-check
    python scripts/spec/release_check.py

# --- Benchmark -------------------------------------------------------------------
bench: engine
    {{go_run}} go run ./benchmarks/cmd/sfbench -out benchmarks/results

# --- Everything --------------------------------------------------------------------
test: spec-check spec-contract-check rust-test go-test py-test web-test

demo:
    docker compose -f deploy/compose/docker-compose.yml up --build -d

# Service-level end-to-end tests (S1) against the containerized engine build.
go-test-service: engine
    docker run --rm -v "{{justfile_directory()}}:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v sf-target:/target -e SF_ENGINE_BIN=/target/release/sf-engine -w /src golang:1.27 go test ./internal/service/ ./internal/lab/

# Labelled benchmark suite (writes benchmarks/results)
bench split="all":
    sh scripts/dev/go.sh 'go run ./benchmarks/sfbench -split {{split}}'
