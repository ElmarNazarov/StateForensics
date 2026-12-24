---
status: verified
---
# 008 Recovery planning and lab rehearsal

Status: see `specs/revision-manifest.json`.

## Scope

Allowlisted typed actions, plan synthesis, reference model, isolated lab fixture, post-action oracle, read-only verification.

## Requirements

- **SF-FR-25** — Recovery action registry  
  Acceptance: typed allowlisted repeat/reprocess/backfill/compensate/rebuild/manual with constraints, side effects & preconditions
- **SF-FR-26** — Plan synthesis  
  Acceptance: alternative order and action sets respecting authority, idempotency, dependency and approved limits
- **SF-FR-27** — State model simulation  
  Acceptance: deterministic toy/reference state reducer, initial state/effects, labeled simulated vs real
- **SF-FR-28** — Actual recovery rehearsal  
  Acceptance: isolated test services with synthetic snapshots, approved action adapters, mock outbound
- **SF-FR-29** — Reconciliation oracle post-action  
  Acceptance: verify target and unaffected invariants, ack ledger, duplicates and idempotent replay
- **SF-FR-30** — Recovery status  
  Acceptance: verified lab/only model/blocked/failed/inconclusive; no inferred live correction
- **SF-FR-32** — Read-only live verification  
  Acceptance: fresh approved snapshots post human repair, compare state and provenance, never call repair source
- **SF-NFR-13** — Read-only source policy, zero production mutations or unauthorized egress in threat tests
- **SF-T-24** — invalid action arbitrary SQL/live endpoint rejected, stale precondition blocked (FR25/26)
- **SF-T-25** — plan candidates with bad authority/dependencies excluded and alternatives ranked (FR26)
- **SF-T-26** — model-only simulation cannot claim actual lab verification (FR27)
- **SF-T-27** — actual fixture ERP/warehouse mismatch baseline; approved missed event retry lab; no live connector (FR28)
- **SF-T-28** — lab recovery repeated idempotently; duplicate event bad alternative fails; unaffected rules pass (FR29/30)
- **SF-T-30** — user independently changes synthetic source; fresh read-only verification confirms or unknown gap (FR32)

## Behaviour (recovery-lab extension, 2026-12-20)

Requirements touched elsewhere: SF-NFR-06 (006, no false LAB_VERIFIED where a control
fails), SF-NFR-19 (012, plan property tests), SF-FR-22 / SF-T-21 (cause-injection
experiments, see `specs/014-lab-experiments/`).

- **Registry (SF-FR-25).** Each catalog action declares preconditions (`source_present`,
  `field_present`, `mismatch_class`, `authority_is`), an authority source, an effect,
  dependencies, idempotency, side effects, `max_entities` (1..1000), `resource.max_seconds`
  (1..1800), a lab profile and an optional rollback that must itself be in the catalog. The
  engine op `validate_catalog` rejects malformed catalogs (ids, status, idempotency, side
  effects, limits, unknown or cyclic dependencies) and `CreatePlan` refuses an invalid
  catalog with `INVALID_INPUT`. `manual_correction` is a human proposal only: it is listed in
  `manual_proposals`, never executed by the model or a lab (a manual-only plan is
  `NEEDS_REVIEW`).
- **Synthesis (SF-FR-26).** Candidates are dependency closures per applicable action,
  unions of two or three closures (multi-kind sets) and alternative orders of multi-action
  sets, generated within a budget of 64 and bounded by 10 candidates, 100 actions, 1,000
  entities, 30 minutes estimated lab time and 2 lab profiles (a catalog may only lower
  them). Every rejected candidate lists each violated constraint (authority, bad declared
  authority, precondition, dependency order, conflicting writes, entity limit, bounds,
  unknown idempotency). `depends_on` indices form the action graph.
- **Lab data (SF-FR-28, SF-NFR-13).** The lab receives only synthetic, class-preserving
  tokenized state: lab ids `<type>:lab-<hmac>`, tokens for restricted (pii/secret) and
  identifier-class values, no source evidence, tokenized event references. A canary check
  and an outcome-preservation check refuse the payload otherwise (fail closed, trial
  `UNKNOWN`). Runner → lab calls carry a per-trial HMAC (`SF_LAB_SECRET`); runs are scoped to
  the project and trial; the lab refuses non-lab ids and evidence.
- **Lab evidence (SF-FR-28/29).** The baseline is read back from the lab after
  provisioning and must reproduce the provisioned outcome. Up to three unaffected MATCHED
  control entities of the same rule and entity type are captured with the plan and must stay
  unchanged. The negative control must actually run (an accepted effect or a state change),
  otherwise it is "not executed" and the verdict is `UNKNOWN`. Restart, out-of-order and
  newer-upstream-version runs must converge or be refused without damage. The trial stores
  the oracle input (every lab state), effect diff, state digests and environment
  fingerprint as a CAS artifact; `ReverifyTrial` re-derives the verdict offline.
- **Action classes.** Both lab profiles (`compose-demo@1`, ERP/warehouse; `shipping-demo@1`,
  order/shipping) implement replay, regenerate projection, idempotent backfill,
  compensating event and recompute view through the approved-action SDK
  (`internal/lab/sdk`), each with positive and negative contract cases.
- **ValidatedPlan manifest (§7).** `GET /recovery-plans/{plan}/manifest` returns versions,
  candidates and rejected alternatives, manual proposals, the action graph, the latest lab
  trial (environment, checks, digests, artifact), effect diff, limits, rollback, risks,
  evidence digests, the read-only validation recipe and the claims it does not make
  (`schemas/plan/validated-plan.v1.schema.json`).
- **Read-only verification (SF-FR-32).** `verify-current-state` reports
  `VERIFIED_CURRENT_STATE`, `PARTIAL` or `UNKNOWN` with a reason (`STILL_MISMATCHED`,
  `INCONCLUSIVE`, `NOT_EVALUATED`, `UNAFFECTED_REGRESSION`), each target's outcome and field
  values at plan time and now, and the re-checked unaffected invariants (case entities and
  plan controls). It never infers who changed a source. Mapping from the former values:
  `RESOLVED` → `VERIFIED_CURRENT_STATE` (or `PARTIAL`/`UNAFFECTED_REGRESSION`);
  `STILL_MISMATCHED` → `UNKNOWN` or `PARTIAL` with reason `STILL_MISMATCHED`;
  `INCONCLUSIVE` → `UNKNOWN` or `PARTIAL` with reason `INCONCLUSIVE`; `UNKNOWN` → `UNKNOWN`
  with reason `NOT_EVALUATED`. CLI exit codes: 0 verified, 3 still mismatched, 4 otherwise.

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (CONTRIBUTING.md hard rules).

## Readiness

Feature readiness before coding (SD-03); `just spec-check` verifies every ticked item.

- [x] Specify — this file lists the requirement IDs, scope and non-goals
- [x] Clarify — blocking questions are resolved in `decisions.md` (or none were raised)
- [x] Plan — `plan.md`
- [x] Checklist — review checklist (`checklists.md` where present, otherwise this list)
- [x] Tasks — `tasks.md`
- [x] Test plan — `test-plan.md` names the acceptance tests
- [x] Acceptance — `acceptance.md`
- [x] Analyze — `just spec-check` passes (no orphan IDs, references resolve)
