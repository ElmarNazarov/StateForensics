# Plan — Governance and spec-driven delivery

## Where it lives

- `crates/diff/tests/reconcile.rs`
- `internal/api/routes_test.go`
- `scripts/spec/check.py`
- `scripts/spec/contracts.py`
- `scripts/spec/release_check.py`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
