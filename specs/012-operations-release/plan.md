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

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Stack deviations, including the telemetry stack: `docs/adr/0002-scope-and-deviations.md`.
