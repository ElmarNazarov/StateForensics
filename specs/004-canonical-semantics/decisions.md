# Decisions — Canonical events and semantic normalisation

Feature-level decisions. Project-wide decisions are ADRs in `docs/adr/`.

## D-004-1 Collections are typed, scalar-element JSON arrays

`list` and `set` fields read a JSON array whose elements follow the declared `items` scalar
type (unit, scale and null tokens apply per element). Elements keep their exact text
(numbers are not parsed as floats). A set is stored sorted by `Value::canonical_key` and
deduplicated, so its digest and equality do not depend on source order; set comparison also
compares canonical keys, so a set literal written out of order is the same set. A list keeps
order. Nested collections, objects and arrays of arrays are refused (quarantined) rather
than flattened to text. Key fields must be scalar.

*Why:* §8.2 requires sets and lists to follow the contract; comparing the JSON text made
`["a","b"]` and `["b","a"]` a mismatch.

## D-004-2 Conversion rates have validity and are evaluated at the cutoff

A conversion carries `validFrom` (or `asOf`) inclusive and `validTo` exclusive. The engine
selects, at the reconciliation cutoff, the highest approved version whose window contains
the cutoff. Two valid entries of that version with different rates are ambiguous
(`UNKNOWN_RULE`). Unparsable bounds are never valid. Without an evaluation instant only
unbounded entries qualify. `validate_rules` refuses non-positive rates, `from == to`,
unparsable or empty windows and overlapping approved entries of one version with different
rates.

*Why:* using the latest approved rate regardless of its validity converted historical
values at a rate that did not apply then.

## D-004-3 Tolerance scale rounds half to even before comparing

`tolerance.scale` (0..28) rounds both operands of `eq`/`ne` with banker's rounding, then
`tolerance.abs` (non-negative) is the largest difference still equal. Findings report the
exact values. Out-of-range values are refused by `validate_rules` and, if they reach
evaluation, give `UNKNOWN_RULE`.

## D-004-4 Decimals are parsed exactly or refused

Every decimal (source values, rule constants, tolerances, conversion rates, JSON values read
by the engine) is parsed exactly: a value with more significant digits than the 28-digit
precision, or out of range, is `InvalidDecimal` / `InvalidRate` (quarantine) or refused by
`validate_rules`, never rounded. Trailing fraction zeros are dropped only when that makes the
value fit. The scale check runs on the exact value.
