# Tasks — Recovery planning and lab rehearsal

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-25 — verified
- [x] SF-FR-26 — verified
- [x] SF-FR-27 — verified
- [x] SF-FR-28 — verified
- [x] SF-FR-29 — verified
- [x] SF-FR-30 — verified
- [x] SF-FR-32 — verified
- [x] SF-NFR-13 — verified (SQL READ ONLY runs against live PostgreSQL and MySQL (CI job sql-live) and the Compose lab network is probed at runtime (CI job lab-isolation). The Helm NetworkPolicy is checked as rendered only, not enforced on a live cluster.)
- [x] SF-T-24 — verified
- [x] SF-T-25 — verified
- [x] SF-T-26 — verified
- [x] SF-T-27 — verified
- [x] SF-T-28 — verified
- [x] SF-T-30 — verified

## Recovery-lab extension (2026-12-20)

- [x] Registry fields (preconditions, authority, resource, rollback) and `validate_catalog`;
      `max_entities` and preconditions enforced (`synthesis.rs`).
- [x] Multi-kind sets and alternative orders within the §8.5 bounds; rejected constraints
      listed (`synthesis.rs`, `properties.rs`).
- [x] `manual_correction` proposal-only (`synthesis.rs::manual_correction_never_executable`,
      `contract_test.go::TestManualAndDirectNeverExecute`).
- [x] Baseline read back from the lab; unaffected controls; non-vacuous negative control;
      restart / out-of-order / newer-version runs (`lab_oracle.rs`, `auth_test.go`,
      `lab_evidence_test.go`).
- [x] Tokenized lab payload with canary and outcome checks; per-trial HMAC
      (`labdata_test.go`, `auth_test.go::TestFixtureAuthenticationAndScoping`).
- [x] Approved-action SDK; every action class implemented in two profiles with positive and
      negative contract cases (`contract_test.go`).
- [x] Trial evidence artifact, offline re-verification, ValidatedPlan manifest
      (`lab_evidence_test.go::TestRehearsalEvidenceTokenizedControlsAndManifest`).
- [x] verify-current-state statuses, reason, target before/after and unaffected re-check
      (`recovery_test.go`, `lab_evidence_test.go::TestVerifyCurrentStatePartialOnUnaffectedRegression`).
- [ ] Catalog validation at rule-set creation (today at plan time only).
- [x] Manifest in the Python / TypeScript SDKs and in MCP `get_recovery_evidence`
      (`sdk/python/tests/test_client.py::test_experiments_and_manifest`,
      `internal/mcpserver/mcpserver_test.go::TestEvidenceToolsIncludeExperimentsAndManifest`).
- [x] Runtime lab network isolation check for Compose (`just lab-isolation-check`).
- [ ] Helm deployment of the second lab profile (Compose only today).
