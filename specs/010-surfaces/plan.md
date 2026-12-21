# Plan — API, CLI, SDK, MCP and web UI

## Where it lives

- `apps/web/lib/web.test.ts`
- `internal/api/routes_test.go`
- `internal/api/pagination_test.go`
- `internal/mcpserver/mcpserver_test.go`
- `internal/mcpserver/pagination_test.go`
- `sdk/python/tests/test_client.py`
- `sdk/typescript/test/client.test.ts`
- `tests/parity/` (cross-surface parity, `just parity-test`, CI job `parity`)

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## List pagination (SF-FR-34/35, SF-NFR-16)

- Every list resource returns `{"items": [...], "next": "<cursor>"}`; `next` is absent on the
  last page. Callers pass `next` back unchanged as `?cursor=`; `?limit=` is optional (default
  and cap 1000; the audit chain keeps pages of at most 500). `api/openapi.yaml` documents
  both parameters on every list operation (`scripts/spec/gen_openapi.py`).
- Cursors are opaque (`c1_` + base64url) and keyset-based over the resource's stable id order,
  so items created while a client pages never repeat or shift earlier items. A cursor is bound
  to the path and filters it came from: replaying it on another list or filter, or sending a
  forged one, is `400 INVALID_INPUT`. Authorization runs before any data is read.
- The audit chain still accepts the legacy `?after=<seq>`.
- Carried through: Go client (`client.GetPage`, `client.ListAll`), CLI (`--limit`/`--cursor`
  on `project list`, `source list`, `findings`; without them the CLI follows every cursor),
  TypeScript SDK (`page`, `paginate`, `projectsPage`, `sourcesPage`), Python SDK (`page`,
  `paginate`, `projects_page`, `sources_page`), MCP tool `list_sources` (`limit`, `cursor`)
  and MCP `resources/list` (one summary resource per visible project; the MCP cursor is the API
  cursor; page size `SF_MCP_PAGE_SIZE`, default 100, cap 1000).

## Token revocation

- `POST /v1/tokens/{token}/revoke`: a global admin may revoke any token, anyone else only tokens
  of their own subject (others' token ids are `NOT_FOUND`). Every surface authenticates per
  request, so the next call on REST, CLI, SDKs and MCP (stdio and HTTP) is refused with
  `UNAUTHENTICATED`. CLI: `stateforensics token revoke TOKEN_ID`.

## Cross-surface parity (SF-T-32)

- `tests/parity/run.sh` starts one API (loopback only, no embedded worker, throwaway volume) and
  the MCP Streamable HTTP server in the same network namespace, seeds synthetic projects, rule
  sets and tokens (full, read-only, scoped to another project, revoked, unknown) and runs
  `tests/parity/scenario.json` on eleven surfaces: raw REST, Go client, CLI binary, TypeScript
  SDK, Python SDK, and the MCP server over stdio and HTTP with the Go, the official TypeScript
  (`@modelcontextprotocol/sdk`) and the official Python (`mcp`) MCP client SDKs.
- `tests/parity/compare.py` fails unless every case ran on every surface, every outcome equals
  the expected one (`ok` or a stable error code), successful cases return identical values
  (same ids, same pages, the same job for the same idempotency key) and all six MCP
  client/transport pairs see the same server name, the exact tool list and resource templates.
- CLI additions used by the scenario: `finding FINDING_ID`, `cancel JOB_ID`,
  `reconcile run --no-wait`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
