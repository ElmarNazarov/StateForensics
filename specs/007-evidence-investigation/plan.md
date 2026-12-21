# Plan — Evidence graph, timeline and hypotheses

## Where it lives

- `crates/graph/src/build.rs`: node and edge construction, edge contract, cycles, focus subgraph.
- `crates/graph/src/timeline.rs`: partial-order timeline and per-source coverage.
- `crates/graph/src/hypothesis.rs`: hypotheses, conflicting evidence, divergence point.
- `crates/graph/src/impact.rs`: rule-based and graph-linked impact.
- `crates/engine/src/pipeline.rs`: investigation focus (context events, upstream and downstream
  hops, bound) and identity provenance; `crates/engine/src/lib.rs`: `graph` / `explain` ops.
- `internal/service/investigate.go`, `internal/service/bundle.go`: graph inputs, stored
  divergence, bundle replay inputs.
- Tests: `crates/graph/tests/graph.rs`, `crates/graph/tests/evidence.rs`,
  `crates/graph/tests/props.rs` (property tests), `crates/engine/tests/dispatch.rs`,
  `internal/service/evidence_schema_test.go`, `ai/tests/test_ai.py`, `apps/web/lib/web.test.ts`.

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.
- Evidence output: `schemas/evidence/evidence-graph.v1.schema.json`; engine ops in
  [contracts/engine-evidence.md](contracts/engine-evidence.md).

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Feature decisions: [decisions.md](decisions.md).

## Order of work (2026-12-20)

1. Failing tests: `crates/graph/tests/evidence.rs`, `crates/graph/tests/props.rs`, engine dispatch
   tests, schema conformance test, web edge-strength test.
2. Graph: node/edge kinds, edge contract, cycles over the ordering relation, timeline fields and
   coverage, conflicting refs, divergence point, graph-linked impact.
3. Engine pipeline focus and identity provenance; `explain` op returns divergence and linked impact.
4. Service: graph inputs (identity, crosswalk revision, completeness, cutoff, truncation), stored
   divergence, bundle replay inputs.
5. Schema and web consumer; docs.
