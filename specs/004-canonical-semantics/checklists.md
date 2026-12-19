# Checklists — Canonical events and semantic normalisation

Requirement-quality and review checklist for changes in this feature.

## Semantics

- [x] No implicit conversion: a unit or currency difference without a valid approved rate is
      `UNKNOWN_RULE` (SF-T-13).
- [x] Rates are chosen by validity at the cutoff, not by wall-clock time.
- [x] Decimals are exact (no float parsing); equality agrees with the canonical key.
- [x] Sets compare without order or duplicates; lists keep order; list vs set is a type error.
- [x] Leading-zero ids and null/absent stay distinct (SF-T-08).

## Contracts

- [x] Every field the source and rule schemas accept has semantics or is refused.
- [x] Schema, Go validation and engine normaliser agree on the field types.
- [x] Property tests cover conversion, set normalisation and value equality.
