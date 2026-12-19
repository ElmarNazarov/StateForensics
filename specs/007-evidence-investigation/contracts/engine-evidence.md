# Engine evidence contract

JSON Schema: `schemas/evidence/evidence-graph.v1.schema.json` (graph fields plus `timeline`,
`hypotheses`, `divergence`, `impact`). Conformance test:
`internal/service/evidence_schema_test.go`.

## `graph` op

Request (`sf_graph::GraphInput`; every field except `events` is optional):

| Field | Meaning |
|---|---|
| `events` | canonical events (context events may have no `logical_entity_id`) |
| `findings`, `gaps`, `parents`, `focus`, `max_depth` (6), `max_nodes` (2000) | as before |
| `identity` | `[{source, event_id, logical_id, method, valid_from?, valid_to?}]` from the pipeline |
| `crosswalk_revision` | revision the identity links were resolved with |
| `completeness` | per-source completeness (reconciliation shape), for coverage |
| `cutoff` | evaluation cutoff; default: first finding's comparable cutoff |
| `outbox_entity_types` | default `["outbox"]` |
| `max_context_members` | default 50 |
| `input_truncated` | the caller bounded the evidence (marks the graph truncated) |

Response: `{"graph": {nodes, edges, truncated, cycles, digest, coverage}, "timeline": [...]}`.
`digest` is over nodes and edges only.

## `explain` op

Request: unchanged (`finding`, `graph`, `all_findings`, `incomplete_sources`, `experiments`,
`ai_proposals`). `experiments` keeps the shape `{hypothesis_kind, trial_id, reproduced, profile}`.

Response: `{hypotheses, rejected_ai, impact, divergence, graph_digest}`. `divergence` is `null`
for findings that are not mismatches. `impact` adds `scope` and `linked`.

## `pipeline` op

With `include_events`: `identity` (identity provenance of the returned events). With a focus:
`focus_truncated`, and context events bound to no entity type.

## REST

`GET …/findings/{id}/hypotheses` returns `{hypotheses, rejected_ai, impact, divergence}`. Bundles add
`divergence.json`; `replay.json` adds `identity`, `crosswalk_revision`, `input_truncated`.
