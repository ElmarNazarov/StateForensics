# Plan — API, CLI, SDK, MCP and web UI

## Where it lives

- `apps/web/lib/web.test.ts`
- `apps/web-e2e/tests/keyboard-review.spec.ts` (Playwright, keyboard only, axe-core)
- `internal/api/routes_test.go`
- `internal/mcpserver/mcpserver_test.go`
- `sdk/python/tests/test_client.py`
- `sdk/typescript/test/client.test.ts`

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
  a keyboard button, and a table view carries the same data.
- Rules screen shows the rule set's field mapping (`apps/web/lib/mapping.ts`) next to its
  approval, so the second reviewer sees what they approve (Source → Mapping step of SF-T-31).
- Job-creating requests carry an Idempotency-Key that also works outside secure contexts
  (plain HTTP by host name has no `crypto.randomUUID`).
- End-to-end: `just web-e2e` (`scripts/dev/web-e2e.sh`) builds the release image, starts the
  API (file store, bootstrap admin) and the lab fixture on an `--internal` Docker network
  with the synthetic `examples/erp-demo` files mounted read-only, and runs Playwright in
  `mcr.microsoft.com/playwright:v1.66.1-noble` on the same network. CI job `web-e2e` runs
  the same script.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Web stack (TanStack Query, @xyflow/react, Playwright): `docs/adr/0002-scope-and-deviations.md`.
