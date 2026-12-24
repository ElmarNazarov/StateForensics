# Rules, authority and review

A rule set ([schema](../../schemas/rule/rule-spec.v1.schema.json)) has four parts:

1. **entityTypes**: the logical entity, its key, and how each source maps onto it
   (`fieldMap`).
2. **authorities**: which source is the source of truth for a field, under which
   lifecycle condition (for example ERP `quantity` while `status in [APPROVED]`), with a
   version.
3. **invariants**: typed statements with a window (`lagSeconds`), required sources and a
   severity.
4. Optional **conversions** (approved unit and currency rates), **matching** policy and the
   recovery action **catalog**.

## Changing one part: mappings, authorities and invariants

Each of the three main parts is also a resource of its own, so a reviewer can see and
approve exactly one kind of change. They are stored as rule-set versions: proposing new
invariants creates the next draft version of the named rule set with only its invariants
replaced (mappings and authorities are copied unchanged), validated like any rule set. The
draft runs nothing until a reviewer other than its author approves it.

```sh
stateforensics rules invariants list --ruleset erp-warehouse
stateforensics rules invariants propose --ruleset erp-warehouse --spec invariants.yaml --base-version 3
stateforensics rules invariants approve rs_...        # by a different reviewer
```

The REST routes are `GET|POST /v1/projects/{project}/mappings` (likewise `authorities`
and `invariants`), `GET .../mappings/{ruleset}` and `POST .../mappings/{ruleset}/approve`.
`base_version` refuses the proposal (409) when someone else created a newer version first.

## Validation rules for a rule set

Every object of a rule set is closed: a field the schema does not define (for example a
misspelt `tolerance.sacle`) is refused, never silently ignored. The engine's
`validate_rules` refuses a rule set when:

- an invariant has an empty `requires`;
- an invariant reads a source that is missing from its `requires`. "Reads" covers sources
  named by the statement, the precondition and the expected difference (fields and
  `children` aggregates), and the sources of approved authorities for the fields it
  consults. Only authorities with an open-ended window (no `validTo`) count here; a bounded
  authority's source is added at run time for cutoffs inside its window;
- an authority's `validFrom` or `validTo` is not an instant (see below);
- more than one version of one invariant id is approved. Only the highest approved version
  of an id is evaluated, and its findings form one chain across versions;
- two approved authorities for one `(entityType, field)` can apply at the same instant
  (overlapping validity windows). The one allowed overlap is a lifecycle hand-over: both
  gated on the same lifecycle field of the same source with disjoint `in` states. Two
  lifecycle-gated authorities on different sources or fields are accepted with a warning
  (stored on the rule set), because whether both apply depends on the data; when they do,
  the evaluation is `UNKNOWN_RULE` ("ambiguous authority"), never a pick of the first;
- a lifecycle has no `in` state, or a statement, precondition or expected difference does
  not type-check (unknown operator, wrong arity, unknown field of an expression);
- `tolerance.abs` is negative or not a decimal, or `tolerance.scale` is above 28;
- a `severity` is not one of `low`, `medium`, `high`, `critical`;
- a conversion has a rate that is not positive, `from` equal to `to`, an unparsable or
  empty validity window, or overlaps another approved entry of the same version with a
  different rate;
- a key `normalize` value is not one of `none`, `trim`, `upper`, `lower`, `nfc`,
  `strip-leading-zeros-forbidden`;
- a `negativeControl` does not produce `CONFIRMED_MISMATCH` (below);
- the `matching.fuzzy` policy is enabled without blocking keys or features, uses an unknown
  feature kind or a weight that is not positive, or sets `threshold`/`margin` outside 0..1,
  `maxCandidates` outside 1..1000 or `maxBlockSize` outside 1..100000.

### Tolerance

`within(a, b, tol)` holds when `|a - b| <= tol`, with both operands in one unit (decimals)
or both instants, in which case the tolerance is in seconds (`unit` empty or `s`). An
invariant's `tolerance` applies to its `eq`/`ne` comparisons: `scale` rounds both operands
to that many fractional digits (half to even) before comparing, then `abs` is the largest
difference still equal. The finding reports the exact values, not the rounded ones.

### Negative control

