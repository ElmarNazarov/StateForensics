---
status: verified
---
# 004 Canonical events and semantic normalisation

Status: see `specs/revision-manifest.json`.

## Scope

Typed values, exact decimals, explicit time zones and nulls, approved unit/currency maps, deterministic digests.

## Requirements

- **SF-FR-08** — Canonical event envelope  
  Acceptance: typed source/subject/op/sequence/time/provenance/classification, exact decimal/time parsing
- **SF-FR-13** — Semantic transform  
  Acceptance: money/decimal units/timezones/null/missing/cardinality, reviewed deterministic maps, audit
- **SF-T-08** — Decimal/time/null/leading ID normalization explicit and deterministic (FR08/13)
- **SF-T-13** — unit/currency mismatches with missing mapping rule unknown, no guessed conversion (FR13/14)

## Semantics fixed by this feature

- **Collections (§8.2).** Field types `list` and `set` read a JSON array of scalars whose
  element type is declared in `items`. A list keeps order; a set is stored in canonical
  order (by canonical element key) without duplicates, so equal sets in a different order
  or with repeated elements are the same value. Nested arrays, objects and collection
  elements are quarantined; key fields must be scalar. A list never equals a set.
- **Conversions (SF-FR-13, SF-T-13).** A rate applies only inside its validity
  (`validFrom`/`asOf` inclusive, `validTo` exclusive) at the evaluation cutoff; the highest
  approved valid version wins; two valid entries of that version with different rates are
  ambiguous. No valid approved rate is `UNKNOWN_RULE`, never an implicit conversion.
- **Tolerance.** `tolerance.scale` rounds both operands half-to-even before `eq`/`ne`, then
  `tolerance.abs` applies; reported values stay exact.

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (CONTRIBUTING.md hard rules).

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
