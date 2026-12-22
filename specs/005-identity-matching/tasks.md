# Tasks — Identity and matching

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-11 — verified
- [x] SF-FR-12 — verified (Unresolved identity blocks absence conclusions per (entity type, source), which is conservative (ADR-0003).)
- [x] SF-NFR-02 — verified
- [x] SF-NFR-07 — verified (Exact-key coverage meets the target. Fuzzy top-1 precision is 1.0000 on the locked holdout (95% CI 0.9854-1.0000) and on all 10 cases (CI 0.9943-1.0000) with legal-form-aware name matching (target >= 0.95). Labels are synthetic generator ground truth, not reviewed real candidates; fee-deducted payments (39 of 705 true pairs) are not proposed by design.)
- [x] SF-T-11 — verified
- [x] SF-T-12 — verified

## Engine semantics

- [x] Crosswalk revisions validate the `<entityType>:` prefix and reject overlapping validity
- [x] Crosswalk schema defines the entry (prefix pattern, statuses the service accepts)
- [x] Fuzzy scoring covers the whole block before the candidate cap; block-size limit
- [x] Fuzzy without blocking keys fails closed (no global all-pairs block)
- [x] Unknown fuzzy policy fields are refused; policy ranges validated
- [x] Property test: a record joins at most one entity, independent of input order
- [x] Legal form read as a separate canonical name attribute; mismatching forms penalised, missing form unknown (D-005-4)

## Unseen-holdout defects

- [x] `confusable_key` / `canonically_equivalent_key` conflicts for look-alike keys with a non-ASCII part; both identities ambiguous in the pipeline
- [x] Approved key normalisation `nfc` (engine, rule validation, rule schema, rules guide)
