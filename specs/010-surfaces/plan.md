# Plan — API, CLI, SDK, MCP and web UI

## Where it lives

- `apps/web/lib/web.test.ts`
- `apps/web-e2e/tests/keyboard-review.spec.ts` (Playwright, keyboard only, axe-core)
- `apps/web-e2e/tests/keyboard-approvals.spec.ts` (review and approval flows, keyboard only, axe-core)
- `internal/api/webcsp_test.go` (Content-Security-Policy of the web UI and the API)
- `internal/api/routes_test.go`
- `internal/api/pagination_test.go`
- `internal/mcpserver/mcpserver_test.go`
- `internal/mcpserver/pagination_test.go`
- `sdk/python/tests/test_client.py`
- `sdk/typescript/test/client.test.ts`
- `tests/parity/` (cross-surface parity, `just parity-test`, CI job `parity`)

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Web UI

- Data fetching: TanStack Query behind `useGet` (`apps/web/lib/api.ts`); query keys follow
  the resource path (`queryKeyOf` in `apps/web/lib/http.ts`) so a mutation invalidates a
  resource and everything below it. No silent retries, no refetch on focus, cache cleared on
  sign-in/sign-out.
- Evidence graph: @xyflow/react, read-only (`apps/web/components/Timeline.tsx`), fed by the
  framework-free `apps/web/lib/flow.ts`. Meaning never depends on colour: edge strength is
  line style/width, evidence and missing events are shape plus accessible text, every node is
  a keyboard button, and a table view carries the same data. Event nodes declare their
  handles (`EVENT_HANDLES`) instead of relying on DOM measurement: @xyflow/react drops
  measured handle bounds when the node objects are replaced right after mounting (the
  hypotheses or a refetch arriving, a focus change) and then draws no edges at all, which
  made the web-e2e edge check flaky. The e2e walkthrough also checks that edges stay drawn
  while a node is focused and after Escape.
- Rules screen shows the rule set's field mapping (`apps/web/lib/mapping.ts`) next to its
  approval, so the second reviewer sees what they approve (Source → Mapping step of SF-T-31).
- Job-creating requests carry an Idempotency-Key that also works outside secure contexts
  (plain HTTP by host name has no `crypto.randomUUID`).
- End-to-end: `just web-e2e` (`scripts/dev/web-e2e.sh`) builds the release image, starts the
  API (file store, bootstrap admin) and the lab fixture on an `--internal` Docker network
  with the synthetic `examples/` files (erp-demo, ambiguous) mounted read-only as the import
  root, and runs Playwright in
  `mcr.microsoft.com/playwright:v1.66.1-noble` on the same network. CI job `web-e2e` runs
  the same script. Both specs fail on any Content-Security-Policy violation in the page.
- Review and approval parity (§9, §17.1 "all user surfaces consistent"): every review or
  approval flow of the REST API and CLI has a keyboard-operable control in the console, built
  on the same API endpoints: match-candidate accept/reject (Rules), gap accepted-loss
  attestation request and approval and gap close (Sources), source spec revision approval
  (Sources), schedule create/approve/revoke (Reconciliations), finding disposition review and
  cause-injection experiment approve/reject/run (case). Which controls are offered and how a
  refusal is explained is framework-free logic in `apps/web/lib/review.ts`; the server decides
  every approval. A four-eyes refusal is shown in the dialog with its own explanation; an
  accepted loss is shown as still incomplete and a lab reproduction as not proof of the
  production cause (no false green). `DecisionAction` (`apps/web/components/ui.tsx`) is the
  pattern for further recorded decisions with a comment or reason (e.g. a run review or a
  plan cancellation).
- Content-Security-Policy (`internal/api/webcsp.go`): API and non-HTML responses get
  `default-src 'none'`; each exported HTML page gets `script-src 'self'` plus the SHA-256
  hashes of exactly its own inline scripts (computed once per file version, cached by size and
  modification time), with `object-src 'none'`, `base-uri 'none'` and `frame-ancestors 'none'`.
  `style-src 'self'` without `'unsafe-inline'`: the exported screens have no style attribute or
  `<style>` element and React applies style props through the CSSOM; only the framework's
  built-in error and not-found fallbacks lose their inline styling (decision note in webcsp.go).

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

## Section 9 resources (entity views, resume/review, rule components, plan cancel)

- Service: `internal/service/surface.go`; REST: `internal/api/surface.go`; Go client:
  `internal/client/surface.go`; CLI: `cmd/cli/surface.go`; OpenAPI route table:
  `scripts/spec/gen_openapi.py`.
- Entity views reuse the case rebuild of investigations (`caseInputs` plus a focused engine
  `pipeline` call with `include_views`), so they show exactly what the run saw.
- Rule components are projections of rule-set versions, not a second store: one review and
  approval path, one hash chain of versions, no migration.
- Tests: `internal/service/surface_test.go`, `internal/api/surface_test.go`,
  `cmd/cli/surface_test.go`; cross-surface parity cases in `tests/parity/scenario.json`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Web stack (TanStack Query, @xyflow/react, Playwright): `docs/adr/0002-scope-and-deviations.md`.

## Measurements (API load)

- SF-NFR-16: `just bench-api` (`benchmarks/sfperf/api.go`, Go load generator, 50 concurrent
  clients, 60 s, metadata endpoint mix over the real REST handler on loopback): p95 92.0 ms,
  0 errors (`benchmarks/results/nfr16-api-50c-20261221T201939Z.md`). Local node with the file
  store; load generator on the same host.
