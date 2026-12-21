# ADR-0002: Scope and stack deviations for the first complete build

Status: accepted for the first build; to be revisited before a team-profile release.
Date: 2026-12-20

## Context

The specification lists a broad stack: Temporal, ClickHouse, DuckDB, Arrow/Parquet,
TanStack Query, a graph library and Playwright. The first build delivers every product
surface end to end on a single Docker host (ADR-0001), with no external clusters.

## Decision

- Durable jobs use a lease-based queue in the metadata store (PostgreSQL or the file store)
  instead of Temporal. Jobs are idempotent with an `Idempotency-Key`, leases are reaped,
  and checkpoints commit after the ledger.
- The Rust engine is the only analytic path: JSON lines over stdin/stdout, decimals as
  exact strings. ClickHouse, DuckDB and Arrow are deferred; the specification lists them
  as derived, rebuildable indexes, not sources of truth.
- The web UI uses React state, fetch and SVG.
- Plugins: registry and approval now, execution later.
- Telemetry follows the specification's OpenTelemetry/Prometheus/Grafana stack (this item
  no longer deviates): OpenTelemetry tracing with W3C trace-context propagation and an
  OTLP/HTTP exporter that is off by default, Prometheus metrics from one catalogue with
  bounded labels, and Prometheus alert rules plus a Grafana dashboard in
  `deploy/observability/`. No collector, Prometheus or Grafana is bundled into the
  binaries; the Compose `observability` profile runs Prometheus and Grafana for local use.

## Consequences

Correctness and safety properties are unaffected and are tested. Scale targets (SF-NFR-01,
03, 04, 16) are unmeasured, and a team profile with Kafka and ClickHouse (SF-FR-39) remains
open. Both are tracked in `docs/specifications/traceability.yaml`.
