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
- `internal/sources/file.go`, `internal/sources/sql.go`, `internal/sources/connector.go` (routing, encodings, limits, privileges)
- `internal/service/source_lifecycle.go`, `internal/service/source_schema.go`, `internal/service/snapshot_dedup.go`, `internal/service/quarantine.go`, `internal/service/source_profile.go`, `internal/service/limits.go`
- `internal/service/quotas.go` (ingest quotas, refusal and backpressure; tests in `internal/service/ingest_quota_test.go` and `internal/service/ingest_quota_internal_test.go`)
- `internal/sources/sql_live_test.go` (run with `just go-test-sql-live`)

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Source lifecycle, schema history, SQL dedup, raw quarantine, four-eyes, event budget, encodings, ingest quotas: `decisions.md` (D-01 to D-12); review checklist in `checklists.md`.
- Knowledge-time completeness, gap closure and attestation, stream watermarks, API completeness: `docs/adr/0004-knowledge-time-cutoffs.md` and `specs/013-knowledge-time-completeness/` (supersedes ADR-0003 decision 1).
