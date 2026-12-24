# Checklists — Evidence graph, timeline and hypotheses

## Review checklist for a change in this feature

- [ ] No edge orders events or supports a mechanism unless it comes from an explicit identifier
      (causation ref, parent span, producer correlation ref, outbox transaction, contiguous offset).
- [ ] Timing and shared context produce only `inferred` edges (`observed_precedes`,
      `dependency_hypothesis`).
- [ ] Ambiguous refs, clock conflicts, cycles and crosswalk-invalid identities are flagged, kept in
      the graph and surfaced as conflicting evidence. They are never dropped and never support.
- [ ] Missing evidence is an explicit node or a `missing_evidence` / next observation, never a
      fabricated edge.
- [ ] The divergence point stays within the comparable window, and its order (`single`,
      `strong_order`, `incomparable`) is stated.
- [ ] Impact never states a total unless every linked entity is decided, all sources are complete
      and nothing was truncated.
- [ ] `schemas/evidence/evidence-graph.v1.schema.json` still matches engine output
      (`internal/service/evidence_schema_test.go`).
- [ ] A bundle exported by this engine replays to the same graph digest
      (`internal/service/s1_test.go::TestS1EndToEnd`). Bundles from the earlier engine do not
      (D-4).
- [ ] Tests added first; requirement status change named in the pull request; `just spec-check` passes.

## Release checklist

- [ ] `just verify` green (Rust fmt/clippy/tests incl. property tests, Go vet/tests, Python, web).
- [ ] Benchmark claims cite `benchmarks/results/`; no target claimed without an artifact.
