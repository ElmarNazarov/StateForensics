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

## Validation rules for a rule set

The engine's `validate_rules` refuses a rule set when:

- an invariant has an empty `requires`;
- an invariant reads a source that is missing from its `requires`. "Reads" covers sources
  named by the statement, the precondition and the expected difference (fields and
  `children` aggregates), and the sources of approved authorities for the fields it
  consults. Only authorities with an open-ended window (no `validTo`) count here; a bounded
  authority's source is added at run time for cutoffs inside its window;
- an authority's `validFrom` or `validTo` is not an instant (see below);
- more than one version of one invariant id is approved. Only the highest approved version
  of an id is evaluated, and its findings form one chain across versions.

Completeness and the lag window are computed over every source the invariant reads at the
cutoff, not only over `requires`.

## Authority validity windows

`validFrom` and `validTo` are instants: RFC 3339 (with an offset) or `YYYY-MM-DD`, which
means midnight UTC. They are compared as instants, never as strings. The window is
`validFrom <= cutoff < validTo`. An authority whose bound cannot be parsed is never valid.
At run time only authorities valid at the cutoff are consulted, so the retired source of an
expired authority does not make current results `SOURCE_GAP`. If more than one approved
authority applies to a target field, the authority is ambiguous; recovery verdicts then
become `NEEDS_REVIEW` (see [recovery lab](recovery-lab.md)).

## Identity

- A logical id is `<entity type>:<part>|<part>...`. Inside a part, `\` and `|` are escaped
  with a backslash, so composite keys never collide.
- A numeric (integer or decimal) key part is the number, without its unit. The source key
  keeps the source text: a canonical spelling keeps the value display with its unit (for example
  `10482 pcs`); a non-canonical spelling such as `007` or `+7` keeps its raw text, so `007`
  and `7` are distinct records that collide in the matcher and become ambiguous.
- An approved crosswalk entry applies only to the entity type named by its logical id
  prefix `<entity type>:`. An entry without the prefix is normalised to `<T>:<id>` when
  exactly one entity type T uses the crosswalk for that source; otherwise it is ignored and
  the record stays unresolved. `ReviseCrosswalk` and the crosswalk schema do not yet check
  the prefix.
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

Each finding has a stable signature derived from the entity, the invariant and the result.
A re-run with the same result adds an occurrence; a changed result is a new revision that
supersedes the old one, and history is kept. When an invariant stops applying to an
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
is the tolerance), `in`, `present`, `absent`, `sum`, `count` and `transition`.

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
budget, under its approver's authority, with the run time as cutoff. Creating one for a rule
set that is not approved returns `APPROVAL_REQUIRED`. `alert_webhook` is refused with
`UNSUPPORTED`: no alert delivery exists, and results are read from findings and the audit
trail. Before every run the schedule is checked again; if the rule set is no longer
approved, the creator lost `reconcile.run` or the approver lost `schedule.approve`, the run
is skipped without spending budget and a `schedule.skip` audit event records the reason.
