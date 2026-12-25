# Test plan — Projects, roles and isolation

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Status | Tests and evidence |
|---|---|---|
| SF-FR-01 | verified | `internal/api/api_test.go::TestAPIAuthProblemsAndIDOR`<br>`internal/auth/auth_test.go::TestAuthorizationMatrix`<br>`internal/auth/auth_test.go::TestServiceTokenScopesAndRevocation`<br>`internal/service/authz_test.go::TestOwnerProtectedFromAdminsAndLastOwnerKept`<br>`internal/service/authz_test.go::TestOwnerChangesAreSerialised`<br>`internal/service/authz_test.go::TestScopelessServiceTokenCannotMintScopes`<br>`internal/service/authz_test.go::TestIssueTokenCannotExceedCallerToken` |
| SF-NFR-14 | verified | `internal/api/api_test.go::TestAPIAuthProblemsAndIDOR`<br>`internal/runtime/runtime_test.go::TestCommandAIForwardsOnlyAllowlistedEnvAndParsesTypedOutput`<br>`internal/sources/secrets_test.go::TestEnvSecretsScopedToProject`<br>`internal/service/secrets_test.go::TestValidateSpecScopesEnvSecretToProject`<br>`internal/runtime/runtime_test.go::TestCommandAIUsesTheProjectProviderOnly`<br>`internal/auth/auth_test.go::TestAuthorizationMatrix`<br>`ai/tests/test_ai.py::test_identifiers_are_tokenized_for_phone_card_iban_and_stay_consistent`<br>`internal/api/canary_test.go::TestCanarySecretNeverLeaves` |
| SF-NFR-15 | verified: Audit retention is enforced behind a checkpoint signed with the deployment key; the hash chain itself is unkeyed, so a cut tail shows only in the ops.restore event. | `internal/auth/auth_test.go::TestServiceTokenScopesAndRevocation`<br>`crates/artifact/src/bundle.rs::export_policy`<br>`internal/service/retention_test.go::TestRetentionPurgesOnlySupersededHistory`<br>`internal/service/retention_test.go::TestLegacyRetentionGapNeedsFreshCompleteRead`<br>`internal/service/retention_test.go::TestSharedCASObjectSurvivesOtherProjects`<br>`internal/service/retention_test.go::TestRetentionPurgeNeverCreatesConfirmedMismatch`<br>`internal/storage/store_test.go::TestRestoreRecomputesAuditHashChain`<br>`internal/service/backup_test.go::TestRestoreIsAuditedAndArchivesReplacedChain`<br>`internal/service/classification_test.go::TestExportTokenizesRestrictedFields`<br>`internal/service/classification_test.go::TestExportRefusesRestrictedValueInsideIdentifiers`<br>`internal/service/retention_test.go::TestRetentionHorizonIsFirstKeptEventNotNewest`<br>`internal/service/retention_test.go::TestRetentionHorizonWithRepeatedSQLSnapshots`<br>`internal/service/retention_test.go::TestLegacyRetentionGapOnStreamNeedsResnapshotAfterGap`<br>`internal/service/bundle_internal_test.go::TestLeakIgnoresStructuralTokens`<br>`internal/service/lifecycle_test.go::TestAuditRetentionPrunesBehindSignedCheckpoint` |
| SF-T-01 | verified | `internal/auth/auth_test.go::TestAuthorizationMatrix`<br>`internal/auth/auth_test.go::TestServiceTokenScopesAndRevocation`<br>`internal/api/api_test.go::TestAPIAuthProblemsAndIDOR`<br>`internal/service/authz_test.go::TestIssueTokenCannotExceedCallerToken`<br>`internal/service/authz_test.go::TestScopelessServiceTokenCannotMintScopes` |

## Access and security (added tests)

