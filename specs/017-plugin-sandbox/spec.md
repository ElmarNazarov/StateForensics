---
status: implemented
---
# 017 Plugin sandbox, registry and scheduled alerts

Status: see `docs/specifications/traceability.yaml` (SF-FR-37 is mapped to
`010-surfaces`; this folder specifies its plugin execution, registry and S10 alert parts).

## Scope

- Execute approved plugins (transform, lab-adapter) in a sandbox with no network, no
  filesystem, no environment, deterministic clocks and randomness, and CPU, memory, time and
  output limits.
- Plugin registry with pinned artifacts, contract-suite conformance and four-eyes approval;
  revocation fails closed.
- Scheduled reconciliation (scenario S10): scoped principal, budget, signed approval and a
  sanitized, pull-based result alert. No outbound message path.

## Requirements

- **SF-FR-37** — Plugins & schedules
  Acceptance: approved connector/rule/action extensions, conformance, scoped approved
  schedule and budget
- **SF-T-32** — surface parity: schedule revocation and plugin approval are part of it
  (plugin approval and schedule suspension tests live here)
- Scenario **S10** — scheduled reconciliation: workspace-provided rule schedule, scoped
  credentials, budget, result alert sanitized, no live mutation.

## Behaviour

1. A plugin is a WebAssembly (WASI preview1 command) module. The host runs it in wazero
   with no pre-opened directories or sockets, no environment, a fixed argv, a fixed wall
   clock (2000-01-01T00:00:00Z plus virtual time), a virtual monotonic clock, instant
   sleeps and a fixed random stream. Modules importing any host function other than WASI
   preview1 are refused before they run.
2. Limits: linear memory ≤ `memory_mb`; the run is stopped at min(`timeout_ms`,
   `cpu_ms`) of wall time (the guest is single-threaded, so CPU ≤ wall); stdout ≤
   `output_bytes`. Breaches are `TIMEOUT` / `QUOTA_EXCEEDED`; a crash or trap is
   `PLUGIN_FAILED`; a caller cancellation is `CANCELLED`. A Go guest that reports "out of
   memory" or "runtime: cannot allocate memory" hit the memory cap (`QUOTA_EXCEEDED`). A
   module whose declared minimum memory exceeds `memory_mb` is refused as `ARTIFACT_INVALID`.
   Compilation is host work outside the plugin's budget.
3. No capability is grantable (`capabilities` must be empty).
4. The artifact digest is verified at registration and before every run.
5. The contract suite (preflight, normal, denied, mismatch, timeout, cancel, retry, cleanup)
   runs through the real sandbox; its digest is reproducible because runs are
   deterministic. Approval accepts only the digest of a stored passing run for the pinned
   artifact, by an administrator other than the registrant.
6. Schedules: created by a member with `schedule.write`, approved by another member with
   `schedule.approve`, signed with a deployment HMAC key over rule set, pinned rule hash,
   interval, budget, creator, approver and run-as principal. Every slot re-checks signature,
   rule approval and hash, source approval, creator and approver authority. Source
   revocation suspends dependent schedules.
7. Alerts (ADR-0003 §4): one sanitized record per run, skipped slot or suspension, with
   gapless ids per project; served by a cursor-paginated list, an SSE stream and the
   `sf_schedule_alerts_total{project,severity}` metric. `alert_webhook` is `UNSUPPORTED`.

## Out of scope

- Push delivery of alerts (webhooks, e-mail, chat): deliberately absent.
- Connector plugins: source adapters stay built in.
- Plugin network or filesystem access of any kind.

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
