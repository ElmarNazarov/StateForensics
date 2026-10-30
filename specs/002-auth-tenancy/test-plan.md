# Test plan — Projects, roles and isolation

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-01 | `internal/api/api_test.go::TestAPIAuthProblemsAndIDOR`<br>`internal/auth/auth_test.go::TestAuthorizationMatrix`<br>`internal/auth/auth_test.go::TestServiceTokenScopesAndRevocation` |
| SF-NFR-14 | `internal/api/api_test.go::TestAPIAuthProblemsAndIDOR`<br>`internal/runtime/runtime_test.go::TestCommandAIForwardsOnlyAllowlistedEnvAndParsesTypedOutput` |
| SF-NFR-15 | `internal/auth/auth_test.go::TestServiceTokenScopesAndRevocation`<br>`crates/artifact/src/bundle.rs::export_policy` |
| SF-T-01 | `internal/auth/auth_test.go::TestAuthorizationMatrix`<br>`internal/auth/auth_test.go::TestServiceTokenScopesAndRevocation`<br>`internal/api/api_test.go::TestAPIAuthProblemsAndIDOR` |
