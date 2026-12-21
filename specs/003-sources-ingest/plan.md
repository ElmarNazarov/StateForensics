# Plan — Read-only sources and ingestion ledger

## Where it lives

- `crates/artifact/src/bundle.rs`
- `crates/canonical/src/envelope.rs`
- `crates/diff/tests/reconcile.rs`
- `crates/engine/src/pipeline.rs`
- `examples/1c-odata-mock/run.sh`
- `examples/events-demo/run.sh`
- `internal/api/api_test.go`
- `internal/sources/sources_test.go`
- `internal/storage/store_test.go`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Knowledge-time completeness, gap closure and attestation, stream watermarks, API completeness: `docs/adr/0004-knowledge-time-cutoffs.md` and `specs/013-knowledge-time-completeness/` (supersedes ADR-0003 decision 1).
