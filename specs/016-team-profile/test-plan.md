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
| Locks of a lost node are released (guards: unit; abandoned transaction: `just go-test-pg`) | `internal/storage/pg_session_test.go::TestPGSessionGuardsDefaultsAndDSNOverrides`, `::TestPGAbandonedTransactionReleasesLocks` |
| ClickHouse | `internal/analytics/clickhouse_test.go::TestSyncEventsIsIncrementalAndTenantScoped`, `::TestClickHouseConfigurationIsValidated`, `::TestClickHouseLive` (live, `just go-test-clickhouse`) |
| Deployment | `scripts/dev/deploy-check.sh` (team profile render, lint, refusal, Compose overlay; lab worker secret scope and NetworkPolicy, topology spread, nodeSelector overrides, refusal without database egress) |
| Multi-node cluster (CI `helm-multinode`, `just helm-multinode`) | `scripts/dev/helm-multinode.sh` with `deploy/helm/ci/kind-multinode.yaml`, `multinode-prereqs.yaml`, `values-multinode.yaml`: CoreDNS replicas on two distinct nodes before the drill, placement across 3 workers, network probes from inside the pods (Calico), lab worker secret scope, node loss with lease recovery and API availability → `benchmarks/results/helm-multinode-20261224T123232Z.json` (measured, local kind cluster) |
| SF-NFR-03 | `benchmarks/stream/run.sh` → `benchmarks/results/nfr03-stream-*.json` (measured, single host) |
