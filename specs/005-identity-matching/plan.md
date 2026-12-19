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
