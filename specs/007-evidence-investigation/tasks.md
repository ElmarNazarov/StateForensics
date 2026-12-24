# Tasks — Evidence graph, timeline and hypotheses

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-19 — verified
- [x] SF-FR-20 — verified
- [x] SF-FR-21 — verified
- [x] SF-FR-22 — verified (mapped to 014-lab-experiments)
- [x] SF-NFR-08 — verified (The cause target is met on generator-family faults only: cause 20/20 where the evidence supports one, on the generated cases including the locked generated holdout (same templates, other seeds; labelled suite v2, sfbench-labelled-v2-all-20261224T181453Z). The hand-authored unseen holdouts (written in-project, locked before their first run) check abstention, not supported causes: v1 (30 cases) abstained on 3/5 abstain-labelled focus entities (2 had no stored finding), v2 (39 cases) on 3/3, with no unsupported cause in either. Their verdict results are under SF-NFR-06 (v1 blind 8/49 false definitive, v2 blind 8/68).)
- [x] SF-T-18 — verified
- [x] SF-T-19 — verified
- [x] SF-T-20 — verified
- [x] SF-T-21 — verified (mapped to 014-lab-experiments)

## Evidence linkage, contract and divergence

- [x] Correlation hubs, trace/span membership, producer → consumer and outbox links; correlated
      events stay in the focus; correlation alone never supports a mechanism (SF-FR-19, SF-T-18).
- [x] Evidence edge contract: direction, clock validity, crosswalk revision/validity,
      `crosswalk_invalid`, dependency hypotheses, span/queue-message/handler/record/state nodes,
      entity versions (SF-FR-19).
- [x] Conflicting refs filled; flagged edges shown as conflicts; earliest divergence point
      within the comparable window (SF-FR-21, SF-FR-22).
- [x] Timeline conflict flags, ordered marker, source links and per-source coverage (SF-FR-20, SF-T-19).
- [x] Graph-linked impact with scopes and unknown counts; never an invented total (SF-FR-24,
      SF-T-23 graph part; requirement mapped to 006).
- [x] Property tests: build determinism, cycle and clock-conflict handling, partial-order
      consistency, no causal edge from time alone (graph part of SF-NFR-19).
- [x] Evidence schema in sync with engine output, with a conformance test.
- [x] Case page: the timeline marks the divergence point (and the candidates it cannot be ordered
      against), cycle members and flagged entries; the hypotheses panel shows the divergence point
      and graph-linked impact counts, as lower bounds unless the linkage is complete (SF-FR-20,
      SF-FR-21, SF-FR-24).
- [ ] EXPERIMENT_SUPPORTED from a lab trial (SF-T-21): owned by the recovery-lab work; `explain`
      keeps accepting `Experiment` unchanged.
- [x] Second unseen-failure holdout (`benchmarks/unseen-v2/cases`, 39 cases in 11 families, locked by
      `benchmarks/unseen-v2-holdout.lock` before the first run): every fixture is valid against its
      declared source spec, and `-check` refuses ingest quarantine or gaps a case does not declare as
      its mechanic (SF-NFR-08).

## Review defects

- [x] Failure links directed; duplicate processing needs unflagged, repeated effects
- [x] Truncated graph non-definitive; experiments skip counter-hypotheses and record the fixture version
- [x] Lookup errors fail the investigation; AI rejections from every layer kept
