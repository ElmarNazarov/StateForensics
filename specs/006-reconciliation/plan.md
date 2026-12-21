# Plan — Invariants, completeness and findings

## Where it lives

- `crates/canonical/src/units.rs`
- `crates/diff/src/dsl.rs` (ambiguous authority, rates at the cutoff, tolerance, collections)
- `crates/diff/src/reconcile.rs` (scoped keys, revision chains, digests)
- `crates/diff/src/rules.rs` (closed rule documents, `NegativeControl`)
- `crates/engine/src/validate.rs` (`validate_rules`: overlap, conversions, negative control)
- `crates/engine/tests/determinism.rs` (cross-process and thread-count determinism)
- `crates/diff/tests/reconcile.rs`
- `crates/engine/tests/dispatch.rs`
- `crates/graph/tests/graph.rs`
- `crates/match/src/lib.rs`
- `examples/late-data/run.sh`
- `internal/service/s1_test.go`
- `internal/service/reconcile.go` (occurrences, scopes, pinned inputs, filters)
- `internal/service/investigate.go` (`loadCase` on pinned inputs)
- `internal/service/findings_lifecycle_test.go`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Feature decisions: [decisions.md](decisions.md); review checklist: [checklists.md](checklists.md).
- Knowledge-time completeness, gap closure and attestation, stream watermarks, API completeness: `docs/adr/0004-knowledge-time-cutoffs.md` and `specs/013-knowledge-time-completeness/` (supersedes ADR-0003 decision 1).
