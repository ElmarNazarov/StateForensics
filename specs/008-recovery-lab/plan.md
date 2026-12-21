# Plan — Recovery planning and lab rehearsal

## Where it lives

- `crates/plan/src/{catalog,synth,model,verify}.rs` — registry validation, bounded synthesis,
  reference model, lab oracle; `crates/engine` ops `plan`, `simulate`, `verify`,
  `validate_catalog`.
- `crates/plan/tests/{plan,synthesis,lab_oracle,properties}.rs`
- `internal/lab/sdk` — approved-action SDK; `internal/lab/profiles.go` — `compose-demo@1`,
  `shipping-demo@1`; `internal/lab/labsvc.go` — fixture service; `internal/lab/runner.go` —
  runner; `cmd/labsvc` — lab deployment.
- `internal/service/recovery.go` — plans, rehearsal, manifest, verify-current-state;
  `internal/service/labdata.go` — tokenization, controls, outcome checks.
- `examples/erp-demo/run.sh`, `internal/mcpserver/mcpserver_test.go`,
  `internal/service/{s1,recovery,lab_evidence,labdata}_test.go`

## Contracts

- JSON Schemas in `schemas/` (`schemas/plan/recovery-plan.v1.schema.json`,
  `schemas/plan/validated-plan.v1.schema.json`), REST contract in `api/openapi.yaml`, engine
  JSON protocol in `crates/engine`.
- Lab HTTP contract: `contracts/lab-http.md`; SDK contract: `contracts/lab-sdk.md`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Lab data, authentication, guards, statuses and bounds: `decisions.md`.

## Sequence of a rehearsal

1. Stale-precondition guard (case rebuilt, hash compared).
2. Tokenize case and control views, actions and negative control; canary and outcome checks.
3. Acquire one of `MaxLabs` slots, bound by `LabTimeout`.
4. Runner: main (reset, read baseline, apply, read, repeat, read), fresh, negative, restart,
   reorder, conflict runs.
5. Engine `verify` on lab ids; trial with checks, effect diff, digests, environment and the
   CAS evidence artifact.
