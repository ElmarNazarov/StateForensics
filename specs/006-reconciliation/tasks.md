# Tasks — Invariants, completeness and findings

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-14 — verified
- [x] SF-FR-15 — verified
- [x] SF-FR-16 — verified (Knowledge-time model of ADR-0004 (specs/013): completeness, watermarks and gaps are evaluated as of known_at. Unresolved identity still blocks absence per (entity type, source), which is conservative.)
- [x] SF-FR-17 — verified
- [x] SF-FR-18 — verified
- [x] SF-FR-23 — verified
- [x] SF-FR-24 — verified
- [x] SF-NFR-05 — verified
- [x] SF-NFR-06 — verified (Measured on the synthetic suite only (0 false CONFIRMED, 0 false LAB_VERIFIED); first artifact benchmarks/results/sfbench-all-20261219T112024Z.json (labelled/v1). Current suite labelled/v2 (partial_feed labelled SOURCE_GAP per spec 8.3, owner decision 2026-12-24, D-006-17), benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.json - 104/104 exact, 0 false CONFIRMED, 0 false LAB_VERIFIED.)
- [x] D-006-17 — labelled benchmark suite v2 with its own lock; v1 and `benchmarks/holdout.lock` unchanged and runnable (`just bench-v1`).
- [x] SF-T-14 — verified
- [x] SF-T-15 — verified
- [x] SF-T-16 — verified
- [x] SF-T-17 — verified
- [x] SF-T-22 — verified
- [x] SF-T-23 — verified

## Engine semantics

- [x] Ambiguous authorities: overlap check in `validate_rules`, `UNKNOWN_RULE` at evaluation
- [x] Finding signature includes the authority source and version
- [x] Revision chains scoped per rule set; historical cutoffs get their own scope
- [x] Per-reconciliation occurrences, immutable; revision records keep their first report
- [x] Result digest independent of history; lineage and previous digests recorded
- [x] Reconciliation records pinned inputs; `loadCase` evaluates them or is `INCONCLUSIVE`
- [x] Finding filters: status, category, cutoff, source, rule, reconciliation
- [x] Closed rule documents; `tolerance.scale` and `negativeControl` semantics
- [x] Cross-process, thread-count and delivery-order determinism tests; plan digest rerun
- [x] Out-of-order events across batches, occurrence dedup and distinct findings tests

## Unseen-holdout defects

- [x] Quarantined record identity from `normalize`; stored on quarantine records; open ones passed to the pipeline
- [x] Entity with a quarantined record at or before the cutoff: `SOURCE_GAP` for rules reading that source, never `MATCHED`
- [x] Quarantined identities pinned on the reconciliation and used by cases and lab re-checks
- [x] Approved conversions applied to either operand (never inverted); tolerance in a lost unit is `UNKNOWN_RULE`
- [x] Regression test: declared offset order wins over event time

## Canonical bundle container (2026-12-24)

- [x] SF-FR-17 / SF-T-16: bundle verification refuses any container that is not exactly what
      the exporter writes. That covers local headers that differ from the central directory,
      gaps, comments, extra fields, attributes and set deflate padding bits. As a result,
      every single-byte change of a bundle is refused
      (`crates/artifact/src/bundle.rs::every_byte_of_the_container_is_verified`).

## Review and second-holdout defects

- [x] Completeness and window decided before a false precondition, a holding statement or an expected difference
- [x] `transition` on sampled or time-ordered history is `UNKNOWN_RULE`; projection records `order_basis: "sampled"`
- [x] `in` without `set` and `transition` without `allowed` refused; decimal overflow is per-entity `UNKNOWN_RULE`
- [x] Impact complete only when no entity of the rule is `UNKNOWN_RULE` or `INFRA_ERROR`; `explain` without sibling findings reports incomplete impact
- [x] Overlapping clock-uncertainty changes leave the field unknown (`SOURCE_GAP`)
- [x] File and snapshot rows ordered by event time
- [x] Offset gaps scoped to entities whose last change precedes them (`offset_gaps`, `beyond_gaps`)
