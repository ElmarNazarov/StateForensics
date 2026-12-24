---
status: implemented
---
# 006 Invariants, completeness and findings

Status: see `specs/revision-manifest.json`.

## Scope

Authority registry, invariant DSL, watermarks and windows, nine finding categories, versioned finding lifecycle.

## Requirements

- **SF-FR-14** — Authority registry  
  Acceptance: fields/lifecycle/time-specific source authority, scope/version and conflict policy
- **SF-FR-15** — Invariant DSL  
  Acceptance: typed predicates compare objects/sums/states/relations and temporal windows, approved definitions
- **SF-FR-16** — Completeness/watermark  
  Acceptance: lag/window/cursor/known universe, pending vs mismatch vs unknown gap, no global total order
- **SF-FR-17** — Batch reconciliation  
  Acceptance: deterministic matching and diffs, full/aggregate counts, same input+rules same result
- **SF-FR-18** — Streaming reconciliation  
  Acceptance: incremental per entity, bounded checkpoint/retry, late events revise versioned finding
- **SF-FR-23** — Finding lifecycle/dedup  
  Acceptance: stable logical signature rules/authority version, preserve occurrences and affected entity set
- **SF-FR-24** — Impact scope  
  Acceptance: affected entities/count/scopes and uncertainty intervals/unknowns, no fabricated complete scope
- **SF-NFR-05** — Same snapshot+mapping+rules+ordered input→same match/finding/plan digest; nondeterministic evidence separated
- **SF-NFR-06** — Zero false definitive matches on curated ambiguous/negative suite; zero false recovery VERIFIED where control fails
- **SF-T-14** — authority changes by posted lifecycle, approved typed invariant (FR14/15)
- **SF-T-15** — late event inside allowed window pending then matched; missing feed source gap (FR16)
- **SF-T-16** — same immutable batch/rule rerun same result digest (FR17)
- **SF-T-17** — stream late/out-of-order events recompute finding revision, preserve history (FR18)
- **SF-T-22** — dedup finding occurrence but distinct rule and logical entity preserved (FR23/24)
- **SF-T-23** — impacted count partial with incompleteness explanation, unrelated entities untouched (FR24)

## Semantics fixed by this feature

- **Authority (SF-FR-14).** At most one approved authority may apply per entity type, field
  and instant. `validate_rules` refuses overlapping windows unless they are a lifecycle
  hand-over (same source and lifecycle field, disjoint states) and warns for lifecycle gates
  on different records; at evaluation more than one applicable authority is
  `UNKNOWN_RULE` ("ambiguous authority"), never the first match.
- **Rule documents (SF-FR-15).** Every rule-set object is closed (unknown fields refused);
  `tolerance` (`abs`, `scale`) and `negativeControl` have defined semantics; a negative
  control must evaluate to `CONFIRMED_MISMATCH`.
- **Finding identity (SF-FR-23).** The signature covers entity, rule id and version, result
  class, window, required sources and the authority (source and version). Finding ids are
  keyed by the chain scope (rule set name; `<name>@<cutoff>` for historical runs).
- **Immutability (SF-FR-18).** What a reconciliation reported is stored per run
  (`finding_occurrence`) and never rewritten; later runs add revisions or occurrences.
- **Pinned cases.** A reconciliation records the ledger sequence bound and event-stream
  digest, crosswalk revision, rule version, completeness and snapshot-absence artifact;
  investigation, planning and export re-evaluate exactly those inputs, or are
  `INCONCLUSIVE` when they cannot be reproduced.
- **Determinism (SF-NFR-05).** `result_digest` covers evaluated results only (independent of
  finding history); lineage is separate. Engine output is byte-identical across processes
  and rayon thread counts.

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
