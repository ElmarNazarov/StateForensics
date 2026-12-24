# Tasks — API, CLI, SDK, MCP and web UI

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-33 — verified (Keyboard-only Playwright review with axe-core WCAG 2.1 A/AA checks runs in the CI job web-e2e (just web-e2e), not in just test.)
- [x] SF-FR-34 — verified (tests/parity drives one scenario with full, read-only, foreign-project, revoked and unknown tokens through REST, the Go client, the CLI, the TypeScript and Python SDKs and MCP over stdio and HTTP (Go, TypeScript and Python MCP clients); CI job parity (just parity-test).)
- [x] SF-FR-35 — verified
- [x] SF-FR-37 — verified (Transform and lab-adapter plugins run in a WASM sandbox (specs/017); connector plugins are refused (adapters are built in) and S10 alerts are pull-based only (no outbound delivery, ADR-0003).)
- [x] SF-NFR-16 — verified (Measured p95 92 ms at 50 concurrent clients (target 500 ms) on one local node with the file metadata store and the load generator on the same machine; not measured on PostgreSQL or the team topology.)
- [x] SF-NFR-20 — verified (Keyboard-only walkthrough and axe-core WCAG 2.1 A/AA checks on every screen (CI job web-e2e); EN/RU dictionary and status glyphs unit-tested.)
- [x] SF-T-31 — verified (Source, Mapping, Case and Recovery are reviewed keyboard-only against the real API, engine and lab fixture on an internal Docker network (CI job web-e2e).)
- [x] SF-T-32 — verified (Parity across REST, CLI, SDKs and MCP runs in the CI job parity (just parity-test), not in just test.)

## Review and approval parity, Content-Security-Policy

- [x] Compare the review/approval flows of REST (`internal/api/api.go`), CLI (`cmd/cli`) and the console; list the gaps (SF-FR-33, SF-FR-34).
- [x] Failing tests first: `apps/web/lib/web.test.ts` review logic, `internal/api/webcsp_test.go`, `apps/web-e2e/tests/keyboard-approvals.spec.ts`.
- [x] Console: match-candidate accept/reject, gap attestation request/approve and close, source spec revision approval, schedule create/approve/revoke, finding disposition, experiment approve/reject/run; four-eyes refusals explained; EN/RU strings (SF-FR-33, SF-NFR-20).
- [x] Keyboard-only e2e with axe-core for each new flow, including a four-eyes refusal (SF-T-31).
- [x] Per-page hashed `script-src` without `'unsafe-inline'`; strict policy for API and non-HTML responses; e2e fails on any CSP violation (SF-NFR-20).
- [x] Console for the section 9 additions (SF-FR-33, SF-FR-34): run review (accept/reject with comment, four eyes, final) and resume of failed or cancelled runs (Reconciliations), plan cancel with reason as a terminal state (Recovery lab), entity across sources with explicit NOT_FOUND/INCONCLUSIVE (case), rule components by version with content hashes (Rules). Logic in `apps/web/lib/review.ts` with unit tests.
- [ ] Keyboard e2e for run review by a second user, plan cancel and the entity panel is written in `keyboard-review.spec.ts` (SF-T-31); not yet run (`just web-e2e`).

## Regression fixes

- [x] CLI `reconcile run --spec` reuses an approved rule set version whose spec matches apart from its version number, instead of approving a new version on every run (the server's rule hash covers the version) (SF-FR-34; `cmd/cli/rules_cli_test.go::TestCLIRulesReuseApprovedLocal`)
