# Tasks — Canonical events and semantic normalisation

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-08 — verified
- [x] SF-FR-13 — verified
- [x] SF-T-08 — verified
- [x] SF-T-13 — verified

## Engine semantics work package

- [x] List and set field types with element types (schema, Go validation, canonical normaliser)
- [x] Order-insensitive set equality, ordered list equality, `in` as subset, `contains`
- [x] Conversion validity windows evaluated at the cutoff; ambiguous rates are unknown
- [x] `tolerance.scale` rounding before comparison
- [x] Property tests: unit conversion (no rate without validity, exactness), set normalisation,
      value equality vs canonical key
