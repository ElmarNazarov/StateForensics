---
status: verified
---
# 010 API, CLI, SDK, MCP and web UI

Status: see `docs/specifications/traceability.yaml`.

## Scope

REST /v1 + OpenAPI, CLI with stable exit codes, Python/TS SDKs, 11-tool MCP server, bilingual web UI, plugins and schedules.

## Requirements

- **SF-FR-33** — Web UX and review  
  Acceptance: mapping/invariants/case/recovery graph/audit/approval flows, accessibility
- **SF-FR-34** — CLI REST SDK  
  Acceptance: create/import/reconcile/investigate/rehearse/export/verify jobs consistent permissions
- **SF-FR-35** — MCP  
  Acceptance: scoped read and lab jobs, evidence, no live write tools
- **SF-FR-37** — Plugins & schedules  
  Acceptance: approved connector/rule/action extensions, conformance, scoped approved schedule and budget
- **SF-NFR-16** — Metadata API p95 ≤500ms 50 concurrent clients; analytic query budget 30s default and pagination
- **SF-NFR-20** — Keyboard and readable evidence, English/Russian UI, error/pending/gap explicit
- **SF-T-31** — keyboard Source→Mapping→Case→Recovery review, no false green (FR33)
- **SF-T-32** — CLI/API/MCP/SDK scopes/approval parity, schedule revoke, unapproved connector rejected (FR34/35/37)

## MCP over HTTP authorization (SF-FR-35, §17.2)

- The Streamable HTTP endpoint is an OAuth 2.0 protected resource. It serves Protected
  Resource Metadata (RFC 9728) without authentication at
  `/.well-known/oauth-protected-resource` plus the endpoint path: `resource` (the configured
  public URL, else the request's origin and path), `authorization_servers` (the API's OIDC
  issuer when configured), `scopes_supported` and `bearer_methods_supported: ["header"]`.
- Every `401` (missing, invalid or revoked token) carries
  `WWW-Authenticate: Bearer resource_metadata="<metadata URL>"` (RFC 9728 §5.1).
- Tokens are still verified by the API on every request; the metadata never widens what a
  token may do.

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).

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
