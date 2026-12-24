# Tasks — Read-only sources and ingestion ledger

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-02 — verified
- [x] SF-FR-03 — verified
- [x] SF-FR-04 — verified (READ ONLY snapshot transactions run against live PostgreSQL 17 and MySQL 8 containers in the CI job sql-live (just go-test-sql-live), not in just test.)
- [x] SF-FR-05 — verified
- [x] SF-FR-06 — verified (Debezium PostgreSQL change events are read live (PostgreSQL 17, Debezium 3.3 on Kafka Connect, Redpanda) by TestDebeziumLiveChangeEvents in the CI job stream-live, which passed on main in the last four ci runs (2026-12-24) and is a required check of main since then. The Debezium MySQL envelope is tested with fixtures only.)
- [x] SF-FR-07 — verified (Kafka reads run against a single-node Redpanda broker in the CI job team-profile (TestKafkaLiveReadOnlyResume). RabbitMQ mirror-queue reads run against RabbitMQ 4.0 in the CI job stream-live (TestRabbitLiveMirrorReadOnly), which passed on main in the last four ci runs (2026-12-24) and is a required check of main since then.)
- [x] SF-FR-09 — verified
- [x] SF-FR-10 — verified
- [x] SF-NFR-09 — verified
- [x] SF-NFR-10 — verified
- [x] SF-T-02 — verified
- [x] SF-T-03 — verified
- [x] SF-T-04 — verified (Live SQL tests run in the CI job sql-live (just go-test-sql-live), not in just test.)
- [x] SF-T-05 — verified
- [x] SF-T-06 — verified
- [x] SF-T-07 — verified
- [x] SF-T-09 — verified
- [x] SF-T-10 — verified

## Source lifecycle and ingestion breadth (decisions in decisions.md)

- [x] Deterministic entity type per table, sheet, topic or entity set; ValidateSpec requires a declaration (D-01)
- [x] Source lifecycle transition table with VALIDATING, QUARANTINED and STOPPING; audited (D-02)
- [x] SQL snapshot dedup with a membership manifest (D-03)
- [x] Schema version history, compatibility rules and four-eyes revisions (D-04)
- [x] Restricted quarantine raw buffer and reprocessing (D-05)
- [x] Reprocessing selected quarantine record ids leaves the other open records of the source untouched (D-05; `internal/service/quarantine_guard_test.go::TestGuardReprocessOnlySelectedRecords`)
- [x] Four-eyes source approval (D-06)
- [x] Configurable reconciliation event budget (D-07)
- [x] Declared CSV encodings and uniform row limits (D-08)
- [x] MySQL privilege check, consistent snapshot, source profile, live SQL tests (D-09)
- [x] Snapshot comparability by min(cutoff, snapshot time) (D-10)
- [x] Live SQL tests in CI (D-11)
- [x] Per-project ingest quotas: refusal with a quota gap, page-boundary backpressure, webhook refusal releasing replay keys, usage in the limits view, metrics and alerts (D-19)

- [x] File source paths confined on Windows (D-17)
- [ ] Campaign lifecycle (out of scope for this feature folder)
