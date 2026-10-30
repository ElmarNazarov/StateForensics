# 008 Recovery planning and lab rehearsal

Status: see `docs/specifications/traceability.yaml`.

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

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).
