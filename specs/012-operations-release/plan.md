# Plan — Operations, scale and release

## Where it lives

- `internal/cas/cas_test.go`
- `internal/storage/store_test.go`

## Observability

- `internal/telemetry`: tracer setup (`SF_OTEL_EXPORTER=none|otlp`), W3C propagation to jobs,
  the engine subprocess, lab calls and the AI helper; JSON logs with trace/request ids and
  redaction; the metric catalogue with label rules; the `/metrics` handler (optional token).
- `internal/service/observability.go`: job spans, operation metrics, the instrumented lab
  runner, the backup marker and the store-derived gauges; `internal/service/doctor.go`.
- `deploy/observability/`: Prometheus alert rules and scrape config, Grafana dashboard and
  provisioning (Compose `observability` profile); Helm sets scrape annotations,
  `SF_METRICS_LISTEN` and the optional OTLP exporter.
- Tests: `internal/telemetry/telemetry_test.go`, `internal/telemetry/deploy_assets_test.go`,
  `internal/api/telemetry_test.go`, `internal/service/observability_internal_test.go`,
  `internal/service/metrics_flow_test.go`, `internal/service/doctor_test.go`,
  `internal/engine/trace_test.go`, `internal/client/client_test.go`,
  `cmd/cli/correlation_test.go`; `scripts/dev/deploy-check.sh` (promtool, Helm wiring).

## Distribution checks

- `scripts/dev/cli-windows-smoke.sh` (CI `cli-windows` on windows-latest): native Go CLI and
  Rust engine, S1 with Windows paths; also the whole Go test suite (`./cmd/... ./internal/...
  ./benchmarks/... ./examples/... ./tests/...`) on Windows with the native engine. Tests that need
  live PostgreSQL, S3, Kafka, ClickHouse, MySQL or Docker skip there (their own Linux jobs run
  them). Every test helper closes the file store it opens with `t.Cleanup` (registered right
  after the store, so it runs after the server and the lab stop): an open store keeps its `LOCK`
  file and Windows cannot remove the temporary directory. The file CAS treats a failed rename
  onto an object that is already in place with identical bytes as success (Windows refuses to
  rename onto a file another writer is moving or reading; `TestFSContract` concurrent puts).
  `just go-test-windows` runs the same Windows test binaries under Wine in Docker for
  contributors without Windows. `runtime.Open` releases the store when start-up fails, so
  a failed start never keeps the data-directory lock (`TestFailedOpenReleasesTheStore`).
- `scripts/dev/helm-kind.sh` with `deploy/helm/ci/` (throwaway PostgreSQL, hostPath RWX
  volume, synthetic Secret) and the chart's `helm test` pod (`templates/tests/`).
- `scripts/dev/helm-multinode.sh` (CI `helm-multinode`): the team profile on kind with 1
  control plane + 3 workers and Calico; placement, NetworkPolicy probes, lab worker secret
  scope, and a killed worker node (lease recovery SF-NFR-17, API availability).
- `scripts/dev/compose-clean-install.sh`: README team mode, first API steps, CLI, `down -v`.
- `scripts/dev/secret-scan.sh` (gitleaks, pinned digest) and `.gitleaks.toml`.
- Quota and lease metrics (`sf_quota_refused_total`, `sf_quota_deferred_total`,
  `sf_quota_pool_usage_ratio`, `sf_quota_project_usage_ratio`,
  `sf_job_lease_renew_failures_total`) with tests in
  `internal/service/quota_metrics_test.go`; alert unit tests in
  `deploy/observability/prometheus/alerts.test.yaml` (`scripts/dev/alerts-test.sh`).
- Ingest quota and invariant-drift metrics (`sf_ingest_quota_refused_total`,
  `sf_ingest_backpressure_total`, `sf_project_ingest_quota_usage_ratio`,
  `sf_open_confirmed_mismatches`) with tests in
  `internal/service/ingest_quota_internal_test.go` and `internal/service/ingest_quota_test.go`;
  alerts `StateForensicsIngestQuota*`, `StateForensicsIngestBackpressure` and
  `StateForensicsInvariantDrift` (behaviour in `specs/003-sources-ingest/decisions.md` D-19).

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Persistence and recovery (SF-FR-38, SF-NFR-17, SF-NFR-18)

- Audit retention (`internal/service/auditretention.go`): expired head of the audit chain
  pruned behind an Ed25519-signed checkpoint; expired events behind a kept event redacted to
  their detail digest; restore verifies the checkpoint signature. Tests:
  `internal/service/lifecycle_test.go` (file store and PostgreSQL). Default 90 days without
  configuration, applied by the worker at start and hourly:
  `internal/service/auditanchor_test.go::TestAuditRetentionDefaultsToNinetyDays`,
  `internal/daemon/auditanchor_test.go::TestWorkerAppliesAuditRetentionAndAnchorsHead`.
