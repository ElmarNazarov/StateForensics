# Plan — Canonical events and semantic normalisation

## Where it lives

- `crates/canonical/src/normalize.rs` (list/set normalisation)
- `crates/canonical/src/units.rs` (`convert_at`: validity-aware rates)
- `crates/canonical/src/value.rs` (`Value::List`, `Value::Set`, `canonical_key`)
- `crates/diff/src/dsl.rs` (collection comparison, `contains`, tolerance scale)
- `crates/diff/tests/reconcile.rs`
- `internal/service/sources.go` (`list`/`set` field validation and record schema)
- `schemas/source/source-spec.v1.schema.json`, `schemas/rule/rule-spec.v1.schema.json`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Feature decisions: [decisions.md](decisions.md); review checklist: [checklists.md](checklists.md).
