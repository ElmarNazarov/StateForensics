# Plan — Controlled cause-injection lab experiments

## Where it lives

- `crates/plan/src/experiment.rs` — experiment oracle; engine op `experiment`.
- `crates/plan/tests/experiment.rs`
- `internal/lab/sdk` (`FaultSpec`, `Profile.PreFault`, `Profile.Deliver`),
  `internal/lab/profiles.go` (faults of `compose-demo@1` and `shipping-demo@1`),
  `internal/lab/labsvc.go` (`reset` with `pre_fault`, `deliver`), `internal/lab/runner.go`
  (`Experiment`).
- `internal/service/experiments.go` — approval, start, job, list;
  `internal/service/investigate.go` (`experimentsFor`).
- `internal/api` routes, `cmd/cli/experiment.go`, `scripts/spec/gen_openapi.py`.

## Contracts

- `contracts/experiments-api.md`; OpenAPI `api/openapi.yaml` (generated).
- Lab HTTP: `specs/008-recovery-lab/contracts/lab-http.md`.

## Decisions

- `decisions.md` (D-014-1..5); lab data rules shared with rehearsals:
  `specs/008-recovery-lab/decisions.md`.
