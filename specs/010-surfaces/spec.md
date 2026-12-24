---
status: verified
---
# 010 API, CLI, SDK, MCP and web UI

Status: see `specs/revision-manifest.json`.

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

## Section 9 resources beyond the core flows (SF-FR-34)

- `GET /projects/{id}/entities/{entity}/views` (evidence.read): the state of one logical
  entity (`<entityType>:<key>`, URL-escaped) in every source of a completed reconciliation
  (`?reconciliation=`, default the latest completed run whose rule set declares the entity
  type), rebuilt from that run's frozen inputs (ledger bound and digest, crosswalk revision,
  snapshot membership, quarantined identities). Each source view carries presence, field
  values, last change, ordering basis, completeness and the ledger event references it was
  projected from. When the inputs can no longer be reproduced the answer is INCONCLUSIVE,
  never a view of other data.
- `POST /reconciliations/{id}/resume` (reconcile.run, Idempotency-Key): a FAILED or
  CANCELLED run is re-submitted as a new job with the same rule set (still approved), cutoff
  and pinned knowledge time; the new run records `resumed_from`. A run that already resumed
  it and did not fail blocks a second resume. Clients cannot set `resumed_from`.
- `POST /reconciliations/{id}/review` (match.review): a reviewer's accept or reject of a
  COMPLETED run, four-eyes (not by whoever ran it unless the project policy and deployment
  allow self-approval), final (a different second decision is CONFLICT), audited.
- `/mappings`, `/authorities`, `/invariants` (versioned review): first-class views of
  the rule document's `entityTypes`, `authorities` and `invariants`. Storage stays the
  rule-set version: `POST /{component}` (rules.write) creates a new engine-validated draft
  version of a named rule set with only that component replaced (`base_version` for
  optimistic concurrency), `POST /{component}/{id}/approve` is the rule-set approval
  (rules.approve, reviewer distinct from the author). Nothing runs on a draft.
- `POST /recovery-plans/{id}/cancel` (plan.create or plan.approve): the plan becomes
  CANCELLED (terminal, idempotent); its queued or running rehearsals are cancelled and it can
  no longer be approved or rehearsed. Recorded trials and approvals stay as evidence.
- Every route is in `api/openapi.yaml`, the Go client, the CLI (`entity views`,
  `reconcile resume|review`, `rules mappings|authorities|invariants`, `cancel-plan`)
  and both SDKs. MCP keeps its eleven tools: entity views and rule components are read-only
  resources; review, resume, approval and plan cancel have no MCP tool (human decisions).

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (CONTRIBUTING.md hard rules).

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
