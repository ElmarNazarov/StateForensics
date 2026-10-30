# Plan — API, CLI, SDK, MCP and web UI

## Where it lives

- `apps/web/lib/web.test.ts`
- `internal/api/routes_test.go`
- `internal/mcpserver/mcpserver_test.go`
- `sdk/python/tests/test_client.py`
- `sdk/typescript/test/client.test.ts`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