- Keyed audit chain (`internal/service/auditanchor.go`, `internal/storage/auditanchor.go`,
  ADR-0005): the chain head is signed with the deployment Ed25519 key into anchors stored
  apart from the chain (interval, shutdown, backup, restore, on demand); verification
  (`GET /v1/ops/audit/verify`, `stateforensics audit verify`) reports verified, unanchored,
  tampered or key_unavailable; restore checks a backup's anchors; previous keys stay trusted
  through `SF_AUDIT_TRUSTED_KEYS`. Tests: `internal/storage/auditanchor_test.go` (store
  contract on the file store and PostgreSQL), `internal/service/auditanchor_test.go`
  (rewrite with recomputed hashes detected, key rotation, missing key, backup and restore),
  `internal/service/lifecycle_test.go::TestPGAuditRewriteDetectedBySignedAnchor`.
- Scheduled backups (`internal/service/backupschedule.go`, worker loop in
  `internal/daemon`): metadata snapshot plus content-addressed CAS copy, rotation with
  object garbage collection, restore of objects and metadata. Backup targets
  (`internal/backupstore`): a directory (`SF_BACKUP_DIR`) or an S3-compatible bucket
  (`SF_BACKUP_S3_BUCKET`, upload with Content-MD5 and a SHA-256 checked on read, so a
  damaged object fails the restore before metadata is replaced). Tests:
  `internal/backupstore/backupstore_test.go` (target contract on a directory and on MinIO),
  `internal/service/backuptarget_test.go` (rotation, restore into a fresh deployment with a
  verified anchored audit chain, damaged object refused; directory and MinIO),
  `internal/runtime/lifecycle_test.go::TestBackupS3Config`.
- Reaper re-queue of an expired lease: `internal/service/jobs_test.go::TestReaperRequeuesExpiredLease`.
- PostgreSQL: `just go-test-pg` and the CI `postgres` job run every PG test
  (`scripts/dev/go-test-pg.sh`) and fail when one is skipped.
- Measurements: `benchmarks/sfops` (`just bench-ops`) measures lease recovery with the
  production timings and backup/restore time with a restored-state comparison on a
  reference dataset; artifacts in `benchmarks/results/sfops-*`. `just bench-backup-drill`
  (`benchmarks/sfops/drill.go`) runs the SF-NFR-18 drill on PostgreSQL + S3 CAS + S3 backup
  bucket at fractions of a declared reference dataset (the spec names no size: the SF-NFR-01
  workload of 2 x 1M rows held by one deployment), compares ledger, document and CAS digests
  and the anchored audit chain after the restore, and extrapolates to the reference size,
  labelled as extrapolation; artifacts in `benchmarks/results/nfr18-backup-*`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Stack deviations, including the telemetry stack: `docs/adr/0002-scope-and-deviations.md`.
- Keyed audit chain: `docs/adr/0005-keyed-audit-chain.md`.

## Measurements (sfperf)

- `benchmarks/sfperf` with `just bench-scale`, `just bench-latency`, `just bench-api`; results and
  method in `benchmarks/README.md`, artifacts in `benchmarks/results/nfr*.json|md`.
- SF-NFR-01: 1M rows per side measured at 197.2 s parse + exact match + compare with a peak of
  7.1 GiB (service and engine together) in a container limited to 8 CPUs and 12 GiB on a
  15.6 GiB host, smaller than the 8 vCPU / 32 GiB reference; scaling points 100k (17.4 s,
  0.7 GiB), 250k (46.1 s, 1.8 GiB) and 500k (99.6 s, 3.6 GiB). Memory is linear in rows: the
  file store keeps event bodies on disk, findings are streamed to the CAS, and the engine
  reconciles entity by entity with streamed digests (results pinned by
  `crates/engine/tests/pipeline_golden.rs` and `internal/service/reconcile_golden_test.go`).
  Re-measured after the engine correctness fixes were merged: 173.6 s with a peak of 7.2 GiB
  (`nfr01-scale-1000000-20261224T153549Z`). Not measured on the reference machine itself.
- SF-NFR-04: local profile only (100k lines per side, lag window 0): p95 8.5 s under normal
  host load, 12.7 s under heavy contention. The team reference load is not measured.
- File store: object, lease and idempotency writes are appended to `objects.log` and compacted
  into a new generation of `objects.json` once the journal outgrows the snapshot; journal records
  of an older generation are ignored (`internal/storage/store_test.go`:
  `TestFileStoreJournalReplaysEveryWriteAfterRestart`, `TestFileStoreIgnoresJournalOfOlderGeneration`,
  `TestFileStoreJournalToleratesTornTail`, `TestFileStoreCompactsJournal`). Rewriting the whole
  snapshot per write made large local runs quadratic.
- Engine pipeline: input events, mapped events and views are moved, not copied, when the
  output needs no views, events or focus (lower peak memory; same results).
