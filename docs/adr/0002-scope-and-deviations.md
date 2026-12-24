# ADR-0002: Scope and stack deviations for the first complete build

Status: accepted. The two remaining stack deviations (lease queue instead of Temporal; Rust
engine instead of DuckDB and Apache Arrow) are accepted by the owner on 2026-12-24, recorded on
the owner's written instruction of 2026-12-24 (see the update of that date below).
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
- The web UI fetches through TanStack Query and draws the case evidence graph with
  @xyflow/react (see "Update 2026-12-21" below).
- Plugins: registry and approval first; execution followed in a WebAssembly sandbox (see
  "Update 2026-12-22" below).
- Telemetry follows the specification's OpenTelemetry/Prometheus/Grafana stack (this item
  no longer deviates): OpenTelemetry tracing with W3C trace-context propagation and an
  OTLP/HTTP exporter that is off by default, Prometheus metrics from one catalogue with
  bounded labels, and Prometheus alert rules plus a Grafana dashboard in
  `deploy/observability/`. No collector, Prometheus or Grafana is bundled into the
  binaries; the Compose `observability` profile runs Prometheus and Grafana for local use.

## Consequences

Correctness and safety properties are unaffected and are tested. The scale targets and the
team profile were open when this ADR was written; their current state is in the update
below and in the requirement statuses of `specs/revision-manifest.json`.

## Update 2026-12-21: web stack aligned with the specification

The web deviation is closed; the specification's TanStack Query, graph library and
Playwright are now used.

- **TanStack Query** (`@tanstack/react-query`, MIT) backs every GET in `apps/web` through
  `useGet` (`apps/web/lib/api.ts`). Query keys follow the resource path
  (`queryKeyOf`, `apps/web/lib/http.ts`), so invalidating a finding or a recovery plan
  refreshes its graph, timeline, hypotheses, trials and effects. Requests are aborted on
  unmount, cancellable by the user, not retried silently, not refetched on window focus, and
  the cache is cleared on sign-in and sign-out so one principal never sees another's data.
- **@xyflow/react** (React Flow, MIT) renders the evidence graph (`apps/web/components/Timeline.tsx`)
  as a read-only view: no dragging, connecting or selection. The lane layout stays in
  `apps/web/lib/timeline.ts` and is converted by the framework-free `apps/web/lib/flow.ts`.
  Accessibility rules are unchanged: edge strength is line style and width (solid causation,
  thin partition order, dotted hypothesis, dashed "before"), evidence and missing events are
  shape plus text in the node's accessible name, every node is a button reachable with Tab,
  and the table view carries the same data. Cytoscape was not chosen because it draws on a
  canvas, which hides nodes from the keyboard and screen readers.
- **Playwright** (`apps/web-e2e`, `just web-e2e`, CI job `web-e2e`) drives the exported UI
  against the real API, engine and lab fixture from the release image, keyboard only, with
  axe-core WCAG 2.1 A/AA checks on every screen (SF-T-31). The browser and the services run
  on a Docker network marked `--internal`, so the test cannot reach anything outside it.
  `@axe-core/playwright` is MPL-2.0; it is a test-only dependency and is not shipped.

The remaining deviations above (lease queue instead of Temporal; ClickHouse, DuckDB and
Arrow deferred; plugin execution) were unchanged by this update.

## Update 2026-12-22: what is closed and what still needs an owner decision

Closed since the first build:

- **Plugins** run: transform and lab-adapter plugins execute as WebAssembly modules in a
  wazero sandbox with no network, filesystem or environment, deterministic clocks and
  CPU, memory, time and output limits; the registry pins digests and approval is four-eyes
  (`specs/017-plugin-sandbox/`). Connector plugins stay out of scope.
- **Team profile**: worker pools with separate lab workers, cluster-wide quotas, a Kafka
  reader with direct partition assignment and an optional ClickHouse index of ledger events
  and finding states, deployed by a Compose overlay and Helm values
  (`specs/016-team-profile/`). ClickHouse is a derived, rebuildable index, as the
  specification requires; it is never the source of truth.
- **Parquet** is used for the tables of signed case bundles.
- **Scale targets** are measured (artifacts in `benchmarks/results/`); see
  [known limits](../guides/known-limits.md) for the ones measured below target or off the
  reference setup.

Still deviating, pending an owner decision (accept the deviation or build it):

- **Temporal**: durable jobs stay on the lease queue in the metadata store (PostgreSQL or
  the file store). Leases are per execution, the reaper re-queues lost jobs (measured
  recovery 31 s against a 300 s target), and checkpoints commit after the ledger.
- **DuckDB and Apache Arrow**: the Rust engine remains the only analytic path, over JSON
  lines with decimals as exact strings.

## Update: lease queue proposed for owner decision

The lease-based queue that replaces Temporal is proposed as the specified design in
[RFC 0001](../rfcs/0001-lease-queue-instead-of-temporal.md), which was proposed for the owner's decision on 2026-12-22.

## Update 2026-12-24: owner decision on the remaining deviations

Accepted by the owner on 2026-12-24; recorded on the owner's written instruction of
2026-12-24, by which the owner asked that everything required from the owner be done on the
owner's behalf ([decision record](../../specs/001-governance/decisions.md), OD-5). There is
no signature, and the record does not claim a line-by-line review by the owner.

- **Durable jobs** stay on the lease-based queue in the metadata store instead of Temporal
  ([RFC 0001](../rfcs/0001-lease-queue-instead-of-temporal.md), accepted on the same date).
- **Analytics** stay in the Rust engine over JSON lines with exact decimal strings instead of
  DuckDB and Apache Arrow. Parquet is used for bundle tables, and ClickHouse remains an
  optional derived index, never the source of truth.

The product purpose is unchanged: read-only evidence collection, deterministic reconciliation,
evidence-based explanation and lab-only recovery rehearsal. Section 6 of the master
specification is kept byte for byte and still names Temporal, DuckDB and Arrow; this ADR and
RFC 0001 are the recorded amendments. Adopting Temporal or DuckDB later needs a new RFC.