`negativeControl` is a known-bad state the invariant must flag: `{description, at,
sources: {<source>: {<field>: <value>}}}`. `validate_rules` evaluates the invariant on that
one entity at `at` (its window elapsed, every source complete, the invariant treated as
approved). The rule set is refused unless the precondition holds and the result is
`CONFIRMED_MISMATCH`. Use it to prove that a rule cannot pass vacuously.

Completeness and the lag window are computed over every source the invariant reads at the
cutoff, not only over `requires`.

## Authority validity windows

`validFrom` and `validTo` are instants: RFC 3339 (with an offset) or `YYYY-MM-DD`, which
means midnight UTC. They are compared as instants, never as strings. The window is
`validFrom <= cutoff < validTo`. An authority whose bound cannot be parsed is never valid.
At run time only authorities valid at the cutoff are consulted, so the retired source of an
expired authority does not make current results `SOURCE_GAP`. If more than one approved
authority applies to a target field for an entity, the evaluation is `UNKNOWN_RULE` with
the reason `ambiguous authority for <field>: N applicable (<source>@<version>, ...)`;
recovery verdicts then become `NEEDS_REVIEW` (see [recovery lab](recovery-lab.md)).

A finding's signature includes the authority (source and version) its expectation came
from, so a new authority version or a hand-over to another source is a new revision of the
finding, not the same result.

## Conversions

A conversion is an approved rate `{from, to, rate, version, status}` with a validity:
`validFrom` (or `asOf`) inclusive and `validTo` exclusive, compared as instants. A
comparison across units uses the highest approved version valid **at the reconciliation
cutoff**, never a rate that only applies later or earlier. No valid rate, or two valid
entries of that version with different rates, is `UNKNOWN_RULE`; nothing is converted
implicitly.

## Identity

