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

## D-006-8 A quarantined record of an entity makes that entity's state unknown

A record that cannot be accepted (undeclared column, invalid non-key value, offset or event id
conflict) still names its entity when its key fields normalise. `normalize` returns that
identity with the quarantine (an event with the key fields only, salted like the source's
accepted events); the control plane stores it on the quarantine record and passes the open
ones (recorded by the knowledge time, not reprocessed, batch gap still affecting the cutoff) to
the pipeline as `quarantined`. A matched entity with such a record at or before the cutoff gets
the source in `unknown_at_cutoff[...].quarantined`, and every rule reading that source (or
aggregating that child source) yields `SOURCE_GAP` before any comparison (§8.3:
completeness before comparison). An older accepted value that agrees is therefore never
`MATCHED`; other entities of the source keep their result. Records whose key does not
normalise identify no entity and leave only the source-level quarantine gap. The identity list
is pinned on the reconciliation (`quarantined_artifact`) so a case is rebuilt from it.

*Why:* the unseen-failure holdout (`docs/bench/unseen-holdout.md`, U-04, U-16) showed a newer
record quarantined while the older, agreeing record still produced `MATCHED`: a false green.

## D-006-9 Approved conversions apply to either operand, never inverted

`align` converts the right operand into the left operand's unit with an approved rate; when no
approved rate exists that way it converts the left operand into the right operand's unit. A
rate is only applied in its approved direction (no inverse or derived rates, SF-FR-13). A
`tolerance.abs` (non-zero) or `tolerance.scale` is stated in the left operand's unit, so after
the left operand was converted the comparison is undefined and yields `UNKNOWN_RULE` (a
`within` tolerance that names the comparison unit still applies).

*Why:* the unseen-failure holdout (U-10) had an approved EUR_cent → EUR rate on the observed
(left) side; only the right operand was ever converted, so the case stayed `UNKNOWN_RULE`.

## D-006-10 State follows the declared offset order (verified)

Within one partition whose events all carry numeric offsets, the projection applies events in
offset order, not by event time (`project_events`, `order_basis: "offset"`). The holdout note
on U-04 ("orders state by event time") did not reproduce: the replayed record there was
quarantined, so it never reached the projection. A regression test with an accepted replay at a
later offset and an older event time pins the behaviour.

## D-006-11 Completeness is decided before any precondition or statement verdict

A precondition that is false, a statement that holds and an expected difference are verdicts
like a violation: each needs complete, comparable sources. With a coverage gap (gap, partial,
stale, unknown) the result is `SOURCE_GAP`, inside the allowed lag it is `PENDING_WINDOW`;
never `MATCHED` or "not applicable" (§8.3: identity, rule approval, completeness and window
come before the comparison).

*Why:* an independent review found agreeing values reported `MATCHED` from a gapped source,
and a false precondition closing a finding that the gap could still change.

## D-006-12 Transition rules need an offset-ordered change history

`transition` reads consecutive states. Only a history ordered by change-feed offsets in one
partition (`order_basis: "offset"`) shows them; a history of snapshots (`"sampled"`) or one
ordered by event time (`"time"`) can hide or reorder states, so a transition that would
violate is `UNKNOWN_RULE`, never `CONFIRMED_MISMATCH`. `validate_rules` refuses `in` without
`set` and `transition` without `allowed`; decimal overflow in a rule is `UNKNOWN_RULE` for
the entity, never a panic.

## D-006-13 Changes inside each other's clock uncertainty have no order

Changes of one entity ordered only by time (several partitions, or rows without offsets)
whose event times are within the sum of their clock uncertainties are incomparable (§8.1).
When they disagree on a field, the field's latest value is unknown (`unordered` on the
source state): a rule reading it is `SOURCE_GAP`, never `MATCHED` or `CONFIRMED_MISMATCH`.
Changes further apart than the uncertainty stay ordered by time; changes in one partition
stay ordered by offset.

## D-006-14 File and snapshot rows are ordered by event time

A file's row number and a snapshot read's row position are positions, not a change sequence
(§8.1: some sources have no offsets). Rows of one entity that all carry event times are
ordered by event time; without event times the row order is kept.

## D-006-15 An offset gap blocks the entities whose last change precedes it

An offset gap (lost or retained-away offsets, or a change missing inside a CDC transaction)
can hide a later change of any entity whose last observed change in that partition precedes
the gap. The completeness passed to the engine lists such gaps (`offset_gaps`) and the
source's completeness apart from them (`beyond_gaps`). An entity with an observed change at
or after the end of every gap of each gapped partition is read with `beyond_gaps`; any other
entity, a missing record, a child aggregate, or a source with any other kind of gap stays
`SOURCE_GAP`.

*Why (D-006-13..15):* the second blind holdout (`docs/bench/unseen-holdout-v2.md`, V-02, V-07,
V-08, V-13, V-28) found definitive verdicts that the inputs could not support.

## D-006-16 Declared offset order is kept when event time disagrees (V-06)

V-06 orders an invoice by offsets in one partition while event times disagree; its truth is
labelled not knowable from the inputs. The spec (§8.1) orders by explicit offset before time,
so the engine keeps the offset order (D-006-10). The outcome is spec-consistent and is not
changed.

## D-006-17 Labelled suite v2: a partly read feed is SOURCE_GAP for every entity that needs it

Owner decision 2026-12-24, executed on the owner's instruction. In the generated labelled
benchmark (`benchmarks/sfbench`), the truth label of the `partial_feed` variant follows §8.3:
with a known source incomplete the result is `SOURCE_GAP` before any comparison, so the records
of that case whose present values agree are `SOURCE_GAP`, not `MATCHED` (consistent with
D-006-11). The change is a new suite version, `labelled/v2`, with its own lock
(`benchmarks/labelled-v2-holdout.lock`, `sha256:a1e97222…094d1`) and artifact prefix
`sfbench-labelled-v2-`; it is the default of `sfbench` and `just bench`. The original suite
`labelled/v1` and `benchmarks/holdout.lock` (`sha256:1dde8045…36b1`) are unchanged and stay
runnable (`-suite labelled-v1`, `just bench-v1`) as historical evidence; `sfbench -lock` now
refuses to overwrite an existing lock.

Only the labels of the 7 `partial_feed` cases change (5 public, 2 holdout; 21 agreeing
records). Inputs, seeds, case ids and all other labels are identical
(`labelled_versions_test.go`). The other variants were reviewed against §8.3 and keep their
labels: `unknown_feed` (undeclared completeness) is already `SOURCE_GAP`, `pending` is
`PENDING_WINDOW`, `key_collision` is `AMBIGUOUS_IDENTITY` (its background records resolve and
stay `MATCHED`), `unit_mismatch` without an approved conversion is `UNKNOWN_RULE`, and the
exact, tolerance, expected-difference, cause and recovery variants read complete sources.

Measured 2026-12-24 with the same engine build (`benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z` and
`sfbench-all-20261224T181505Z`): exact category agreement 100.0% (104/104; holdout 24/24) on v2 against 93.3%
(97/104; holdout 22/24) on v1; `MATCHED` recall 1.000 against 0.930; confirmed-mismatch
precision and recall 1.000 and 0 false `CONFIRMED` on both.

*Why:* after D-006-11 the engine returns `SOURCE_GAP` for these records, as §8.3 requires; the v1
label was the only source of the 93.3%.
