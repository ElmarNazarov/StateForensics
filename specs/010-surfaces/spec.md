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

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).
