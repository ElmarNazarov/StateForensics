# 005 Identity and matching

Status: see `docs/specifications/traceability.yaml`.

## Scope

Composite logical keys, versioned crosswalk, bounded fuzzy candidates that never merge silently.

## Requirements

- **SF-FR-11** — Identity model  
  Acceptance: stable logical entity type and composite key, source identity/crosswalk, approved mappings
- **SF-FR-12** — Match engine  
  Acceptance: deterministic exact first, candidate blocking/fuzzy scores, ambiguity queue, no unsafe merge
- **SF-NFR-02** — Bounded fuzzy candidates max 50 per record default, configurable cap, ambiguous/limit reported; no quadratic full cross join
- **SF-NFR-07** — Exact match ground-truth positive coverage ≥95% on declared deterministic keys; fuzzy precision target ≥95% on locked reviewed candidates, report uncertainty not full data
- **SF-T-11** — composite key identity and reviewed crosswalk multi-version (FR11)
- **SF-T-12** — fuzzy collision/duplicate and many-to-one ambiguity never silent merge (FR12)

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).
