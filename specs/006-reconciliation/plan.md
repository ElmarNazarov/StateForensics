# Plan — Invariants, completeness and findings

## Where it lives

- `crates/canonical/src/units.rs`
- `crates/diff/tests/reconcile.rs`
- `crates/engine/tests/dispatch.rs`
- `crates/graph/tests/graph.rs`
- `crates/match/src/lib.rs`
- `examples/late-data/run.sh`
- `internal/service/s1_test.go`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Knowledge-time completeness, gap closure and attestation, stream watermarks, API completeness: `docs/adr/0004-knowledge-time-cutoffs.md` and `specs/013-knowledge-time-completeness/` (supersedes ADR-0003 decision 1).
