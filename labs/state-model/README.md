# Reference state model

- **Code:** `crates/plan/src/model.rs` (simulation), `crates/plan/src/verify.rs` (verdict oracle),
  `crates/plan/src/catalog.rs` (typed action catalog), `crates/plan/src/synth.rs` (plan synthesis)
- **Called by:** the `sf-engine` binary (`crates/engine`) when a plan is created
  (`internal/service/recovery.go`)

The model is a deterministic reducer over the case's entity views. When a recovery plan is
created, the selected candidate is applied to a copy of the before-state using the effects
the approved catalog declares for each action (`ModelEffect`), and the after-state, the
idempotency ledger and the modeled outbound effects are stored with the plan.

A model is an approximation of the real system, so the best verdict it can give is
`MODEL_ONLY`, never `LAB_VERIFIED`. `LAB_VERIFIED` needs a rehearsal in a fixture profile
([compose-demo](../compose-demo/README.md), [shipping-demo](../shipping-demo/README.md)) or the
[plugin lab](../plugin-lab/README.md) that passes every guard: baseline reproduced,
unaffected controls unchanged, idempotent re-run, restart and reorder cases, and a negative
control that fails.

The model has no network, no clock and no I/O: same input, same digest (SF-NFR-05).

## Tests

- `crates/plan/tests/plan.rs::model_simulation_verdicts`
- `crates/plan/tests/plan.rs::lab_verdict_requires_every_guard`
- `crates/plan/tests/plan.rs::ambiguous_authority_needs_review`
- `crates/plan/tests/lab_oracle.rs::negative_control_cannot_pass_vacuously`
- `crates/plan/tests/lab_oracle.rs::unaffected_controls_must_be_unchanged`
- `crates/plan/tests/properties.rs` (property tests)