| Requirement | Tests |
|---|---|
| SF-FR-01 | `internal/auth/auth_test.go::TestGlobalAdminHasNoImplicitProjectAccessAndExpiredGrantsNothing`<br>`internal/auth/auth_test.go::TestPolicyOverridesStayWithinBounds`<br>`internal/auth/auth_test.go::TestSourceRestrictedPrincipalOnlyIngests`<br>`internal/service/access_test.go::TestProjectPolicyIsVersionedHashedAndOwnerOnly`<br>`internal/service/access_test.go::TestSelfApprovalFollowsPolicyWithinDeploymentBound`<br>`internal/service/access_test.go::TestOwnerOnlyDecisionsAreNotDelegatedToAdmins`<br>`internal/service/access_test.go::TestGlobalAdminBreakGlassIsExplicitExpiringAndAudited`<br>`internal/service/access_test.go::TestTokenScopesAndSourceRestrictions`<br>`internal/service/access_test.go::TestOpsViewsAreScopedToProjectOperators`<br>`internal/service/access_lab_test.go::TestPolicyChangeMakesPlanApprovalsStale`<br>`internal/api/access_test.go::TestAPIOpsViewsScopedToProjectOperators` |
| SF-NFR-15 | `internal/auth/auth_test.go::TestRevocationCascadesToMintedCredentials`<br>`internal/auth/auth_test.go::TestSessionAndBearerCredentialsAreSeparate`<br>`internal/service/access_test.go::TestTokensAreListedAndRevokedImmediately`<br>`internal/service/access_test.go::TestBrowserSessionsAreShortLivedNarrowAndNeverAdmin`<br>`internal/api/access_test.go::TestAPIRevokedTokenIsRefusedAtOnce`<br>`internal/api/access_test.go::TestAPIBrowserSessionCookieAndCSRF`<br>`internal/auth/session_test.go::TestCSRFValidAcceptsOnlyTheSessionToken`<br>`internal/api/access_test.go::TestAPISessionCookieIsSecureBehindTLS`<br>`internal/mcpserver/transport_test.go::TestStreamableHTTPRefusesARevokedToken`<br>`cmd/cli/token_test.go::TestCLITokenListAndRevoke`<br>`sdk/python/tests/test_client.py::test_tokens_list_issue_and_revoke`<br>`sdk/typescript/test/client.test.ts::tokens: list, issue narrowed and revoke`<br>`apps/web/lib/web.test.ts::browser session: token used once, cookie credentials, CSRF on writes only` |
| SF-T-01 | `internal/api/access_test.go::TestAPIIDORSubstitutingAnotherProjectsIDs`<br>`internal/service/access_test.go::TestJobResultsNeedEvidenceRead`<br>`internal/service/access_test.go::TestListJobsAppliesJobReadRules`<br>`internal/service/access_lab_test.go::TestCrossProjectLabAttackIsRefused` |
| SF-FR-39 (OIDC part) | `internal/auth/oidc_test.go::TestOIDCVerifiesIssuerAudienceExpiryAndNamespacesSubjects`<br>`internal/auth/oidc_test.go::TestOIDCEmailClaimRequiresVerifiedEmail` |
| SF-NFR-13 (TLS, secrets) | `cmd/api/listen_test.go::TestAPIRefusesNonLoopbackPlaintextListener`<br>`cmd/api/listen_test.go::TestAPIServesTLSWithConfiguredCertificate`<br>`internal/sources/vault_test.go::TestVaultSecretsResolveUnderProjectPrefix`<br>`internal/sources/vault_test.go::TestVaultTokenFileRotationAndErrorsCarryNoSecrets`<br>`internal/sources/vault_test.go::TestVaultConfigurationIsValidated` |
| SF-T-33 (cross-project lab) | `internal/service/access_lab_test.go::TestCrossProjectLabAttackIsRefused` |

Measured vs planned: the tests above are run by `just verify` and CI; no performance target
is claimed here.

## Canary leak test (SF-NFR-14)

`TestCanarySecretNeverLeaves` seeds a random synthetic canary as the bearer credential of a
REST source (`env://SF_SECRET_<PROJECT>__ERP_TOKEN`), checks that the source was actually
read with it, runs the S1 flow over the REST API (onboarding, ingest, reconciliation,
AI-assisted investigation with a recording provider, lab rehearsal, signed export) and a
refused read after rotation, then asserts that neither the canary nor its base64 forms
appear in any API response (bodies and headers), the debug-level logs, `/metrics`, the AI
requests, the bundle (raw and every decompressed entry) or any file under the data
directory. The secret reference itself is expected in responses; only the value is secret.

## Authorization hardening (added tests)

| Requirement | Tests |
|---|---|
| SF-FR-01 | `internal/service/authz_hardening_test.go::TestAdminTokensForMembersAreBreakGlassImpersonation`<br>`internal/service/authz_hardening_test.go::TestTokenMintingDoesNotRevealOtherProjectsSources`<br>`internal/service/authz_hardening_test.go::TestSourceRestrictedTokenCannotReadOtherSourcesMetadata`<br>`internal/service/authz_hardening_test.go::TestReconciliationSummariesNeedEvidenceRead`<br>`internal/service/authz_hardening_test.go::TestSourceErrorTextOnlyForEvidenceReaders`<br>`internal/api/hardening_test.go::TestAPIAdminTokenForMemberNeedsReason`<br>`internal/api/hardening_test.go::TestStreamsEndWhenTheTokenIsRevoked` |
| SF-T-01 | `internal/service/authz_hardening_test.go::TestAdminTokensForMembersAreBreakGlassImpersonation`<br>`internal/service/authz_hardening_test.go::TestSourceRestrictedTokenCannotReadOtherSourcesMetadata` |
| SF-NFR-14 | `internal/service/authz_hardening_test.go::TestSourceRestrictedTokenCannotReadOtherSourcesMetadata`<br>`internal/service/authz_hardening_test.go::TestSourceErrorTextOnlyForEvidenceReaders` |
| SF-NFR-15 | `internal/service/authz_hardening_test.go::TestProjectRetentionBoundsAndLegalHold`<br>`internal/api/hardening_test.go::TestStreamsEndWhenTheTokenIsRevoked` |
