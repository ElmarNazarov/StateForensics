# Test plan — Controlled cause-injection lab experiments

| Requirement | Kind | Tests |
|---|---|---|
| SF-FR-22 | positive | `crates/plan/tests/experiment.rs::reproduced_with_clean_control`<br>`internal/service/lab_evidence_test.go::TestCauseInjectionExperimentEndToEnd` |
| SF-FR-22 | negative | `crates/plan/tests/experiment.rs::not_reproduced_without_every_condition`<br>`internal/service/experiments_test.go::TestExperimentsForReportsCauseInjectionBoundToSignature` |
| SF-FR-22 | denial | `internal/service/lab_evidence_test.go::TestCauseInjectionExperimentEndToEnd` (no approval, self-approval, fault not testing the hypothesis, hypothesis not raised, outsider) |
| SF-T-21 | positive | `internal/service/lab_evidence_test.go::TestCauseInjectionExperimentEndToEnd`<br>`internal/lab/auth_test.go::TestRunnerExperiment`<br>`internal/lab/contract_test.go::TestFaultsInjectDocumentedEffects` |
| SF-T-21 | negative | `internal/service/lab_evidence_test.go::TestCauseInjectionExperimentEndToEnd` (shipping-demo@1 on an ERP case: completes, `reproduced: false`)<br>`internal/service/experiments_test.go::TestExperimentsUseRealCheckNamesAndTestedHypothesis` (recovery trials stay `reproduced: false`) |
| SF-T-21 | missing information | `crates/plan/tests/experiment.rs::not_reproduced_without_every_condition` (no fault acknowledgement, inconsistent pre-fault state, different start states) |
| SF-FR-22 | surfaces | `sdk/typescript/test/client.test.ts` (experiments and plan manifest)<br>`sdk/python/tests/test_client.py::test_experiments_and_manifest`<br>`internal/mcpserver/mcpserver_test.go::TestEvidenceToolsIncludeExperimentsAndManifest` |

Test-first note: these tests were written together with the implementation;
they were not observed failing against the base commit first.
