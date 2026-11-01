# Security model

## Assets

Source credentials, source records (often personal or commercial data), evidence and
bundles, approvals, the audit trail and the bundle signing key.

## Trust boundaries and controls

| Threat | Control | Tested by |
|---|---|---|
| Writing to or acknowledging on a production source | adapters are read-only by construction; no group commits; SQL in `READ ONLY` transactions; no write path anywhere | `internal/sources/sources_test.go`, `internal/mcpserver` tool-set test |
| Executing a fix on a live system | no endpoint, CLI command or MCP tool exists; plans run only in the lab | `TestOpenAPICoversEveryRoute` (no `/execute`), MCP exact tool set |
| Lab leaking effects | outbound effects recorded as mocks; `no_live_side_effects` check; lab network without egress (Compose `internal`, Helm NetworkPolicy) | `crates/plan/tests/plan.rs`, benchmark |
| Cross-project access / ID guessing | project-scoped authorization on every call; invisible objects return 404 | `TestAPIAuthProblemsAndIDOR`, `TestAuthorizationMatrix` |
| Credential exposure | `secretRef` only; tokens stored hashed and shown once; bootstrap token in a 0600 file, never logged | `TestServiceTokenScopesAndRevocation`, `TestSQLRequiresApprovedTablesAndSecret` |
| Malicious files (formula injection, macros, zip bombs, path traversal) | quarantine formulas, refuse macros, ratio and size limits, `SafeJoin` | `TestXLSXFormulaCellsQuarantinedAndMacrosRefused`, `TestSafeJoinRejectsTraversal`, `rejects_traversal_and_bombs` |
| Forged or replayed webhooks | HMAC signature, timestamp window, nonce store | `TestWebhookSignatureReplayAndStale` |
| Unbounded egress (SSRF) | deny-by-default host allowlist | `TestHTTPEgressDeniedByDefault` |
| Prompt injection via source data, data leaking to an LLM | AI off by default; free text removed and values replaced before any model sees them; env allowlist; proposals grounded and capped at `CORRELATED` | `ai/tests`, `TestCommandAIForwardsOnlyAllowlistedEnvAndParsesTypedOutput`, `ai_proposals_are_grounded_and_capped` |
| Tampered evidence | content-addressed storage, signed bundles, hash-chained audit | `TestFSRoundTripAndIntegrity`, `roundtrip_and_tamper` |
| Self-approval | four-eyes on rules, plans and schedules (except explicit personal mode, which is audited) | `internal/service` tests |

## Out of scope / residual risk

- Hardening of the host, database and object store is the operator's job.
- The lab fixture is synthetic. Its fidelity to a real system is stated as a limitation in
  every plan and bundle.
- No SBOM, licence scan or external penetration test has been done yet (SF-NFR-21).
