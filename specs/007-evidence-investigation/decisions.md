# Decisions — Evidence graph, timeline and hypotheses

Feature-level decisions; toolchain decisions are in `docs/adr/0001-toolchain-and-build-environment.md`.

## D-1 A shared correlation id is context, not causation

A correlation or trace id groups events; it says nothing about which event caused which. Shared
ids yield membership edges (`correlation`, `trace_member`) and, between sources, labelled
`dependency_hypothesis` edges (`inferred`). Only a correlation ref that names an observed event
(`<source>:<event id>` or a bare id unique across sources, resolved like a causation ref) is an
explicit producer → consumer link. Why: correlated events must stay in the focus, but timing plus
a shared id must never become MECHANISM_SUPPORTED (SF-T-18, SF-T-19).

## D-2 Outbox rows are recognised by entity type

A row whose entity type is `outbox`, ends in `_outbox` or `.outbox` (configurable via
`outbox_entity_types`) is a `queue_message`. It is linked from every business change in the same
source transaction (`outbox` edge). Its consumer links to it by causation or producer
correlation ref. Why: the transactional-outbox pattern makes the commit itself the explicit link.
No naming convention for message ids is assumed.

## D-3 Dependency hypotheses are capped per group

Pairwise hypotheses are quadratic in group size. A group above `max_context_members` (default
50) emits none, and its node records `context_hypotheses=capped`. Membership edges are kept.

## D-4 Coverage is outside the graph digest

`graph.coverage` derives from inputs the bundle already carries (completeness, gaps). The digest
stays over nodes and edges only, so coverage, which depends on source state at export time, cannot
change it.

This change itself alters the digested content: every edge now states its direction, and event
nodes carry `positions` and `entity_version`. A bundle exported by the earlier engine therefore
replays with `graph_digest_match: false` on this engine, even when its inputs are unchanged.
Bundles exported from this change on replay to the same digest (`TestS1EndToEnd`). The bundle
manifest records `versions.engine`, but the workspace version was not bumped by this change, so it
does not tell the two engines apart.

## D-5 The hypothesis shape is unchanged; divergence is returned beside it

`Hypothesis` is constructed as a struct literal by recovery planning (`crates/plan`), and
`Experiment` must keep its shape for the recovery-lab work. So `explain_case` returns
`{hypotheses, divergence}`, `explain` still returns the hypotheses, and the engine `explain` op
adds a `divergence` key.

## D-6 Linked impact classifies by the same rule's finding

Linked entities are classified by their finding for the focus rule version. The service stores
no MATCHED findings, so a matched sibling appears there as `no_finding`. That is reported as
undetermined (total unknown), never as unaffected.

## D-7 Schema evolution: additive and closed

`schemas/evidence/evidence-graph.v1.schema.json` lists every field the engine emits and rejects
unknown fields (`additionalProperties: false`). Fields added after v1.0 are not required, so
earlier stored investigations stay valid. A conformance test validates real engine output.

## D-8 Cycles over the whole ordering relation

Cycle detection covers all unambiguous ordering edges (causal and partition sequence) and
self-loops. A causation that runs against the partition order is therefore flagged too. Before,
it gave a timeline cycle no flag reported.

## D-9 A hand-authored holdout of unseen failure types

The generated holdout shares templates with the public split, so it cannot show how cause
support and abstention behave on failure types nobody tuned for. `benchmarks/unseen/cases` holds
static, hand-authored cases in families the generator does not produce, with `NON_DEFINITIVE`
labels, cause abstentions and a `knowable` flag. The corpus is locked
(`benchmarks/unseen-holdout.lock`) before any engine run and is never edited to fit results; a
corrected corpus gets a new version and lock. Method and results:
`docs/bench/unseen-holdout.md`.

## D-10 Hypotheses need real evidence; experiments never upgrade a counter-hypothesis

- A failure link needs a failure node as destination and a non-failure source: an edge leaving
  a failure is not an upstream cause.
- `duplicate_processing` needs at least two effects with the same operation, status and
  handler over edges without conflict flags or ambiguity.
- A truncated graph (bound reached) gives no `MECHANISM_SUPPORTED` hypothesis: it is reported
  as correlated with the bound named in its missing evidence.
- An experiment upgrades only mechanism claims; for a hypothesis that argues against a
  mechanism (redelivery, late or pending, rule gap, identity ambiguity, unknown cause) the
  trial is recorded as conflicting evidence. The upgrade names the fixture version.
- Investigation fails when the gap or sibling-finding lookup fails (no silent partial impact).
- AI proposals rejected by the engine or by the AI helper are kept on the investigation with
  their reason; free-text node ids are tokenised before the model sees them.
