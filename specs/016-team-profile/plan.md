# Plan — Team profile

## Where it lives

- Pools and quotas: `internal/service/pools.go`, `internal/service/jobs.go` (Submit, execute,
  heartbeat, Run); configuration in `internal/runtime/runtime.go`; worker role logging and the
  ClickHouse loop in `cmd/worker/main.go`.
- Kafka: `internal/sources/stream.go` (`startOffsets`, `kafka`); connector overlap guard in
  `internal/daemon/daemon.go` (`ingestInFlight`).
- Ledger append and startup migration lock: `internal/storage/pg.go` (`AppendEvents`, `Migrate`).
- ClickHouse: `internal/analytics/clickhouse.go`, `internal/daemon/analytics.go`.
- Deployment: `deploy/compose/docker-compose.team.yml`, `deploy/helm/stateforensics`
  (`labWorker` with `secretKeys` and `networkPolicy`, placement and `topologySpread`,
  `quotas`, `clickhouse`, `kafka`), `scripts/dev/deploy-check.sh`.
- Multi-node check: `scripts/dev/helm-multinode.sh` and `deploy/helm/ci/*multinode*`. kind
  with kindnet disabled and Calico (manifest pinned by version and SHA-256); one host
  directory mounted on every node backs the ReadWriteMany `/data` and ReadOnlyMany
  `/imports` volumes. Network probes run in ephemeral busybox containers of the target pods
  (same network namespace, so the pod's NetworkPolicy applies); secret scope is read with
  `kubectl exec` in the application container.
- Benchmark: `benchmarks/streambench`, `benchmarks/stream/`.

## Decisions

- Quotas reuse `Store.AcquireLease` (slot leases `quota:<scope>:<i>`) instead of a counter
  table: atomic on PostgreSQL and the file store, self-healing after a crash, no migration.
- The pool is stored on the job (`pool`) so listing can filter by it; jobs queued before the
  field existed are served by the pool of their kind.
- ClickHouse is spoken over its HTTP interface with the standard library: no new dependency.
- The lease queue stays (ADR-0002 deviation is an owner decision).
- Lab workers claim jobs from the metadata store, so their NetworkPolicy must allow the
  database (and S3); the chart cannot know where it is and refuses to render a lab worker
  policy without `labWorker.networkPolicy.egress` rather than render one that breaks them.
- The default topology spread is `ScheduleAnyway` so single-node installs stay schedulable;
  the multi-node check uses `DoNotSchedule`.
