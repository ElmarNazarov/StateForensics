# Acceptance — API, CLI, SDK, MCP and web UI

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

None for the requirements mapped here; MCP host compatibility is tested with the Go,
TypeScript and Python MCP client SDKs only (`tests/parity`).

## Verified, awaiting independent acceptance

- SF-FR-33, SF-NFR-20, SF-T-31: `just web-e2e` (CI job `web-e2e`) — keyboard-only Playwright
  review with axe-core, real API, engine and lab fixture on an isolated network; covers every
  review and approval flow the REST API and CLI offer (identity queue, schedules, source spec
  revisions, gap attestation with four eyes, finding disposition, experiment decision) and
  fails on any Content-Security-Policy violation.
- SF-NFR-20 (§17.1 web hardening): `internal/api/webcsp_test.go` — HTML pages allow only their
  own hashed inline scripts, no `'unsafe-inline'` script source; API and other responses are strict.
- SF-FR-34, SF-T-32: `just parity-test` (CI job `parity`) — one scenario, every surface.
- SF-NFR-16: `benchmarks/results/nfr16-api-50c-20261221T201939Z.md` — p95 92 ms at 50 clients.
