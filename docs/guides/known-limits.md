# Known limits

This page states what has **not** been built or measured. The status of every requirement
is in [traceability-report.md](../specifications/traceability-report.md).

## Not measured yet

| Target | Requirement | Status |
|---|---|---|
| 1M rows per side in ≤ 10 min on 8 vCPU / 32 GiB | SF-NFR-01 | not run |
| 5k events/s for 15 min on 3 nodes | SF-NFR-03 | no reference cluster |
| p95 ≤ 10 s event-to-classification | SF-NFR-04 | not measured |
| metadata API p95 ≤ 500 ms at 50 clients | SF-NFR-16 | not load-tested |
| worker lease recovery ≤ 5 min | SF-NFR-17 | mechanism exists, timing not measured |
| backup RPO ≤ 15 min / RTO ≤ 2 h | SF-NFR-18 | not measured |
| ≥ 85 % coverage on critical engine parts | SF-NFR-19 | not measured |

## What the benchmark does and does not show

`benchmarks/sfbench` has 104 labelled synthetic cases (80 public, 24 holdout locked by
digest). The holdout comes from the same generator templates with other seeds. So it tests
generalisation across data, not across unseen fault types. Real customer systems have not
been used, and must not be used, as fixtures.

## Stack deviations from the specification (ADR-0002)

- **Orchestration:** jobs run on a PostgreSQL/file-backed queue with leases. Temporal is
  not used.
- **Analytics:** there is no ClickHouse team profile and no DuckDB. Reconciliation runs in
  the Rust engine over JSON lines. Apache Arrow/Parquet chunks are not used, and decimals
  travel as exact strings.
- **Streaming:** Kafka is read through fixtures and a group-less reader. A production
  Kafka/ClickHouse profile (SF-FR-39) is not built.
- **Plugins:** registry and approval only, with no out-of-process execution.
- **Web UI:** plain React state and fetch instead of TanStack Query. The graph is drawn
  with SVG and no graph library. There are no Playwright end-to-end tests yet.
- **Lab:** one fixture profile, `compose-demo@1` (ERP/warehouse reservations). Other
  systems need their own lab adapters.

## Release

No release has been signed or published. Publication and the Apache-2.0 licence need the
owner's approval (SD-11, SF-FR-40).
