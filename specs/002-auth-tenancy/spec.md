# 002 Projects, roles and isolation

Status: see `docs/specifications/traceability.yaml`.

## Scope

Project-scoped RBAC, API tokens and OIDC, IDOR-safe 404s, hash-chained audit, retention.

## Requirements

- **SF-FR-01** — Project/roles/auth/policies  
  Acceptance: project-scoped source/record/evidence and approval access; deny cross-tenant
- **SF-NFR-14** — Cross-project isolation, source credentials not passed to matching/LLM, canary leak zero tested
- **SF-NFR-15** — Auditable approvals/version/hash, retention and revoke tests, export privacy checks
- **SF-T-01** — guessed project/source/case/artifact IDs denied, revoke scope (FR01)

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).
