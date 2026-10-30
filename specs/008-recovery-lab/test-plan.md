# Test plan — Recovery planning and lab rehearsal

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-25 | `crates/plan/tests/plan.rs::invalid_actions_rejected`<br>`crates/plan/tests/plan.rs::synthesis_ranks_and_rejects` |
| SF-FR-26 | `crates/plan/tests/plan.rs::invalid_actions_rejected`<br>`crates/plan/tests/plan.rs::synthesis_ranks_and_rejects` |
| SF-FR-27 | `crates/plan/tests/plan.rs::model_simulation_verdicts` |
| SF-FR-28 | `examples/erp-demo/run.sh`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
| SF-FR-29 | `crates/plan/tests/plan.rs::lab_verdict_requires_every_guard`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
| SF-FR-30 | `crates/plan/tests/plan.rs::lab_verdict_requires_every_guard`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
| SF-FR-32 | `examples/erp-demo/run.sh`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
| SF-NFR-13 | `internal/mcpserver/mcpserver_test.go::TestToolSurfaceIsExactAndHasNoDangerousTools` |
| SF-T-24 | `crates/plan/tests/plan.rs::invalid_actions_rejected` |
| SF-T-25 | `crates/plan/tests/plan.rs::synthesis_ranks_and_rejects` |
| SF-T-26 | `crates/plan/tests/plan.rs::model_simulation_verdicts` |
| SF-T-27 | `internal/service/s1_test.go::TestS1EndToEnd`<br>`examples/erp-demo/run.sh` |
| SF-T-28 | `crates/plan/tests/plan.rs::lab_verdict_requires_every_guard`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
| SF-T-30 | `examples/erp-demo/run.sh`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
