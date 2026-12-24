---
status: implemented
---
# 012 Operations, scale and release

Status: see `specs/revision-manifest.json`.

## Scope

Durable state, backup/restore, worker leases, deployment (Compose, Helm), observability
(OpenTelemetry traces, Prometheus metrics, alert rules, Grafana dashboard, `doctor`),
performance targets, release.

## Requirements

- **SF-FR-38** — Persistence and recovery  
  Acceptance: durable cursors/checkpoints, duplicate prevention, backup/restore/reaper/retention
- **SF-FR-39** — Team/cluster  
  Acceptance: OIDC/RBAC/quotas, ClickHouse/Kafka production-grade test profile and Helm, independent lab workers
- **SF-FR-40** — Final OSS release  
  Acceptance: independent docs/benchmark/install/verification/demo, signed artifacts and all gates
- **SF-NFR-01** — Local batch 1M synthetic rows per side on 8vCPU/32GiB, parse+exact match+compare ≤10 min cached local SSD; page 1000, stream chunks; measure
- **SF-NFR-03** — Team stream target 5k synthetic events/s sustained 15min reference 3 nodes, payload 1KiB and 10 logical fields; measure accepted throughput/backlog, no unbounded queue
- **SF-NFR-04** — At reference load event-to-classification p95 ≤10s for already eligible exact matches after watermark (excluding defined business lag); explicit late window
- **SF-NFR-17** — Lost worker lease recovery ≤5min and replay checkpoint without duplicated accepted effects
- **SF-NFR-18** — Backup reference RPO≤15min, RTO≤2h, restore checkpoint and compare result
- **SF-NFR-19** — Coverage ≥85% target critical policy/match/rule/graph/ledger engine, property/negative tests required
- **SF-NFR-22** — Independent clean local/team install and tested certified profiles, exact prerequisites and known limits
- **SF-T-33** — worker loss/checkpoint retry not duplicated accepted record, backup/reaper, cross-project lab attacks denied (FR38/39)
- **SF-T-34** — clean install Compose/Helm and all certified profiles, signed release and docs (FR40)

## Distribution checks (§10, §13, §17.4)

- The Windows CLI and the Rust helper are built natively on Windows in CI and run the
  reference scenario S1 offline with Windows paths containing backslashes and spaces; the
  engine is found next to `stateforensics.exe` (CI job `cli-windows`). The whole Go test suite
  also runs on Windows in that job; only tests that need live external services skip.
- The Helm chart is installed on a throwaway kind cluster with the image built from the
  checkout: rollout, `/healthz`, `/readyz`, an authenticated API call and `helm test`
  (CI job `helm-kind`).
- The team profile is installed on a throwaway multi-node kind cluster with an enforcing CNI:
  replicas spread across nodes, the lab and lab workers isolated by NetworkPolicy, lab workers
  without source credentials, and jobs of a lost node re-run elsewhere while the API keeps
  answering (CI job `helm-multinode`).
- The Compose demo is installed from a fresh checkout exactly as the README documents it and
  removed with `down -v` (CI job `compose-clean-install`).
- The whole git history is scanned for secrets with gitleaks; the allowlist covers only
  synthetic test values (CI job `secret-scan`, `.gitleaks.toml`).
- Alert topics include queue lag, quota (refused submissions, saturated running quotas,
  usage near a limit), lease (expiry and renewal failures), source stale and gap, and clock
  skew. Every alert has a promtool unit test that fires on a bad series and stays quiet on a
  healthy one (CI job `alerts`).

## Behaviour notes

- Graceful drain (§17.4): on the shutdown signal a worker claims no further queued job, also
  when the signal arrives between reading the queue and dispatching what it read; jobs in
  flight run to completion and their results are written before the worker exits. Tested in
  `tests/recovery/drain_test.go`.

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
