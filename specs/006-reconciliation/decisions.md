# Decisions — Invariants, completeness and findings

Feature-level decisions. Project-wide decisions are ADRs in `docs/adr/`.

## D-006-1 Ambiguous authority is detected, never resolved by order

`validate_rules` refuses two approved authorities of one `(entityType, field)` whose
validity windows overlap, unless both are gated on the same lifecycle field of the same
source with disjoint `in` states (a hand-over). Lifecycle gates on different sources or
fields cannot be proven disjoint statically: they are accepted with a warning stored on the
rule set. At evaluation, more than one applicable authority for an entity is
`UNKNOWN_RULE` with the applicable `source@version` list; the first match is never taken.

## D-006-2 The finding signature covers the authority

The signature hashes entity type, logical id, rule id and version, category, mismatch class,
lag, required sources and the authority (source, version) the expectation came from. A new
authority version or a hand-over is a new revision. The stale-closure signature (entity not
evaluated) is unchanged.

## D-006-3 Finding chains are scoped

Finding keys are `sha256(scope, logical id, rule id)` (the legacy unscoped key is kept for
an empty scope, used by direct engine calls). The service uses the rule set name as scope.
A run whose cutoff is earlier than a completed run of that scope is historical and uses
`<name>@<cutoff>`, so it neither supersedes newer findings nor is superseded by them. An
earlier finding passed from another scope (or the legacy unscoped heads of the same rule
ids, on the first scoped live run) is re-keyed: a new revision that records what it
supersedes.

## D-006-4 Reports are immutable; occurrences are stored per run

Each run writes one `finding_occurrence` per reported finding (id `<reconciliation>:<finding
id>`), created once. The revision record (`finding`) is created once with the first report;
a later re-report only updates `latest` (the body the next run continues from) and
`last_reconciliation_id`. Listing by reconciliation or cutoff reads occurrences, so the
report of an earlier run never changes; chain state (`superseded`, review) comes from the
revision record.

## D-006-5 Cases are pinned to the reconciliation's inputs

A reconciliation records `ledger_seq` (highest ledger sequence streamed), `events_digest`
(sha256 of the streamed bytes), `crosswalk_revision`, the rule set version, the completeness
snapshot and a CAS artifact of the snapshot-absence list. `loadCase` (investigation,
planning, rehearsal guard, export) re-streams the ledger up to `ledger_seq`, requires the
same digest, uses the pinned crosswalk revision, completeness and absence list. A mismatch
(for example after a retention purge) or a run recorded before pinning is
`INCONCLUSIVE` (409). An explicit cutoff (current-state verification) still uses current
inputs.

## D-006-6 Result digest and lineage are separate

`result_digest` hashes the evaluated outcomes (entity, rule id and version, signature,
category), not finding ids, revisions or emission choices: the same inputs give the same
digest whatever the stored history. `lineage_digest` covers reported finding ids and
revisions; `previous_digest` the earlier findings passed in.

## D-006-7 Rule documents are closed

All rule-set objects use `deny_unknown_fields`, in the engine and the JSON Schema.
`negativeControl` is `{description, at, sources}`; `validate_rules` evaluates it as one
entity at `at` with the window elapsed and all sources complete, and requires the
precondition to hold and the result to be `CONFIRMED_MISMATCH`.
