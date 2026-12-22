# Plan — Governance and spec-driven delivery

## Where it lives

- `crates/diff/tests/reconcile.rs`
- `internal/api/routes_test.go`
- `scripts/spec/check.py`
- `scripts/spec/contracts.py`
- `scripts/spec/release_check.py`
- `scripts/spec/layout.py` (section 10: `adapters/` and `labs/` catalogs match the registered adapters and lab profiles; unit tests in `scripts/spec/test_layout.py`)

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Behaviour, contract and security-model changes go through an RFC before implementation (SD-10): `docs/rfcs/README.md`; the pull request template asks for the RFC link.
