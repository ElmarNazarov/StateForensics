# Test plan — Team profile

| Behaviour | Tests and evidence |
|---|---|
| Pools | `internal/service/pools_test.go::TestJobPoolRecordedAtSubmit`, `::TestWorkerRunsOnlyItsPools`, `::TestLegacyJobWithoutPoolIsServedByItsKindPool` |
| Quotas | `internal/service/pools_test.go::TestProjectRunningQuota`, `::TestPoolRunningQuota`, `::TestQuotaSlotOfCrashedWorkerExpires`, `::TestProjectQueuedQuotaRefusesSubmit`, `::TestParsePoolsAndQuota` |
| Configuration | `internal/runtime/runtime_test.go::TestWorkerPoolsAndQuotaFromEnvironment` |
| Kafka read-only resume (live, `just go-test-kafka`) | `internal/sources/kafka_live_test.go::TestKafkaLiveReadOnlyResume` |
| No overlapping ingest | `internal/daemon/daemon_test.go::TestConnectorSkipsSourceWithIngestInFlight` |
| Ledger page semantics (file store and PostgreSQL, `just go-test-pg`) | `internal/storage/store_test.go::TestFileStoreContract`, `::TestPGStoreContract` |
| Concurrent startup migration (`just go-test-pg`) | `internal/storage/store_test.go::TestPGMigrateConcurrently` |
| ClickHouse | `internal/analytics/clickhouse_test.go::TestSyncEventsIsIncrementalAndTenantScoped`, `::TestClickHouseConfigurationIsValidated`, `::TestClickHouseLive` (live, `just go-test-clickhouse`) |
| Deployment | `scripts/dev/deploy-check.sh` (team profile render, lint, refusal, Compose overlay) |
| SF-NFR-03 | `benchmarks/stream/run.sh` → `benchmarks/results/nfr03-stream-*.json` (measured, single host) |
