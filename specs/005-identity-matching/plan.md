# Plan — Identity and matching

## Where it lives

- `crates/match/src/lib.rs` (fuzzy policy validation, whole-block scoring, limits)
- `crates/engine/src/validate.rs` (fuzzy policy checks in `validate_rules`)
- `internal/service/rules.go` (`AddCrosswalk` prefix and overlap validation)
- `schemas/crosswalk/crosswalk.v1.schema.json` (`$defs/entry`)
- `examples/ambiguous/run.sh`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Feature decisions: [decisions.md](decisions.md); review checklist: [checklists.md](checklists.md).

## Measurements (fuzzy candidate suite)

- `just bench-fuzzy` (`benchmarks/sfbench/fuzzy.go`, holdout pinned by `benchmarks/fuzzy-holdout.lock`;
  scorer tests in `benchmarks/sfbench/fuzzy_test.go`).
- SF-NFR-07 fuzzy precision, 1,122 labelled records: top-1 precision 0.9472 (95% CI
  0.9281–0.9615) with the suite policy (threshold 0.90) — measured-missed; 0.9521 with threshold
  0.95 (sensitivity run). False positives: sister companies differing only in the legal form.
  Exact-key coverage on deterministic keys: 1.0000 at 100k and 500k rows per side
  (`benchmarks/results/nfr01-scale-*`).
