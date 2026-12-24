---
status: verified
---
# 002 Projects, roles and isolation

Status: see `specs/revision-manifest.json`.

## Scope

Project-scoped RBAC, API tokens (issue, list, revoke), browser sessions, OIDC, the versioned
project policy, break-glass access, IDOR-safe 404s, hash-chained audit, retention.

## Requirements

- **SF-FR-01** — Project/roles/auth/policies  
  Acceptance: project-scoped source/record/evidence and approval access; deny cross-tenant
- **SF-NFR-14** — Cross-project isolation, source credentials not passed to matching/LLM, canary leak zero tested
- **SF-NFR-15** — Auditable approvals/version/hash, retention and revoke tests, export privacy checks
- **SF-T-01** — guessed project/source/case/artifact IDs denied, revoke scope (FR01)

Cross-references (owned by other features, partly delivered here): **SF-FR-39** (OIDC/RBAC
part; `012-operations-release`), **SF-NFR-13** (TLS listener, secret resolution;
`008-recovery-lab`), **SF-FR-02** (secret references of the source registry;
`003-sources-ingest`), **SF-T-33** (cross-project lab attacks; `012-operations-release`).

## Behaviour (access and security)

1. **Tokens.** `POST /v1/tokens` issues; `GET /v1/tokens` lists the caller's tokens and
   sessions (global admins: `?subject=` or `*`), never hashes; `POST /v1/tokens/{id}/revoke`
   revokes a token or session and every credential minted with it. Revocation is checked on
   every request (no cache), idempotent and audited (`token.revoke`). Another subject's token
   is `404`. Same surface in the CLI (`token list|revoke`) and both SDKs. Default lifetime 7
   days (`SF_TOKEN_DEFAULT_TTL_HOURS`), maximum 90 days (`SF_TOKEN_MAX_TTL_HOURS`).
2. **Token restrictions.** Scopes, projects, sources and lifetime only narrow. A token
   restricted to sources (connector token) may read the project and ingest those sources,
   nothing else. Creating a project needs an unrestricted token with `write` (or `admin`).
   Nobody can mint a token for an `oidc:` subject other than that subject.
3. **Browser sessions.** `POST /v1/sessions` exchanges a personal `sf_` token or an OIDC ID
   token for a short-lived (default 8 h, `SF_SESSION_TTL_HOURS`) `HttpOnly; SameSite=Strict;
   Path=/` cookie (`__Host-sf_session` and `Secure` behind TLS). Global admin tokens, service
   principals and sessions are refused. A session never outlives its parent credential and
   dies when that token is revoked. Cookie-authenticated writes need `X-SF-CSRF` (HMAC of the
   session secret) and a same-origin `Origin`. Session secrets are never bearer tokens; an
   admin bearer token carrying `Sec-Fetch-Site` (a browser request) is refused.
4. **OIDC.** Signature, issuer, audience and expiry are verified against the issuer's JWKS;
   tokens valid for more than 24 h are refused; with the `email` claim `email_verified` must
   be true; subjects are namespaced `oidc:<issuer host>:<value>`.
5. **TLS.** The API serves TLS with `SF_TLS_CERT`/`SF_TLS_KEY` and refuses a plaintext
   listener on a non-loopback address unless `SF_TLS_TERMINATED_UPSTREAM=true` (trusted
   TLS-terminating proxy) or `SF_LISTEN_PUBLISHED_LOOPBACK_ONLY=true` (Compose demo whose port
   is published on the host loopback only).
6. **Project policy.** A versioned, hashed object per project: `allow_self_approval`,
   `export_allowed`, role overrides within each role's bounds (never the owner, never
   `project.policy`). Owners change it with optimistic concurrency; every version is kept.
   Plan approvals, rule-set and schedule approvals record the policy version and hash; plan
   approvals made under an earlier policy are stale (rejections always block). Effective
   self-approval = policy and deployment (`SF_ALLOW_SELF_APPROVAL` / local mode).
7. **Owner-only decisions.** Cloud AI egress (`openai`, `anthropic`), project deletion, the
   policy, and granting or removing owner, admin or reviewer. Members cannot change their own
   role unless owner.
8. **No implicit admin access.** A global administrator has no project access without a
   membership. `POST /v1/projects/{p}/break-glass` (bearer admin token only, reason 10..500
   characters, auditor or owner, 1..24 h) creates an expiring membership recorded as
   `member.add.breakglass` in the project's own audit trail; a break-glass owner never counts
   as the remaining owner.
9. **Operations views.** `GET /v1/ops/connector-health|worker-pools?project=<id>` for a
   project operator (`ops.read`); without `project`, the deployment view needs a global admin.
10. **Secrets.** `vault://<path>[#field]` resolves through HashiCorp Vault KV v2
    (`SF_VAULT_ADDR`, token read from `SF_VAULT_TOKEN_FILE` on every resolution) under
    `<mount>/<prefix>/<project-id>/<path>`; a project cannot name another's path.
11. **IDOR.** Another project's source, finding, plan, bundle, artifact, job, reconciliation,
    rule set, schedule and SSE stream ids are `404 NOT_FOUND` with no detail, on the other
    project's paths and on the caller's own. Job results are withheld from members without
    `evidence.read` (ingest counts excepted).

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (CONTRIBUTING.md hard rules).
- The full OIDC browser login flow (authorization code + PKCE) in the web console: the
  console signs in with a personal token; the API already accepts OIDC ID tokens for sessions.

## Readiness

Feature readiness before coding (SD-03); `just spec-check` verifies every ticked item.

- [x] Specify — this file lists the requirement IDs, scope and non-goals
- [x] Clarify — blocking questions are resolved in `decisions.md` (or none were raised)
- [x] Plan — `plan.md`
- [x] Checklist — review checklist (`checklists.md` where present, otherwise this list)
- [x] Tasks — `tasks.md`
- [x] Test plan — `test-plan.md` names the acceptance tests
- [x] Acceptance — `acceptance.md`
- [x] Analyze — `just spec-check` passes (no orphan IDs, references resolve)
