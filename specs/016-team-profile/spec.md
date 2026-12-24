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
8. Lab workers have their own secret and network scope (spec §11 "separate networks and secret
   scope"): the Helm chart gives them single non-source keys (database DSN, lab HMAC key, S3
   keys, deployment signing keys) instead of the whole Secret, no source egress allowlist, no
   source imports and an empty `/data/secrets`; a NetworkPolicy lets them send only DNS, calls
   to the lab and the configured database/S3 egress. The lab sends nothing and admits only the
   API and lab workers.
9. Every deployment can be placed (per-component and default nodeSelector, tolerations,
   affinity; separate lab nodes, spec §13) and spreads its replicas across nodes
   (topologySpreadConstraints). On a multi-node cluster with an enforcing CNI, the loss of a
   worker node leaves the API answering and its in-flight jobs are re-run elsewhere after
   their lease expires.
10. A lost node cannot stall the jobs that survive it through the database: every PostgreSQL
   session ends a transaction left idle for 60 s (and probes idle connections with TCP
   keepalives), so the row locks and the per-project ledger lock held by a transaction of a
   vanished process are released within a minute instead of after the server's two-hour
   keepalive. A value set in the DSN wins.

## Out of scope

- Replacing the lease queue with Temporal (ADR-0002 deviation; owner decision).
- Producing to any topic, joining a business consumer group, or writing to a source.
- A real multi-node reference cluster: the SF-NFR-03 measurement is a single-host simulation.
  The chart's multi-node behaviour (item 9) is checked on a throwaway kind cluster, not a
  production cluster.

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
