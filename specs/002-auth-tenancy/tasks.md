# Tasks — Projects, roles and isolation

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-01 — verified
- [x] SF-NFR-14 — verified
- [x] SF-NFR-15 — verified (The audit chain head is signed with the deployment Ed25519 key (ADR-0005): signed anchors are written every SF_AUDIT_ANCHOR_INTERVAL, at shutdown, before every backup and after a restore; verification reports verified, unanchored, tampered or key_unavailable, and restore refuses anchors from untrusted keys. Retention prunes behind a signed checkpoint. Events written after the newest anchor are protected by hash links only.)
- [x] SF-T-01 — verified

## Access and security

- [x] Token list and revoke: service, API, CLI, Python and TypeScript SDKs; cascade; audit.
- [x] Browser sessions (cookie + CSRF); admin tokens refused for sessions and from browsers.
- [x] CSRF check proven against every one-character change of the token; the API test's
      "wrong" token always differs from the real one (it was the real token for 1 session
      in 256).
- [x] OIDC tests against a local issuer (httptest JWKS); `email_verified`; namespaced subjects.
- [x] API TLS (`SF_TLS_CERT`/`SF_TLS_KEY`) and plaintext refusal; Compose/Helm/Docker settings.
- [x] Versioned, hashed project policy referenced by approvals; owner-only changes.
- [x] Owner-only AI egress, deletion and privileged membership changes.
- [x] No implicit admin project access; break-glass.
- [x] Source-restricted (connector) tokens; `write` needed to create projects.
- [x] `vault://` via Vault KV v2 with a token file (httptest).
- [x] Ops views through the service, scoped to project operators.
- [x] IDOR substitution tests (source, finding, plan, bundle, artifact, job, SSE, reconciliation,
      rule set, schedule) and a cross-project lab attack test.
