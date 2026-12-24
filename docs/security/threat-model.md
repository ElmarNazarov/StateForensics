# Security model

## Assets

Source credentials, source records (often personal or commercial data), evidence and
bundles, approvals, the audit trail, API tokens (including the bootstrap and local CLI
tokens) and the bundle signing key.

## Trust boundaries and controls

"Tested by" names only tests that assert the control. *Not tested* means the control
exists in code but no test in this repository exercises it.

| Threat | Control | Tested by |
|---|---|---|
| Writing to or acknowledging on a production source | adapters are read-only by construction; RabbitMQ reads only a mirror queue; SQL reads only approved tables, with no free-form SQL | `TestRabbitRefusesNonMirrorQueue`, `TestSQLRequiresApprovedTablesAndSecret`, `TestSQLLivePostgresReadOnlySnapshot`, `TestSQLLiveMySQLReadOnlySnapshot`, `TestMySQLGrantsDetectWritePrivileges` (CI job `sql-live`), `TestKafkaLiveReadOnlyResume` (CI job `team-profile`) |
| Executing a fix on a live system | no endpoint, CLI command or MCP tool exists; plans run only in the lab | `TestOpenAPICoversEveryRoute` (no `/execute` route), `TestToolSurfaceIsExactAndHasNoDangerousTools` |
| Lab reaching a real system or leaking effects | lab endpoint must be loopback or in `SF_LAB_ALLOW_HOSTS`, must confirm an isolated profile, redirects not followed; outbound effects are mocks and `no_live_side_effects` is a required check | `TestRunnerRefusesNonAllowlistedHosts`, `TestRunnerRequiresIsolationHandshake`, `lab_verdict_requires_every_guard`, `TestCrossProjectLabAttackIsRefused`; the Compose lab network is probed at runtime by `scripts/dev/lab-isolation-check.sh` (CI job `lab-isolation`). the Helm NetworkPolicy is enforced on a multi-node kind cluster with Calico by `scripts/dev/helm-multinode.sh` (CI job `helm-multinode`; not a production cluster) |
| Cross-project access / ID guessing | project-scoped authorization on every call; invisible objects return 404; MCP resources read with the caller's token and accept only opaque ids | `TestAPIAuthProblemsAndIDOR`, `TestAuthorizationMatrix`, `TestSummaryResourcesAreScopedAndRejectUnsafeIDs` |
| Privilege escalation through tokens or membership | a token can only narrow its caller's scopes, projects and lifetime; a scopeless service token mints nothing; owners are protected from admins, the last owner is kept, and owner changes are serialised | `TestIssueTokenCannotExceedCallerToken`, `TestScopelessServiceTokenCannotMintScopes`, `TestServiceTokenScopesAndRevocation`, `TestOwnerProtectedFromAdminsAndLastOwnerKept`, `TestOwnerChangesAreSerialised` |
| Credential exposure | `secretRef` only; env secrets must be `SF_SECRET_<PROJECT>__*` of the source's own project; file secrets only under `$SF_DATA_DIR/secrets/<project-id>/`; refusals and `doctor` name the project's own variable to set; credential-like query parameters in `location` refused; bootstrap token issued once into a 0600 file and never logged | `TestEnvSecretsOnlyAllowlistedPrefix`, `TestEnvSecretsScopedToProject`, `TestValidateSpecScopesEnvSecretToProject`, `TestValidateSpecRejectsPlatformEnvSecret`, `TestValidateSpecRejectsCredentialQuery`, `TestLegacySecretRefsNameTheNewForm`, `TestCreateSourceLegacyEnvAdviceIsAccepted`, `TestDoctorListsSourcesWithLegacySecretRefs`, `TestBootstrapAdminIssuesOnlyOnce`. *Not tested:* that API tokens are stored hashed |
| File sources reading platform state | import root may not be or contain the data directory (servers) or sit inside a reserved entry; reserved entries (`bootstrap-admin.token`, `cli.json`, `keys`, `secrets`, `cas`, `meta`, `tmp`) refused on every read; `SafeJoin` rejects traversal and symlinked directories | `TestCheckImportRootRefusesDataDirOverlap`, `TestOpenDefaultsImportRootToDedicatedDir`, `TestFileSourceRefusesProtectedPaths`, `TestCLITokenFileIsProtected`, `TestSafeJoinRejectsTraversal`, `TestSafeJoinRejectsSymlinkedDirectory` |
| Reading a source before its owner agreed | ingest and discovery need source approval; validation before approval is static | `TestValidateBeforeApprovalReadsNoData`, `TestS1EndToEnd` |
| Malicious files (formula injection, macros, zip bombs, path traversal) | quarantine formulas, refuse macros, ratio and size limits, `SafeJoin` | `TestXLSXFormulaCellsQuarantinedAndMacrosRefused`, `TestCSVQuarantinesMalformedRows`, `TestSafeJoinRejectsTraversal`, `rejects_traversal_and_bombs` |
| Forged or replayed webhooks | HMAC signature, 5-minute timestamp window, replay keys on the signature (and nonce) in the shared metadata store; keys released only when a verified delivery was not ingested | `TestWebhookSignatureReplayAndStale`, `TestAPIWebhookSignatureAndReplay`, `TestWebhookReplayWithFreshNonceRejected`, `TestWebhookReplayAcrossReplicasAndProjectScopedSecrets`, `TestWebhookRetryAfterFailedIngestIsAccepted` |
| Unbounded egress (SSRF) | deny-by-default host allowlist for HTTP, OData, SQL, RabbitMQ and every Kafka broker; redirects and next links re-checked; no `https`→`http` downgrade | `TestHTTPEgressDeniedByDefault`, `TestHTTPRedirectToDisallowedHostRefused`, `TestHTTPRedirectSchemeDowngradeRefused`, `TestHTTPNextLinkSchemeDowngradeRefused`, `TestKafkaDialerEnforcesAllowlist`, `TestSQLAndRabbitHostsMustBeAllowlisted` |
| MCP endpoint exposed on a network | stdio by default; HTTP needs a StateForensics bearer token per caller and TLS off loopback | `TestStreamableHTTPRequiresAValidTokenAndActsAsThatPrincipal`, `TestHTTPRefusesNonLoopbackWithoutTLS` |
| Prompt injection via source data, data leaking to an LLM | AI off by default; only the project's provider; free text removed, values replaced and identifiers tokenized before any model sees them; env allowlist; proposals grounded and capped at `CORRELATED`; every MCP tool result marked untrusted | `ai/tests/test_ai.py` (`test_redaction_removes_values_text_and_pii_but_keeps_citable_structure`, `test_identifiers_are_tokenized_for_phone_card_iban_and_stay_consistent`, `test_system_prompt_marks_case_as_untrusted`), `TestCommandAIForwardsOnlyAllowlistedEnvAndParsesTypedOutput`, `TestCommandAIUsesTheProjectProviderOnly`, `TestSetAIRejectsProviderTheRuntimeDoesNotOffer`, `ai_proposals_are_grounded_and_capped`, `TestEverySuccessfulToolResultIsMarkedUntrusted` |
| Restricted data leaving in a bundle | export needs a reviewer's `export` approval; `pii`/`secret` fields tokenized; leak check over every file and the manifest refuses the export | `TestExportRequiresExportApproval`, `TestExportRefusesExpiredPlan`, `TestExportTokenizesRestrictedFields`, `TestExportRefusesFindingOnRestrictedField`, `TestExportRefusesRestrictedValueInsideIdentifiers`, `TestFindingExportOfNonConfirmedFindingIsUnsupported`, `export_policy` |
| Forged bundle accepted as trusted | the API trusts only the deployment key; a supplied key never makes a bundle trusted; all pods share one signing key | `TestReplayCallerSuppliedKeyIsNotTrusted`, `TestBundleSigningKeyPairMustMatch`, `TestPodsSharingDataDirAgreeOnGeneratedSigningKey`, `roundtrip_and_tamper` |
| Tampered evidence or audit trail | content-addressed storage, signed bundles, hash-chained audit; restore recomputes the chain and archives the replaced one | `TestFSRoundTripAndIntegrity`, `roundtrip_and_tamper`, `TestRestoreRecomputesAuditHashChain`, `TestRestoreRejectsMalformedBackupAsInvalidInput`, `TestRestoreIsAuditedAndArchivesReplacedChain` |
| Self-approval | four-eyes on rules and plans; local personal mode allowed only on a file store and audited; local mode refuses a team database; approvals re-checked when a rehearsal runs | `TestS1EndToEnd` (rule and plan author denied), `TestLocalModeRefusesTeamDatabase`, `TestRehearsalRechecksApprovalAtRunTime`, `TestRehearsalRefusesExpiredPlan`. *Not tested:* self-approval of a schedule |
| Schedules running under stale authority | each run re-checks rule approval and the creator's and approver's current permissions | `TestSchedulesRunOnlyApprovedRulesUnderCurrentAuthority` |
| Concurrent writers corrupting state | exclusive lock on the file store; per-execution job leases | `TestFileStoreDirectoryIsExclusive`, `TestLocalMCPCoexistsWithCLI`, `TestJobLeaseIsPerExecution`, `TestJobLostLeaseDoesNotOverwriteNewOwner` |

## Out of scope / residual risk

- Hardening of the host, database and object store is the operator's job.
- The lab fixture is synthetic. Its fidelity to a real system is stated as a limitation in
  every plan and bundle.
- The audit chain is unkeyed; someone who can write a backup can recompute it. A cut tail is
  visible only through the `ops.restore` audit event.
- Audit events are never deleted (`audit_days` is not enforced).
- No SBOM, licence scan or external penetration test has been done yet (SF-NFR-21).
- See [known limits](../guides/known-limits.md) for every open item.
