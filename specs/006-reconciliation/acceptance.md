# Acceptance — Invariants, completeness and findings

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

- SF-NFR-06: **implemented** — Zero false definitive verdicts is met on the generated suite only: labelled suite v2 (partial_feed labelled SOURCE_GAP per section 8.3, D-006-17), 104 cases, 104/104 exact, 0 false CONFIRMED, 0 false LAB_VERIFIED (sfbench-labelled-v2-all-20261224T181453Z; suite v1 with the same engine 97/104 exact, 0 false CONFIRMED, sfbench-all-20261224T181505Z). It is not met on the curated hand-authored unseen holdouts: v1 blind 8/49 false definitive, latest post-fix run 3/32, all on case U-11, labelled not knowable from its inputs (0/29 on the knowable subset; sfbench-unseen-post-fix-20261224T125227Z); v2 blind 8/68, post-fix 1/61 on case V-06, labelled not knowable (0/59 knowable; sfbench-unseen-v2-post-fix-20261224T125256Z). Post-fix runs are not blind. The specification does not exclude not-knowable cases, so verified needs U-11 and V-06 resolved or an owner decision that puts them out of scope.
- SF-FR-18: **implemented** — Late events revise versioned findings, checkpoints and retries are bounded, and declared offsets order changes before time. Not incremental per entity: each reconciliation is a job that re-evaluates the source ledgers up to its cutoff, and ingest does not recompute only the affected entities (specification section 8.3, streaming incremental keyed projection). The deviation is recorded in docs/guides/known-limits.md.