- A logical id is `<entity type>:<part>|<part>...`. Inside a part, `\` and `|` are escaped
  with a backslash, so composite keys never collide.
- A numeric (integer or decimal) key part is the number, without its unit. The source key
  keeps the source text: a canonical spelling keeps the display used before (for example
  `10482 pcs`); a non-canonical spelling such as `007` or `+7` keeps its raw text, so `007`
  and `7` are distinct records that collide in the matcher and become ambiguous.
- An approved crosswalk entry applies only to the entity type named by its logical id
  prefix `<entity type>:`. An entry without the prefix is normalised to `<T>:<id>` when
  exactly one entity type T uses the crosswalk for that source; otherwise it is ignored and
  the record stays unresolved. Rule sets created before this scoping see their logical ids
  change from the bare form to the prefixed form; earlier findings then get a closing or
  stale revision (below). New crosswalk revisions are checked: the logical id must carry
  the prefix, the entity type must be declared by a rule set of the project that maps the
  entry's source (when the project has rule sets), validity bounds must parse and be in
  order, and approved entries must not overlap in validity when they map one
  `(source, namespace, externalId)` to two logical ids, or two external ids of one source
  and namespace to one logical id. The bare-form normalisation above remains for entries
  stored before these checks.
- A child's parent reference is resolved with the parent type's per-source normalisation
  or crosswalk; a numeric parent key matches crosswalk entries by number. When it cannot be
  resolved (no single approved crosswalk entry, or the parent normalises or crosswalks its
  key in another source and has no binding for the child's source), no parent is guessed:
  the matcher reports a conflict of kind `unresolved_parent`.

Unresolved identity blocks absence-based conclusions:

- a missing record from a source that has unmatched or ambiguous records of that entity
  type is `AMBIGUOUS_IDENTITY`, not `CONFIRMED_MISMATCH`. The scope is the pair (entity
  type, source), so one unresolved record makes every missing record of that type in that
  source ambiguous for the run. This is conservative by design;
- a `children` aggregate, or `present`/`absent` over a child type and source, is
  `AMBIGUOUS_IDENTITY` when a child of that type and source has an unresolved parent.

## Cutoffs

A reconciliation has two times ([ADR-0004](../adr/0004-knowledge-time-cutoffs.md)):

- the **cutoff**: the event-time instant whose state is evaluated;
- the **knowledge time** `known_at`: only what StateForensics had recorded by then is used.
  The default is the moment the job starts, which is pinned on the reconciliation. For an
  exact historical re-run, set it to the cutoff
  (`stateforensics reconcile run --cutoff T --known-at T`). It must not be in the future.

Rules:

- An omitted cutoff is set when the job starts, not when it is submitted. A retry with the
  same `Idempotency-Key` and no cutoff returns the same job. Schedules use the run time.
- Events observed after `known_at` are not used.
- Events whose `event_time` is later than cutoff + the source's `time.clockUncertaintyMs` are
  not projected. When every observation of an entity in a source is that late, the entity
  is *unknown at the cutoff* for that source, never absent: results that depend on it are
  `SOURCE_GAP`, including parent aggregates over it and authorities read from it.
- Events without an `event_time` (most snapshot reads) count only from their observed time,
  which is the read time: at a cutoff before the read they are unknown.
- Completeness, watermarks, gaps, gap closures and accepted-loss attestations are taken as
  recorded by `known_at`, from the per-read completeness history. Sources read only by an
  older build have no history and use their current state.
- A complete source is complete only up to its bound: the start of the complete read, or
  the stream watermark. The bound is lowered by the clock uncertainty and
  `time.allowedLateSeconds`. Every rule uses the earliest bound of the sources it reads
  (`min(cutoff, bound)`), so a difference after the bound is `PENDING_WINDOW` and an absence
  after it is `SOURCE_GAP`, never confirmed.
- Rows missing from a complete snapshot are absent only at cutoffs at or after that
  snapshot's ingest time; at earlier cutoffs they are `SOURCE_GAP`. A snapshot read after
  `known_at` gives no absence at all.
- A gap scoped to an entity type (quarantine, ledger conflict) affects only rules that
  read that entity type of the source.
- A cutoff earlier than the retention horizon of an entity type of the source
  (`history_purged_until_by_entity_type`) makes that entity type `gap`, only for rules that
  read it. A horizon of events without an entity type, or a `history_purged_until` recorded
  before horizons were kept per entity type, makes the whole source `gap`.

## Finding lifecycle

Each finding has a stable signature derived from the entity, the invariant, the authority
and the result. A re-run with the same result adds an occurrence (when the evidence
changed); a changed result is a new revision that supersedes the old one, and history is
kept.

What a reconciliation reported is immutable: `GET /reconciliations/{id}/findings` returns
the findings as that run reported them, whatever later runs did; only the chain state
(`superseded`, `superseded_by`, review) reflects later history. A finding record keeps its
first report and notes the latest run that re-reported it (`last_reconciliation_id`).

Revision chains are scoped. Runs of a rule set at the newest cutoff so far continue the
rule set's chain (scope = rule set name). A run at a cutoff earlier than a completed run of
that chain is historical: it gets its own scope (`<name>@<cutoff>`), so it never supersedes
newer findings, and re-running that cutoff continues its own chain.

Each reconciliation records its frozen inputs: the highest ledger sequence and a digest of
the event stream it read, the crosswalk revision, the rule set version, the completeness
snapshot and the snapshot-absence list. Investigation, recovery planning and export of a
finding re-evaluate exactly those inputs, so later ingests or crosswalk revisions do not
change a case. When the frozen stream can no longer be reproduced (for example retention
purged some of its events), the case is `INCONCLUSIVE`. A reconciliation records three
digests: `result_digest` over the evaluated results (independent of finding history),
`lineage_digest` over the reported finding ids and revisions, and `previous_digest` over the
earlier findings it continued.

Findings are listed by `category`, `status`, `rule_id`, `source` (a source the rule reads or
the evidence comes from), `cutoff` (the findings reported at that cutoff) or
`reconciliation_id`; the cursor respects the filters. When an invariant stops applying to an
entity, a `MATCHED` "not applicable" revision closes the earlier finding. When an entity
with an open earlier finding is not evaluated at all in a run (no records at the cutoff,
re-keyed, filtered), it gets a superseding revision: `SOURCE_GAP` if it is unknown at the
cutoff or a source the rule reads is incomplete, `AMBIGUOUS_IDENTITY` if such a source has
unresolved records, otherwise a `MATCHED` closing revision (proven gone from every complete
source). Earlier `MATCHED` findings are left alone.

## Expression language

An expression is JSON: `{"lit": {"t":"dec","v":"10"}}`, `{"field":"reserved","source":"warehouse"}`,
`{"authority":"quantity"}`, `{"children": {...}, "agg": "sum"|"count"}`, or
`{"op": ..., "args": [...]}`.

Operators: `and`, `or`, `not`, `eq`, `ne`, `lt`, `le`, `gt`, `ge`, `within` (third argument
is the tolerance), `in`, `contains`, `present`, `absent`, `sum`, `count` and `transition`.

`list` and `set` values (see [sources](sources.md)) compare structurally: two lists are
equal with the same elements in the same order, two sets with the same elements in any
order (a set is stored in canonical order, duplicates removed). A list never equals a set,
and ordering operators over them are a type error (unknown). `in` with a list or set on the
left is a subset test; `contains(collection, x)` tests membership.

Evaluation is three-valued. A missing value, a unit without an approved rate, or a field
with no applicable authority makes the result *unknown*, never *false*. An unknown never
produces `CONFIRMED_MISMATCH`.

## Categories

| Category | Meaning | Verdict? |
|---|---|---|
| `MATCHED` | invariant holds with complete evidence (not stored as a finding) | yes |
| `CONFIRMED_MISMATCH` | invariant violated after the window, all required sources complete | yes |
| `POSSIBLE_MISMATCH` | violated, but a value is null or the evidence is weaker | no |
| `PENDING_WINDOW` | still inside the allowed lateness / lag | no |
| `SOURCE_GAP` | a required source is incomplete for the cutoff | no |
| `AMBIGUOUS_IDENTITY` | the entity cannot be identified safely | no |
| `UNKNOWN_RULE` | no approved rule, authority or conversion applies | no |
| `EXPECTED_DIFFERENCE` | a declared, approved difference | no |
| `INFRA_ERROR` | evaluation failed, or every incomplete source the result needs failed to read for an infrastructure reason (network, timeout, auth, TLS) | no |

## Four-eyes review

A rule set is created as a draft and validated by the engine. A **different** person must
approve it before any reconciliation can use it. Recovery plans and schedules work the
same way. In local personal mode (CLI without a server, file store), or when the operator
sets `SF_ALLOW_SELF_APPROVAL=true`, a user may approve their own items, and the audit trail
records it. Local mode refuses to open a team database (`SF_DATABASE_URL`); use `--server`
with a token instead. Source approval is not four-eyes.

## Schedules

A schedule runs an approved rule set at a fixed interval (60 s to 31 days) within a run
budget, with the run time as cutoff. Creating one for a rule set that is not approved
returns `APPROVAL_REQUIRED`. A member other than the creator approves it; approval pins the
rule set's content hash and signs the schedule with a deployment HMAC key
(`SF_SCHEDULE_SIGNING_KEY`). Runs execute as the scoped service principal
`svc:schedule:<id>` (this project, reconcile scope only, no source credentials) over data
already ingested, so a schedule never reads a source or writes anywhere.

Before every run the schedule is checked again; if the signature is invalid, the rule set
is no longer approved or its content changed, a source it reads is unapproved or revoked,
the creator lost `reconcile.run` or the approver lost `schedule.approve`, the slot is
skipped without spending budget and a `schedule.skip` audit event records the reason.
Revoking a source suspends every schedule that reads it and cancels their queued runs;
approving the schedule again resumes it. Revoking a schedule cancels its queued runs.

Every run, skipped slot and suspension produces a sanitized alert (scenario S10): status,
severity (`critical` for a failed run or a confirmed mismatch, `warning` for possible
mismatches, incomplete coverage, open gaps or a skipped slot, otherwise `info`), counts
per category, rule ids and versions with their finding counts, and a coverage summary. Alerts
never contain keys, values or free text. StateForensics sends nothing outbound:
`alert_webhook` is refused with `UNSUPPORTED`, and alerts are pulled from
`GET /v1/projects/{project}/alerts` (cursor paginated), its SSE stream
`.../alerts/stream`, or the `sf_schedule_alerts_total` metric (see
[operations](operations.md#health-and-metrics)).
