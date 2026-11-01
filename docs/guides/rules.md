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
| `INFRA_ERROR` | evaluation failed | no |

## Four-eyes review

A rule set is created as a draft and validated by the engine. A **different** person must
approve it before any reconciliation can use it. Recovery plans and schedules work the
same way. In local personal mode, the single user may approve their own items, and the
audit trail records who did it.
