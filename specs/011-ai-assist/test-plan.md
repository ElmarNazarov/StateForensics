# Test plan — Optional AI assistance

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Status | Tests and evidence |
|---|---|---|
| SF-FR-36 | verified | `ai/tests/test_ai.py::test_off_is_default_and_returns_nothing`<br>`ai/tests/test_ai.py::test_external_provider_not_configured_by_operator_is_refused`<br>`ai/tests/test_ai.py::test_redaction_removes_values_text_and_pii_but_keeps_citable_structure`<br>`ai/tests/test_ai.py::test_identifiers_are_tokenized_for_phone_card_iban_and_stay_consistent`<br>`ai/tests/test_ai.py::test_tokenized_refs_are_mapped_back_to_real_node_ids_locally`<br>`ai/tests/test_ai.py::test_invalid_or_overreaching_proposals_are_rejected`<br>`crates/graph/tests/graph.rs::ai_proposals_are_grounded_and_capped`<br>`internal/runtime/runtime_test.go::TestCommandAIForwardsOnlyAllowlistedEnvAndParsesTypedOutput`<br>`internal/runtime/runtime_test.go::TestCommandAIUsesTheProjectProviderOnly`<br>`internal/service/authz_test.go::TestSetAIRejectsProviderTheRuntimeDoesNotOffer` |

## Review regression tests

| Requirement | Tests |
|---|---|
| SF-FR-36 | `ai/tests/test_ai.py::test_free_text_node_ids_are_tokenized_before_the_model_sees_them`<br>`internal/runtime/runtime_test.go::TestCommandAIPassesOnRejections`<br>`internal/service/investigate_audit_test.go::TestInvestigationKeepsAIRejectionsFromEveryLayer` |
