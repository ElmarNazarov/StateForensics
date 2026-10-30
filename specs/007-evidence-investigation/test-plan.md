# Test plan — Evidence graph, timeline and hypotheses

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-19 | `apps/web/lib/web.test.ts`<br>`crates/graph/tests/graph.rs::causal_cycle_is_flagged_not_dropped`<br>`crates/graph/tests/graph.rs::edge_kinds_are_separated_and_missing_not_fabricated` |
| SF-FR-20 | `apps/web/lib/web.test.ts`<br>`crates/graph/tests/graph.rs::causal_cycle_is_flagged_not_dropped`<br>`crates/graph/tests/graph.rs::edge_kinds_are_separated_and_missing_not_fabricated`<br>`crates/graph/tests/graph.rs::skewed_clocks_never_create_causation`<br>`crates/graph/tests/graph.rs::timeline_is_partial_order` |
| SF-FR-21 | `ai/tests/test_ai.py`<br>`crates/graph/tests/graph.rs::ai_proposals_are_grounded_and_capped`<br>`crates/graph/tests/graph.rs::mechanism_vs_unknown_vs_experiment`<br>`crates/graph/tests/graph.rs::skewed_clocks_never_create_causation`<br>`crates/graph/tests/graph.rs::timeline_is_partial_order` |
| SF-FR-22 | `ai/tests/test_ai.py`<br>`crates/graph/tests/graph.rs::ai_proposals_are_grounded_and_capped`<br>`crates/graph/tests/graph.rs::mechanism_vs_unknown_vs_experiment` |
| SF-NFR-08 |  |
| SF-T-18 | `crates/graph/tests/graph.rs::edge_kinds_are_separated_and_missing_not_fabricated`<br>`crates/graph/tests/graph.rs::causal_cycle_is_flagged_not_dropped`<br>`apps/web/lib/web.test.ts` |
| SF-T-19 | `crates/graph/tests/graph.rs::skewed_clocks_never_create_causation`<br>`crates/graph/tests/graph.rs::timeline_is_partial_order` |
| SF-T-20 | `crates/graph/tests/graph.rs::mechanism_vs_unknown_vs_experiment`<br>`crates/graph/tests/graph.rs::ai_proposals_are_grounded_and_capped`<br>`ai/tests/test_ai.py` |
| SF-T-21 | `crates/graph/tests/graph.rs::mechanism_vs_unknown_vs_experiment` |
