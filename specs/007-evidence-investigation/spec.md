---
status: verified
---
# 007 Evidence graph, timeline and hypotheses

Status: see `specs/revision-manifest.json`.

## Scope

Typed evidence graph separating causation from ordering, partial-order timeline, evidence-classed hypotheses.
Also built here: correlation, trace and outbox linkage, the evidence edge contract, conflicting
explanations, the earliest divergence point, timeline conflicts and coverage, and graph-linked impact.
The graph-linked part of SF-FR-24 is implemented here; the requirement itself is mapped to
`specs/006-reconciliation`.

## Requirements

- **SF-FR-19** — Evidence graph  
  Acceptance: typed nodes/edges, explicit identity/sequence/trace links, missing/ambiguous edges
- **SF-FR-20** — Forensic timeline  
  Acceptance: partial order and conflict/unreliable clocks; source links and coverage
- **SF-FR-21** — Hypotheses  
  Acceptance: rank rule/evidence based plus optional AI suggestions with support/conflict and confidence category
- **SF-FR-22** — Causal verification  
  Acceptance: distinguish observed correlation, mechanism supported, experimental support, unknown; interventions lab only
- **SF-NFR-08** — Known fault class cause support ≥70% on eligible labelled holdout with sufficient evidence; no unsupported universal causal certainty
- **SF-T-18** — explicit causation/identity/precedes separated; missing edge not fabricated; graph cycle conflict (FR19/20)
- **SF-T-19** — skewed clocks never infer causation based solely time (FR20/21)
- **SF-T-20** — insufficient evidence returns unknown/hypothesis with supporting/missing refs (FR21/22)
- **SF-T-21** — controlled synthetic intervention supports declared mechanism with experiment, no historical claim (FR22)
- Related, mapped to 006: **SF-FR-24** (impact scope, graph-linked part), **SF-T-23** (shared failed
  transaction test, graph part).

## Behaviour

### Nodes (SF-FR-19)

- `event`, `source_record` (op SNAPSHOT), `state` (op OBSERVE), `queue_message` (a row of an outbox
  entity type: `outbox`, `*_outbox` or `*.outbox` by default; configurable via
  `outbox_entity_types`), `missing_event` (referenced cause or parent span not observed),
  `snapshot_gap` (declared ingestion gap).
- `transaction` (`tx:<source>:<ref>`), `span` (`span:<span ref>`; a trace group is
  `trace:<trace ref>` with attribute `role=trace`), `handler` (`handler:<source>:<name>` from the
  event field `handler`), `correlation` (`corr:<correlation ref>`), `entity_version`
  (`ent:<logical id>`, attribute `versions:<source>` = observed versions), `rule_outcome`.
