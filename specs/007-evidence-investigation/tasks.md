# Tasks — Evidence graph, timeline and hypotheses

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-19 — verified
- [x] SF-FR-20 — verified
- [x] SF-FR-21 — verified
- [x] SF-FR-22 — verified (mapped to 014-lab-experiments)
- [x] SF-NFR-08 — verified (Cause target measured on the generated holdout (same generator templates, other seeds). Unseen-failure holdout (30 hand-authored cases in 10 families the generator does not produce, locked before the first run, written in-project, not externally): blind run false definitive 8/49 (16.3 %; 5/44 on the knowable subset), CONFIRMED precision 0.615, recall 0.533; cause 3/5 abstained, 0 unsupported. After fixing the defects it found: 0/38 false definitive on the knowable subset (3/43 overall, all on the not-knowable U-11); that re-run is not blind.)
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
