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

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Persistence and recovery (SF-FR-38, SF-NFR-17, SF-NFR-18)

- Audit retention (`internal/service/auditretention.go`): expired head of the audit chain
  pruned behind an Ed25519-signed checkpoint; expired events behind a kept event redacted to
  their detail digest; restore verifies the checkpoint signature. Tests:
  `internal/service/lifecycle_test.go` (file store and PostgreSQL).
- Scheduled backups (`internal/service/backupschedule.go`, worker loop in
  `internal/daemon`): metadata snapshot plus content-addressed CAS copy, rotation with
  object garbage collection, restore of objects and metadata.
- Reaper re-queue of an expired lease: `internal/service/jobs_test.go::TestReaperRequeuesExpiredLease`.
- PostgreSQL: `just go-test-pg` and the CI `postgres` job run every PG test
  (`scripts/dev/go-test-pg.sh`) and fail when one is skipped.
- Measurements: `benchmarks/sfops` (`just bench-ops`) measures lease recovery with the
  production timings and backup/restore time with a restored-state comparison on a
  reference dataset; artifacts in `benchmarks/results/sfops-*`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Stack deviations, including the telemetry stack: `docs/adr/0002-scope-and-deviations.md`.
