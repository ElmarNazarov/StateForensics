# Tasks — Read-only sources and ingestion ledger

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-02 — verified
- [x] SF-FR-03 — verified
- [x] SF-FR-04 — verified (proposed; profile kept on validation, MySQL privilege check, snapshot dedup)
- [x] SF-FR-05 — verified
- [x] SF-FR-06 — verified
- [x] SF-FR-07 — verified
- [x] SF-FR-09 — verified
- [x] SF-FR-10 — verified
- [x] SF-NFR-09 — verified
- [x] SF-NFR-10 — verified
- [x] SF-T-02 — verified
- [x] SF-T-03 — verified
- [x] SF-T-04 — verified (proposed; live PostgreSQL and MySQL tests via `just go-test-sql`)
- [x] SF-T-05 — verified
- [x] SF-T-06 — verified
- [x] SF-T-07 — verified
- [x] SF-T-09 — verified
- [x] SF-T-10 — verified

## sources-breadth (decisions in decisions.md)

- [x] Deterministic entity type per table, sheet, topic or entity set; ValidateSpec requires a declaration (D-01)
- [x] Source lifecycle transition table with VALIDATING, QUARANTINED and STOPPING; audited (D-02)
- [x] SQL snapshot dedup with a membership manifest (D-03)
- [x] Schema version history, compatibility rules and four-eyes revisions (D-04)
- [x] Restricted quarantine raw buffer and reprocessing (D-05)
- [x] Four-eyes source approval (D-06)
- [x] Configurable reconciliation event budget (D-07)
- [x] Declared CSV encodings and uniform row limits (D-08)
- [x] MySQL privilege check, consistent snapshot, source profile, live SQL tests (D-09)
- [ ] Campaign lifecycle (not in this work package)
