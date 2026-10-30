# 004 Canonical events and semantic normalisation

Status: see `docs/specifications/traceability.yaml`.

## Scope

Typed values, exact decimals, explicit time zones and nulls, approved unit/currency maps, deterministic digests.

## Requirements

- **SF-FR-08** — Canonical event envelope  
  Acceptance: typed source/subject/op/sequence/time/provenance/classification, exact decimal/time parsing
- **SF-FR-13** — Semantic transform  
  Acceptance: money/decimal units/timezones/null/missing/cardinality, reviewed deterministic maps, audit
- **SF-T-08** — Decimal/time/null/leading ID normalization explicit and deterministic (FR08/13)
- **SF-T-13** — unit/currency mismatches with missing mapping rule unknown, no guessed conversion (FR13/14)

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).
