# Test plan — Canonical events and semantic normalisation

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-08 | `crates/canonical/src/normalize.rs::decimal_parse_is_exact`<br>`crates/canonical/src/normalize.rs::dst_ambiguity_rejected_by_default_and_gap_always`<br>`crates/canonical/src/normalize.rs::ids_keep_leading_zeros`<br>`crates/canonical/src/normalize.rs::normalization_is_deterministic`<br>`crates/canonical/src/normalize.rs::null_tokens_and_absent` |
| SF-FR-13 | `crates/canonical/src/normalize.rs::decimal_parse_is_exact`<br>`crates/canonical/src/normalize.rs::dst_ambiguity_rejected_by_default_and_gap_always`<br>`crates/canonical/src/normalize.rs::ids_keep_leading_zeros`<br>`crates/canonical/src/normalize.rs::normalization_is_deterministic`<br>`crates/canonical/src/normalize.rs::null_tokens_and_absent`<br>`crates/canonical/src/units.rs::no_guessing_without_approved_rate`<br>`crates/diff/tests/reconcile.rs::unit_mismatch_without_rate_is_unknown` |
| SF-T-08 | `crates/canonical/src/normalize.rs::decimal_parse_is_exact`<br>`crates/canonical/src/normalize.rs::ids_keep_leading_zeros`<br>`crates/canonical/src/normalize.rs::dst_ambiguity_rejected_by_default_and_gap_always`<br>`crates/canonical/src/normalize.rs::null_tokens_and_absent`<br>`crates/canonical/src/normalize.rs::normalization_is_deterministic` |
| SF-T-13 | `crates/canonical/src/units.rs::no_guessing_without_approved_rate`<br>`crates/diff/tests/reconcile.rs::unit_mismatch_without_rate_is_unknown` |
