# Tasks — Projects, roles and isolation

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-01 — verified
- [x] SF-NFR-14 — verified
- [x] SF-NFR-15 — verified (Audit retention is enforced behind a checkpoint signed with the deployment key; the hash chain itself is unkeyed, so a cut tail shows only in the ops.restore event.)
- [x] SF-T-01 — verified

## Access and security

- [x] Token list and revoke: service, API, CLI, Python and TypeScript SDKs; cascade; audit.
- [x] Browser sessions (cookie + CSRF); admin tokens refused for sessions and from browsers.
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
