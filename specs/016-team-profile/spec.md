---
status: implemented
---
# 016 Team profile: worker pools, quotas, Kafka and ClickHouse

Status: see `docs/specifications/traceability.yaml` (the requirements stay mapped to
`012-operations-release`; this folder holds the team-profile design and tests).

## Scope

The team/cluster deployment profile of SF-FR-39 and the stream throughput target SF-NFR-03:

- **SF-FR-39** — Team/cluster. Acceptance: OIDC/RBAC/quotas, ClickHouse/Kafka production-grade
  test profile and Helm, independent lab workers.
- **SF-NFR-03** — Team stream target 5k synthetic events/s sustained 15 min, reference 3 nodes,
  payload 1 KiB and 10 logical fields; measure accepted throughput/backlog, no unbounded queue.

## Behaviour

1. Every job has a worker pool fixed at submission (`rehearse` → `lab`, others → `core`). A
   worker runs only the pools in `SF_WORKER_POOLS` (default: all). A lab-pool worker needs a lab
   profile.
2. Quotas: running jobs per project and per pool are bounded cluster-wide by lease-backed
   slots; a job at quota stays queued; a crashed worker's slot expires with its lease. Queued
   jobs per project are bounded at submission (`RESOURCE_LIMIT`, 429) without consuming the
   idempotency key.
3. Kafka sources read by direct partition assignment from their checkpoints, never join a
   consumer group, commit offsets or produce. Resumed reads deliver every record once, with no
   gaps. The connector never runs two ingest jobs of one source at once.
4. The PostgreSQL ledger append decides duplicates, redeliveries and conflicts for a whole page
   with set lookups and pipelined inserts, with the same results as one-by-one appends.
5. An optional ClickHouse index of ledger events and finding states is derived from the
   metadata store, tenant-scoped by bound parameters, rebuilt on a schedule (retention and
   project deletion reach it) and never the source of truth.
6. Replicas starting together serialise the PostgreSQL schema migration (advisory lock).
7. Compose overlay and Helm values deploy separate core and lab workers, quotas, ClickHouse and
   the broker allowlist.

## Out of scope

- Replacing the lease queue with Temporal (ADR-0002 deviation; owner decision).
- Producing to any topic, joining a business consumer group, or writing to a source.
- A real multi-node reference cluster: the SF-NFR-03 measurement is a single-host simulation.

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
