# Tasks — Case bundles and offline replay

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-31 — verified
- [x] SF-NFR-11 — verified (Measured on the synthetic benchmark corpus with the current engine: 127/127 exportable findings exported and certified by a fresh offline replay (replay-all-20261224T153115Z; earlier 105/105, replay-all-20261221T201706Z), target >= 95%; the demo case replays in examples/erp-demo/run.sh.)
- [x] SF-NFR-12 — verified
- [x] SF-T-29 — verified
- [x] `signer_matches_supplied_key` reports an actual match only
- [x] Finding-scoped export approvals for every case category
- [x] Identifier tokenization (project-keyed, reversible only with the project key) and detokenize
- [x] Parquet tables, read back by replay with identical digests
