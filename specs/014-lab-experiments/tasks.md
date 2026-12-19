# Tasks — Controlled cause-injection lab experiments

Checked = implemented and covered by the tests in the test plan (statuses in
`docs/specifications/traceability.yaml` are set by the registry owner).

- [x] Experiment oracle with control run and fixture-scoped note (`experiment.rs`).
- [x] Typed lab faults in both profiles; pre-fault provisioning and delivery routes
      (`contract_test.go::TestFaultsInjectDocumentedEffects`, `auth_test.go::TestRunnerExperiment`).
- [x] Approval kind `lab_experiment`, bound to finding signature, hypothesis, fault and profile.
- [x] Service job `experiment`, experiment records with evidence artifact.
- [x] `experimentsFor` reports completed experiments of the current signature
      (`experiments_test.go::TestExperimentsForReportsCauseInjectionBoundToSignature`).
- [x] End-to-end: EXPERIMENT_SUPPORTED reachable; non-reproducing fixture supports nothing
      (`lab_evidence_test.go::TestCauseInjectionExperimentEndToEnd`).
- [x] REST routes, OpenAPI, CLI.
- [ ] MCP tool and SDK methods (later work package).
- [ ] sfbench case for cause-injection experiments.
