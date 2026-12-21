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

## Measurements (API load)

- SF-NFR-16: `just bench-api` (`benchmarks/sfperf/api.go`, Go load generator, 50 concurrent
  clients, 60 s, metadata endpoint mix over the real REST handler on loopback): p95 92.0 ms,
  0 errors (`benchmarks/results/nfr16-api-50c-20261221T201939Z.md`). Local node with the file
  store; load generator on the same host.
