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
- Locks of a lost node (item 10): `helm-multinode` failed intermittently with every job still
  unfinished 300 s after the node loss, while passing runs recovered in 55-65 s. The six ingest
  jobs of the check share one project, and `AppendEvents` serialises a project's pages with
  `pg_advisory_xact_lock`. `docker kill` of a kind node removes its network without a FIN
  or RST reaching PostgreSQL, so when a pod on that node was inside a ledger transaction its
  backend stayed "idle in transaction" with the lock, and the re-queued and surviving jobs
  waited behind it (reproduced with a client whose network is cut mid-transaction: the next
  locker waits until its own lock timeout; with the session timeout it gets the lock when the
  timeout ends the transaction). The fix is in the store (`pgPoolConfig` in
  `internal/storage/pg.go`), not in the check: sessions set
  `idle_in_transaction_session_timeout` (60 s) and TCP keepalives with `set_config` after
  connecting (startup parameters are refused by PgBouncer); DSN values win. The 300 s budget of
  the check is unchanged. The default 300 s `node.kubernetes.io/unreachable` toleration was
  ruled out: recovery does not wait for replacement pods (the re-run happens on the surviving
  worker and API replicas), and in this cluster the replacements cannot schedule anyway
  (`DoNotSchedule` spread with one healthy core node). The check's failure diagnostics now
  print each job's state and PostgreSQL's sessions.