- Every observation carries `positions` (`partition/offset` of every delivery) and, for entity
  events with numeric offsets, `entity_version` (its position along the partition's offsets).

### Edges (SF-FR-19)

| Kind | Meaning | Orders events | Supports a mechanism |
|---|---|---|---|
| `explicit_causation` | `causation_ref` resolved per source | yes | yes, if observed and unflagged |
| `trace_parent` | `parent_span_ref` → span | yes | yes, if observed and unflagged |
| `producer_consumer` | `correlation_ref` that names an observed event (resolved like a causation ref) | yes | yes, if observed and unflagged |
| `outbox` | business change → outbox row in the same source transaction | yes | yes, if observed and unflagged |
| `offset_contiguous` | consecutive offsets in one partition | yes (sequence) | no |
| `transaction`, `identity`, `entity_fk` | grouping, identity, declared parent | no | no |
| `correlation`, `trace_member`, `handled_by` | membership in a correlation group, span/trace, handler | no | no |
| `observed_precedes` | same entity, other source, earlier beyond both clock uncertainties | no | no (`inferred`) |
| `dependency_hypothesis` | same correlation/trace group, other source, earlier beyond both uncertainties, no explicit link | no | no (`inferred`) |

- A correlation or trace id shared by events is context, never causation. Groups larger than
  `max_context_members` (default 50) emit no dependency hypotheses; the group node gets
  `context_hypotheses=capped`.
- A ref that matches events of several sources gives `unknown` edges flagged
  `ambiguous_causation_ref` / `ambiguous_correlation_ref`. They neither order events nor support a
  mechanism.
- Every edge has a `direction` (`cause_to_effect`, `earlier_to_later`, `observation_to_entity`,
  `subject_to_outcome`, `group_to_member`, `member_to_group`, `child_to_parent`).
- Ordering and weak edges between timed observations have a `clock` validity (`consistent`,
  `within_uncertainty`, `conflict`, `unknown`). A causal or sequence edge whose destination is
  stamped earlier than its source by more than both uncertainties is flagged `clock_conflict`.
- Identity edges carry `crosswalk` provenance when the pipeline supplies identity links: validity
  `not_applicable` for key matches; for crosswalk matches `valid` or `outside_validity` (event time,
  with its clock uncertainty, outside the entry's `[valid_from, valid_to)`), plus the crosswalk
  `revision`. `outside_validity` adds the flag `crosswalk_invalid`.
- Strongly connected components of the unambiguous ordering edges, self-loops included, are
  cycles. Every ordering edge inside one is flagged `cycle` (never dropped).
- The focused subgraph is a bounded breadth-first walk from the focus entities over all edges,
  except that handler nodes are kept and never walked through: sharing a handler links nothing.

### Timeline (SF-FR-20)

- Layers come from unflagged, unambiguous ordering edges only. Each entry carries the conflict
  flags of its ordering and identity edges, `ordered=false` for cycle members, and its source
  links (`evidence_refs` digests, `positions`).
- `graph.coverage` gives, per source: completeness status (`not_declared` when absent),
  `covered_until` (the cutoff for a complete source, the watermark for a provider watermark),
  observed count, first and last time, declared gaps, and `absence_is_evidence` (true only for a
  reliable bound covering the cutoff with no gap). Coverage is outside the graph digest.

### Hypotheses and divergence point (SF-FR-21, SF-FR-22)

- `conflicting_refs` lists: the other endpoint of flagged ordering edges that touch the
  hypothesis' evidence (for generic hypotheses, the entity's events); later non-failed events of
  the same entity and source after a failure in the strong order; observed events inside a
  declared gap's offset range; and identity links outside their crosswalk validity. Each flagged
  edge also adds a next observation that names it.
- An event whose identity is outside its crosswalk validity is never supporting evidence.
- The divergence point (engine `explain` → `divergence`) is the earliest candidate in the
  comparable window (the finding's comparable cutoff, else its cutoff). Candidates are missing
  referenced events, gaps of mismatched sources, failure events and duplicate effects on the
  entity's causal path. With none of these, it falls back to the mismatched source's violating
  state, or, for a missing record, the authority change the source never reflected
  (`missing_expected_event`). Earliest means minimal in the strong order: `single`,
  `strong_order`, or `incomparable` with `incomparable_with` and a next observation to order
  them. Candidates after the window are listed in `outside_window`. With no candidate, `kind` is
  `unknown` and the next observations name what to collect.
- Ranking keys: evidence class, then specific before generic, then less missing evidence; ties
  go to hypotheses that explain the divergence point.

### Graph-linked impact (SF-FR-24, part)

- `impact.scope` states what the rule-based counts are counted over: rule version, category,
  entity type, cutoff, sources.
- `impact.linked` starts from anchors: causes of the focus entity's events (up to 2 hops over
  observed, unflagged causal edges), failed events, shared transactions, unobserved causes, and
  gaps cited by hypotheses. From them it reaches other entities over effects (up to 2 hops) and
  transaction members, using identity links within crosswalk validity. Each entity is classified
  by its finding for the same rule (`affected`, `unaffected`, `uncertain`, `no_finding`).
- `complete` is true only when no linked entity is undetermined, no source is incomplete, no
  linking evidence is unobserved and nothing was truncated. The statement never claims a total.

### Case page (web)

- The timeline draws `explicit_causation`, `trace_parent`, `producer_consumer`, `outbox` and
  `transaction` edges as causal links (solid); membership edges (`correlation`, `trace_member`,
  `handled_by`) are not drawn. Flagged edges are drawn as conflicts.
- Timeline nodes carry their conflict flags; cycle members (`ordered=false`) are drawn as unordered
  and listed without a layer in the table view. The divergence point, and when the order is
  `incomparable` every candidate it cannot be ordered against, is ringed. Every marker also has
  a text form (label, tooltip, table), so nothing depends on colour.
- The hypotheses panel shows the divergence point (kind, node, statement, comparable cutoff,
  incomparable and out-of-window candidates, next observations) and the graph-linked impact
  counts. While `linked.complete` is false each count is shown as "at least", never as a total.

### Pipeline focus and service

- With a focus, the pipeline also returns events of no bound entity type (e.g. outbox rows), with
  no logical id, when they are linked by transaction/correlation/trace ref or by explicit ref.
  It also returns upstream causes (up to 6 hops, via causation, producer correlation ref or
  parent span) and downstream effects of retained events (up to 2 hops). It stops at 2000 events
  (`focus_truncated`, which marks the graph `truncated`). With `include_events` it returns
  `identity` (match method and crosswalk entry validity per event).
- An investigation stores `divergence`; the hypotheses endpoint returns it with the impact. A
  bundle carries `divergence.json`, and `replay.json` carries the graph's identity inputs, so the
  replayed graph digest matches.

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (CONTRIBUTING.md hard rules).
- Producing EXPERIMENT_SUPPORTED from a lab trial (owned by the recovery-lab work, SF-T-21).

## Readiness

Feature readiness before coding (SD-03); `just spec-check` verifies every ticked item.

- [x] Specify — this file lists the requirement IDs, scope and non-goals
- [x] Clarify — blocking questions are resolved in `decisions.md` (or none were raised)
- [x] Plan — `plan.md`
- [x] Checklist — review checklist (`checklists.md` where present, otherwise this list)
- [x] Tasks — `tasks.md`
- [x] Test plan — `test-plan.md` names the acceptance tests
- [x] Acceptance — `acceptance.md`
- [x] Analyze — `just spec-check` passes (no orphan IDs, references resolve)
