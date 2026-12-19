# Tasks — Identity and matching

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-11 — verified
- [x] SF-FR-12 — verified
- [x] SF-NFR-02 — verified
- [x] SF-NFR-07 — verified (Exact-key coverage measured on synthetic cases; fuzzy precision not separately measured.)
- [x] SF-T-11 — verified
- [x] SF-T-12 — verified

## Engine semantics work package

- [x] Crosswalk revisions validate the `<entityType>:` prefix and reject overlapping validity
- [x] Crosswalk schema defines the entry (prefix pattern, statuses the service accepts)
- [x] Fuzzy scoring covers the whole block before the candidate cap; block-size limit
- [x] Fuzzy without blocking keys fails closed (no global all-pairs block)
- [x] Unknown fuzzy policy fields are refused; policy ranges validated
- [x] Property test: a record joins at most one entity, independent of input order
