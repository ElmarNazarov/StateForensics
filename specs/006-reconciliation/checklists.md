# Checklists — Invariants, completeness and findings

## Rules and authority

- [x] At most one approved authority applies per field and instant, or the result is unknown.
- [x] Every accepted rule field has semantics; unknown fields are refused.
- [x] A negative control proves the invariant can fail.

## Findings

- [x] Signature covers rule version and authority version (SF-FR-23).
- [x] Earlier reports are immutable; revisions chain only within one scope.
- [x] Superseded revisions are retained and queryable (SF-T-17).
- [x] Same evidence adds no occurrence; distinct rules and entities stay distinct (SF-T-22).
- [x] Filters: status, category, cutoff, source, rule, reconciliation.

## Determinism

- [x] Same inputs give the same result digest across reruns, services, processes and rayon
      thread counts (SF-NFR-05, SF-T-16).
- [x] Salted evidence digests, job ids and observed times stay out of finding ids, signatures
      and result digests.
- [x] Cases evaluate pinned inputs or are `INCONCLUSIVE`.
