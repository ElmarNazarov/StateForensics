# Tasks — Case bundles and offline replay

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-31 — verified
- [x] SF-NFR-11 — verified (fresh-replay rate measured: 105/105 certified on the 104-case benchmark corpus, `benchmarks/results/replay-all-20261221T201706Z.json`)
- [x] SF-NFR-12 — verified
- [x] SF-T-29 — verified
- [x] `signer_matches_supplied_key` reports an actual match only
- [x] Finding-scoped export approvals for every case category
- [x] Identifier tokenization (project-keyed, reversible only with the project key) and detokenize
- [x] Parquet tables, read back by replay with identical digests
