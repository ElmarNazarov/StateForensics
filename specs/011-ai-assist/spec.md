---
status: verified
---
# 011 Optional AI assistance

Status: see `specs/revision-manifest.json`.

## Scope

Off by default; redaction; typed hypotheses grounded in graph nodes and capped at CORRELATED; no privileged actions.

## Requirements

- **SF-FR-36** — AI integration  
  Acceptance: local/provider-off and opt-in, typed mapping/hypothesis, redaction, no privileged execution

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
