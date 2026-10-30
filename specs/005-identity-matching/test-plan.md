# Test plan — Identity and matching

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-11 | `crates/match/src/lib.rs::composite_key_matches_across_sources`<br>`crates/match/src/lib.rs::crosswalk_versions_and_conflicts`<br>`crates/match/src/lib.rs::leading_zero_ids_are_distinct_entities` |
| SF-FR-12 | `crates/match/src/lib.rs::fuzzy_never_decisive_and_bounded`<br>`crates/match/src/lib.rs::never_merges_distinct_external_ids_from_one_source`<br>`crates/match/src/lib.rs::normalisation_collision_is_ambiguous_not_merged`<br>`examples/ambiguous/run.sh` |
| SF-NFR-02 | `crates/match/src/lib.rs::fuzzy_never_decisive_and_bounded` |
| SF-NFR-07 |  |
| SF-T-11 | `crates/match/src/lib.rs::composite_key_matches_across_sources`<br>`crates/match/src/lib.rs::crosswalk_versions_and_conflicts`<br>`crates/match/src/lib.rs::leading_zero_ids_are_distinct_entities` |
| SF-T-12 | `crates/match/src/lib.rs::normalisation_collision_is_ambiguous_not_merged`<br>`crates/match/src/lib.rs::fuzzy_never_decisive_and_bounded`<br>`crates/match/src/lib.rs::never_merges_distinct_external_ids_from_one_source`<br>`examples/ambiguous/run.sh` |
