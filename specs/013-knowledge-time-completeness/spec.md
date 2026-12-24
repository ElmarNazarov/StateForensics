---
status: implemented
---
# 013 Knowledge-time completeness

Status: see `specs/revision-manifest.json`. Decision record:
`docs/adr/0004-knowledge-time-cutoffs.md` (supersedes ADR-0003 decision 1).

## Scope

This feature covers how StateForensics decides what was known at a cutoff:

- completeness, watermarks and gaps evaluated as of a knowledge time (`known_at`), taken from
  a persisted per-source history;
- complete reads that are complete only as of their boundary;
- stream watermarks from caught-up reads;
- allowed lateness;
- API completeness declarations, delta links, authentication and `Retry-After`;
- the gap kinds, how a gap is closed by a re-read, and four-eyes accepted-loss attestation;
- quarantine and retention gaps scoped per entity type;
- polling backoff for streams whose reads keep failing;
- operator checkpoint reset;
- `INFRA_ERROR`.

The requirement IDs stay mapped to their original feature folders (003 sources and
ingestion, 006 reconciliation). This folder states the cross-cutting behaviour they share.

## Requirements touched

- **SF-FR-02**: Source credentials. REST/OData `auth` supports bearer, HTTP Basic and OAuth2
  client credentials. The secret is resolved inside the connector, the token URL must be
  allowlisted, the access token is kept in memory only, and credentials are redacted from
  errors and gaps.
- **SF-FR-05**: REST/OData pagination, retry and incremental tokens. The connector never
  sends `$top`. It uses server-driven paging (`Prefer: odata.maxpagesize`), keeps the
  location query, honours `Retry-After`, follows OData v4 delta links and REST
  `deltaLink`/`delta_link` URLs (removed entities become deletions or are quarantined
  without a key), falls back to a full read when a delta
  link expires, restarts a collection whose page failed, and supports Basic and OAuth2
  client-credentials auth. An API read is declared complete only with an approved
  declaration.
- **SF-FR-06**: CDC snapshot and stream boundary. A source is `partial` while a Debezium
  snapshot is in progress.
- **SF-FR-09**: Dedup and replay offsets. Gaps and quarantine records are durable before
  checkpoints move. A cross-batch ledger conflict opens a gap of its entity type.
- **SF-FR-16**: Completeness and watermark. Completeness is evaluated as of `known_at` from
  a history. A complete read is complete as of its boundary (`as_of`). Every bound is lowered
  by clock uncertainty and allowed lateness. Gaps are closed by a full re-read with a
  boundary. Accepted-loss attestation is four-eyes, needs evidence and is bounded to an
  interval.
- **SF-FR-17**: Batch reconciliation. `INFRA_ERROR` is distinct from `SOURCE_GAP`.
- **SF-FR-18**: Streaming reconciliation. The stream watermark is the start of a read that
  caught up with the end offsets captured at read start, per partition. Late events inside
  the allowed lateness stay pending. A streaming source whose reads keep failing is polled
  with exponential backoff, reset by a successful read.
- **SF-FR-38**: The operator manages checkpoints through a reset API and CLI. The reset is
  audited and idempotent, and a forward skip opens a gap.
- **SF-NFR-05**: Determinism. The same input, rules, cutoff and `known_at` give the same
  result. `known_at` is pinned on the reconciliation.
- **SF-NFR-06**: No false definitive result from stale snapshots or data learned after the
  knowledge time.
- **SF-NFR-09**: No false missing record from an incomplete feed: undeclared API reads,
  snapshots in progress, unread stream backlog and attested gaps.
- **SF-NFR-10**: The same offset with a different fingerprint is quarantined and blocks
  absence (service path).
- **SF-T-05**: OData pagination, token retry, a missing page as an explicit gap, and that
  gap closed by a re-read.
- **SF-T-06**: Debezium snapshot-to-stream boundary, with the snapshot in progress `partial`.
- **SF-T-09**: The same offset with a different digest quarantines and blocks absence.
- **SF-T-15**: A late event inside the window stays pending. A missing feed is a source gap.
  A stale snapshot never confirms.
- **SF-T-17**: Stream late events, with watermarks per partition.

## Behaviour

1. `ReconcileRequest.known_at` is optional, RFC 3339, and not in the future. The default is
   the job start. It is pinned as `Reconciliation.known_at`.
2. Ledger events observed after `known_at` are not used.
3. Completeness for (C, K) comes from the latest completeness history entry recorded at or
   before K. Each read records one entry, whether it succeeded or failed.
4. A gap counts for (C, K) if it was detected by K. It does not count when it was closed by
   K and C is at or after its closing boundary, or when it was attested by K and C lies
   outside the accepted-loss interval.
5. A complete status carries `as_of`, the start of the read. The engine's comparable cutoff
   is `min(C, as_of - clock uncertainty - allowed lateness)`. A stream's comparable cutoff
   is `min(C, W - clock uncertainty - allowed lateness)`.
6. An event without an `event_time` is projected at C only if it was observed by
   `C + clock uncertainty`.
7. A gap scoped to an entity type (`by_entity_type`) applies only to rules that read that
   source entity type, directly or as aggregated children. This covers quarantine and
   ledger-conflict gaps, and the retention horizon per entity type
   (`history_purged_until_by_entity_type`).
8. A read that failed for an infrastructure reason gives completeness `infra_error`. A
   result that depends only on such sources is `INFRA_ERROR`.

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL or
  commands (CONTRIBUTING.md hard rules). Recovery stays in the lab.
- A per-key retention horizon (the horizon is per entity type).
- Snapshot membership history (only the latest complete snapshot is kept).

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
