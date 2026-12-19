# Checklists — Recovery planning and lab rehearsal

## Safety (constitution)

- [x] No code path writes to a production source, publishes to a live topic or runs
      free-form SQL/commands; every lab effect is recorded in the in-memory fixture and
      outbound effects are mock records (`mock://outbox`).
- [x] `manual_correction` and direct mutation never execute (model, SDK `Apply`, runner).
- [x] The lab receives synthetic tokenized state only (canary and outcome checks).
- [x] Runner → lab calls are authenticated per trial; unsigned or cross-project calls fail.
- [x] Fixtures are synthetic (`internal/lab/profiles.go`, `internal/service/testdata`).

## Verdict guards

- [x] Baseline read back from the lab.
- [x] Unaffected controls unchanged.
- [x] Negative control executed and detected.
- [x] Restart, out-of-order and newer-version runs safe.
- [x] Idempotent repeat, fresh rerun, no duplicate effects, mocked outbound, actual lab adapter,
      unambiguous authority.

## Evidence

- [x] Trial artifact (oracle input with every lab state) in CAS; offline re-verification.
- [x] Effect diff, state digests, environment fingerprint on the trial and the manifest.
- [x] ValidatedPlan manifest schema under `schemas/plan/`.

## Surfaces

- [x] OpenAPI regenerated (manifest route, statuses, job kind).
- [x] CLI `manifest`; `verify-current-state` exit codes.
- [x] Web and TypeScript SDK status vocabulary.
- [ ] MCP / Python SDK manifest tools (later work package).
