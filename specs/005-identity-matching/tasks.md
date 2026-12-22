# Tasks — Identity and matching

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-11 — verified
- [x] SF-FR-12 — verified
- [x] SF-NFR-02 — verified
- [ ] SF-NFR-07 — implemented (Exact-key coverage meets the target. Fuzzy top-1 precision is 0.947 (95% CI 0.928-0.962) at the default threshold 0.90: MEASURED_MISSED. A sensitivity run at threshold 0.95 gives 0.952 (CI lower bound 0.934), but the default is unchanged. Labels are synthetic, not reviewed candidates.)
- [x] SF-T-11 — verified
- [x] SF-T-12 — verified

## Engine semantics

- [x] Crosswalk revisions validate the `<entityType>:` prefix and reject overlapping validity
- [x] Crosswalk schema defines the entry (prefix pattern, statuses the service accepts)
- [x] Fuzzy scoring covers the whole block before the candidate cap; block-size limit
- [x] Fuzzy without blocking keys fails closed (no global all-pairs block)
- [x] Unknown fuzzy policy fields are refused; policy ranges validated
- [x] Property test: a record joins at most one entity, independent of input order
