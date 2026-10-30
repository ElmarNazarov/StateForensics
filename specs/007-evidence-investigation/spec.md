# 007 Evidence graph, timeline and hypotheses

Status: see `docs/specifications/traceability.yaml`.

## Scope

Typed evidence graph separating causation from ordering, partial-order timeline, evidence-classed hypotheses.

## Requirements

- **SF-FR-19** — Evidence graph  
  Acceptance: typed nodes/edges, explicit identity/sequence/trace links, missing/ambiguous edges
- **SF-FR-20** — Forensic timeline  
  Acceptance: partial order and conflict/unreliable clocks; source links and coverage
- **SF-FR-21** — Hypotheses  
  Acceptance: rank rule/evidence based plus optional AI suggestions with support/conflict and confidence category
- **SF-FR-22** — Causal verification  
  Acceptance: distinguish observed correlation, mechanism supported, experimental support, unknown; interventions lab only
- **SF-NFR-08** — Known fault class cause support ≥70% on eligible labelled holdout with sufficient evidence; no unsupported universal causal certainty
- **SF-T-18** — explicit causation/identity/precedes separated; missing edge not fabricated; graph cycle conflict (FR19/20)
- **SF-T-19** — skewed clocks never infer causation based solely time (FR20/21)
- **SF-T-20** — insufficient evidence returns unknown/hypothesis with supporting/missing refs (FR21/22)
- **SF-T-21** — controlled synthetic intervention supports declared mechanism with experiment, no historical claim (FR22)

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).
