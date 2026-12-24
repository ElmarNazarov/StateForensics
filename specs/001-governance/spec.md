---
status: implemented
---
# 001 Governance and spec-driven delivery

Status: see `specs/revision-manifest.json`.

## Scope

Master revision record, requirement registry and its public manifest, traceability, CI gates and contribution rules.

## Requirements

- **SD-01** — Master revision и Constitution до production implementation; draft не считается approved.
- **SD-02** — 100% обязательных requirement IDs имеют feature и acceptance test/review criterion; no duplicates, no orphan IDs.
- **SD-03** — готовность feature до coding — spec/clarify/plan/checklist/tasks/analyze; исключение только явно маркированный research spike.
- **SD-04** — изменения public contracts соответствуют schemas; compatibility and regeneration tests.
- **SD-05** — failing/regression tests до исправления; проверены positive, negative, missing info, denial.
- **SD-06** — PR template содержит IDs/spec link/tasks/tests, security impact, contract diff, measured evidence; main protected.
- **SD-07** — CI check detects missing artifacts, invalid schema, unmapped requirement, stale evidence, unapproved changes; semantic review обязателен дополнительно.
- **SD-08** — независимый acceptance и review; no skipped failing tests for mandatory scope.
- **SD-09** — final traceability 100% accepted с фактическими artifacts; no unresolved critical/major gaps.
- **SD-10** — bug fixes связывать с исходным spec; change behavior requires RFC and test changes before implementation.
- **SD-11** — AI agent работает в разрешённом scope; не отправляет secret, не создаёт remote PR/release без полномочий.
- **SD-12** — аудит revision + approvals, возможность повторить CI по pinned checkout и tooling.
- **SF-NFR-21** — Versioned schemas/plugins/contracts, SBOM/license, zero unresolved critical/high applicable findings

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
