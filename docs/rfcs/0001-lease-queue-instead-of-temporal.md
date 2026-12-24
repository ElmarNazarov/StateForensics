# RFC 0001: Lease-based job queue instead of Temporal

- **Status:** accepted
- **Requirements:** SF-NFR-17, SF-NFR-10, SF-FR-39; specification section 6 (stack)
- **Decision level:** D2 (changes a component the specification names)
- **Created:** 2026-12-22
- **Decision:** accepted by the owner on 2026-12-24; recorded on the owner's written
  instruction of 2026-12-24 that everything required from the owner be done on the owner's
  behalf ([decision record](../../specs/001-governance/decisions.md), OD-4). No signature; the
  record does not claim a line-by-line review by the owner.
- **Implemented in:** the lease queue is already in the code; this RFC documents that decision
  retroactively so the owner can accept it or ask for Temporal

## Summary

Section 6 of the specification names "Temporal Go durable jobs for case/recovery workflows".
The code instead runs durable jobs through a lease-based queue in the metadata store
(PostgreSQL in the team profile, the file store locally). [ADR-0002](../adr/0002-scope-and-deviations.md)
records this as a deviation for the first build. This RFC proposes making the lease queue the
specified design and asks the owner to accept or reject that.

## Motivation

- Local file replay and the single-host Compose install must work without an external
  cluster (section 6: "not required external cluster for local file replay"; SF-NFR-22).
  Temporal needs its own server and persistence, which would make the local profile heavier
  than the rest of the product.
- Jobs are short and idempotent (ingest pages, reconciliation, plan, rehearsal, export); none
  needs long-running workflow history, timers or signals that only a workflow engine gives.
- Measured: a crashed worker's job is taken over in 31.0–31.1 s over 3 trials with the
  production lease (30 s TTL) and reaper (every 15 s), with one handler run each
  (`benchmarks/results/sfops-20261221T192838Z.json`; target 300 s, SF-NFR-17). This was
  measured on the file store; PostgreSQL lease takeover is covered by tests, not by the
  benchmark.

## Current specification

Section 6: "... Kafka for streaming input and private internal queue where required, Temporal
Go durable jobs for case/recovery workflows, not required external cluster for local file
replay."

## Proposal

Replace "Temporal Go durable jobs for case/recovery workflows" with: durable jobs in a
lease-based queue in the metadata store, with these properties, all of which exist today:

- every job is created with an `Idempotency-Key`; a retry of the same request returns the
  same job;
- a worker holds a lease it renews; the reaper re-queues jobs whose lease expired
  (`internal/service/jobs_test.go::TestReaperRequeuesExpiredLease`);
- checkpoints commit after the ledger append, so a re-run never duplicates an accepted
  effect (SF-NFR-10, SF-NFR-17);
- worker pools (core, lab) and cluster-wide quotas for the team profile (SF-FR-39,
  `specs/016-team-profile/`);
- approval and run state survive a restart, and the approval is checked again when a job
  starts (section 17.4, graceful drain).

Temporal stays a possible later backend behind the same job interface; adopting it would
need a new RFC.

## Alternatives

1. **Temporal as specified.** Durable workflow history, timers and signals; costs an extra
   server and database in every profile, or two code paths (local without, team with).
2. **Kafka as the job queue.** Already optional for streaming input, but it is not part of
   the local profile, and per-job leases, idempotency and approval rechecks would still have to
   be built on top.
3. **Do nothing.** Keep the deviation in ADR-0002 indefinitely; the specification and the
   code then disagree at release, which section 18 does not allow.

## Security and safety impact

None on the read-only guarantee, egress or lab isolation: the queue only schedules work
inside the control plane. Job rows carry ids and parameters, never source credentials. Lab
jobs run only in the lab worker pool, which alone joins the lab network.

## Compatibility and migration

None: this is the current behaviour. If the owner rejects this RFC, a follow-up RFC must
plan a Temporal backend, its deployment in Compose and Helm, and the migration of queued
jobs.

## Test plan

Existing evidence: `internal/service/jobs_test.go::TestReaperRequeuesExpiredLease`, the
`sfops` benchmark (`just bench-ops`), and the PostgreSQL storage contract tests
(`just go-test-pg`). Still to measure: lease takeover on PostgreSQL in the benchmark.

## Traceability changes

If accepted: section 6 of the specification is amended by the owner; ADR-0002 points to
this RFC; no requirement status changes (SF-NFR-17 is already backed by tests and an
artifact).

On acceptance (2026-12-24): the specification file is kept byte for byte, so section 6 is not
edited; this RFC and ADR-0002 (update of 2026-12-24) are the recorded amendment. SD-10 notes
that this RFC followed the implementation instead of preceding it.

## Open questions

- Does the owner want Temporal for the team profile regardless (for example for workflow
  visibility), with the lease queue only for the local profile? Answered by the acceptance:
  the lease queue is the design for both profiles; a later Temporal backend needs a new RFC.
