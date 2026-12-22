# Recovery suites

| Test | Proves | Requirements |
|---|---|---|
| `TestWorkerLossMidJobRetriesWithoutDuplicates` | a worker process freezes right after the ledger accepted an ingest job's records (no heartbeat, no checkpoint, no final write); a second worker process on the same store reaps the job after the lease expired, retries it (attempt 2) and finishes it; the ledger holds every record exactly once and a further ingest accepts nothing new | SF-T-33, SF-FR-38, SF-NFR-17 |
| `TestGracefulDrainFinishesInFlightAndTakesNoNewJobs` | on the shutdown signal the in-flight job is not cancelled and finishes with its result written, the worker does not return before it, and jobs queued after the signal stay queued with no lease held | §17.4 graceful drain |
| `TestGracefulDrainSignalDuringPollDispatchesNothing` | a signal that arrives between reading the queue and dispatching it stops the dispatch: none of the polled jobs is claimed | §17.4 graceful drain |
| `TestPGUpgradeFromPreviousSchemaKeepsDeploymentData` | scenario S1 on PostgreSQL, the database taken back to schema version 1 with the shipped down migrations, then opened by a new deployment (start-up migration to the current schema): finding and plan unchanged, the stored bundle replays and verifies, the audit trail verifies and continues, and a reconciliation over the upgraded ledger has the same digest and summary (needs `SF_TEST_PG_DSN`) | §17.4 migration rehearsal, SF-FR-38 |

The schema-level rehearsal (typed views, constraints, down/up) is
`internal/storage/pg_schema_test.go::TestPGMigrationRehearsal`.
