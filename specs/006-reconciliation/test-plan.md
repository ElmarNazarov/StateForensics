# Test plan — Invariants, completeness and findings

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-14 | `crates/canonical/src/units.rs::no_guessing_without_approved_rate`<br>`crates/diff/tests/reconcile.rs::authority_follows_lifecycle`<br>`crates/diff/tests/reconcile.rs::missing_record_without_applicable_authority_is_unknown_rule`<br>`crates/diff/tests/reconcile.rs::unapproved_rule_is_unknown_rule`<br>`crates/diff/tests/reconcile.rs::unit_mismatch_without_rate_is_unknown` |
| SF-FR-15 | `crates/diff/tests/reconcile.rs::authority_follows_lifecycle`<br>`crates/diff/tests/reconcile.rs::missing_record_without_applicable_authority_is_unknown_rule`<br>`crates/diff/tests/reconcile.rs::unapproved_rule_is_unknown_rule` |
| SF-FR-16 | `crates/diff/tests/reconcile.rs::no_confirmed_on_incomplete`<br>`crates/diff/tests/reconcile.rs::s1_pending_within_window_then_confirmed`<br>`crates/diff/tests/reconcile.rs::source_gap_never_confirms_missing`<br>`examples/late-data/run.sh` |
| SF-FR-17 | `crates/diff/tests/reconcile.rs::deterministic_digest`<br>`crates/engine/tests/dispatch.rs::pipeline_s1_end_to_end` |
| SF-FR-18 | `crates/diff/tests/reconcile.rs::watermark_bounds_comparable_cutoff`<br>`examples/late-data/run.sh` |
| SF-FR-23 | `crates/graph/tests/graph.rs::duplicate_processing_detected_from_fanout`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
| SF-FR-24 | `crates/graph/tests/graph.rs::duplicate_processing_detected_from_fanout`<br>`crates/graph/tests/graph.rs::impact_scope_reports_incompleteness`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
| SF-NFR-05 | `crates/diff/tests/reconcile.rs::deterministic_digest`<br>`crates/match/src/lib.rs::deterministic_digest` |
| SF-NFR-06 |  |
| SF-T-14 | `crates/diff/tests/reconcile.rs::authority_follows_lifecycle`<br>`crates/diff/tests/reconcile.rs::unapproved_rule_is_unknown_rule`<br>`crates/diff/tests/reconcile.rs::missing_record_without_applicable_authority_is_unknown_rule` |
| SF-T-15 | `crates/diff/tests/reconcile.rs::s1_pending_within_window_then_confirmed`<br>`crates/diff/tests/reconcile.rs::source_gap_never_confirms_missing`<br>`crates/diff/tests/reconcile.rs::no_confirmed_on_incomplete`<br>`examples/late-data/run.sh` |
| SF-T-16 | `crates/diff/tests/reconcile.rs::deterministic_digest`<br>`crates/engine/tests/dispatch.rs::pipeline_s1_end_to_end` |
| SF-T-17 | `examples/late-data/run.sh`<br>`crates/diff/tests/reconcile.rs::watermark_bounds_comparable_cutoff` |
| SF-T-22 | `crates/graph/tests/graph.rs::duplicate_processing_detected_from_fanout`<br>`internal/service/s1_test.go::TestS1EndToEnd` |
| SF-T-23 | `crates/graph/tests/graph.rs::impact_scope_reports_incompleteness` |
