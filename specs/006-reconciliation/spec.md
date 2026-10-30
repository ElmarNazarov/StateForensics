# 006 Invariants, completeness and findings

Status: see `docs/specifications/traceability.yaml`.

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

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).
