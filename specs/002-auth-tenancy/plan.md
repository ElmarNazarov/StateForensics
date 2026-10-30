# Plan — Projects, roles and isolation

## Where it lives

- `crates/artifact/src/bundle.rs`
- `internal/api/api_test.go`
- `internal/auth/auth_test.go`
- `internal/runtime/runtime_test.go`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
