# Acceptance — Evidence graph, timeline and hypotheses

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Acceptance criteria added on 2026-12-20

- Correlated events stay in a focused graph, and a shared correlation or trace id alone never
  yields MECHANISM_SUPPORTED. A correlation ref that names the producing event, and an outbox row
  committed with the business change, are explicit causal links.
- Every edge states its direction. Ordering and weak edges between timed observations state clock
  validity. Identity edges state crosswalk validity and revision when the pipeline supplies
  identity provenance. An identity outside its crosswalk validity is flagged and is conflicting
  evidence, never support.
- Hypotheses list conflicting evidence. An investigation of a mismatch reports the earliest
  divergence point within the comparable window and says whether it is strongly ordered before
  the other candidates.
- Timeline entries show conflict flags, the ordered marker and source links. The graph reports
  coverage per source.
- Impact lists graph-linked entities with their finding status and never states a total while
  anything is undetermined, incomplete, unobserved or truncated.
- Engine output conforms to `schemas/evidence/evidence-graph.v1.schema.json`.

## Open gaps

- SF-FR-22 and SF-T-21 moved to `specs/014-lab-experiments/`: `EXPERIMENT_SUPPORTED` is reached
  only through an approved, reproduced cause-injection lab experiment; `explain` keeps accepting
  `Experiment` unchanged.
- In the service, a linked sibling that matched shows as `no_finding`, because MATCHED findings
  are not stored. It is counted as undetermined, never as unaffected.
- Correlation and trace group ids are not scoped by source, so the same id reused by unrelated
  systems groups their events. Those groups only produce `inferred` hypotheses.
- Handlers are recognised only from an event field named `handler`, and outbox rows only by entity
  type name.
- A bundle exported by the earlier engine replays with `graph_digest_match: false` on this one: the
  graph contract changed (edge direction, node positions and entity versions). The engine version
  in the manifest was not bumped, so the replay result does not say why (D-4).
