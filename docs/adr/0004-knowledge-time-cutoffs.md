# ADR-0004: Knowledge-time cutoffs and bounded completeness

- Status: accepted for the current build. Supersedes ADR-0003 decision 1 (cutoff semantics)
  and the "Knowledge-time cutoffs" item of its "Open" list. The rest of ADR-0003 stands.
- Date: 2026-12-20
- Feature: `specs/013-knowledge-time-completeness/`

## Context

ADR-0003 evaluated a reconciliation by event time only. Completeness, watermarks and open gaps
were the *current* state of each source. A complete snapshot counted as complete at any
cutoff, even a cutoff after the snapshot was read. Events without an `event_time` counted as
known at every cutoff. Several defects followed from this:

- a stale snapshot confirmed mismatches and missing records it could not have seen;
- the Kafka watermark was the wall-clock time of each message, and a read reported `Done`
  before it reached the end of the topic;
- REST/OData reads always declared themselves complete;
- `allowedLateSeconds` had no effect;
- a single person could resolve any gap with a note;
- a historical re-run could use data and completeness learned after its cutoff.

## Decision

### 1. Two times: cutoff (event time) and knowledge time

A reconciliation has a **cutoff** C: the event-time instant whose state is evaluated, as
before. It also has a **knowledge time** K (`known_at`): only what StateForensics had
recorded by K is used.

- `known_at` is optional. The default is the moment the job starts, which is recorded on the
  reconciliation (`known_at`). Like the cutoff, it is resolved at run time, so a retried
  request is still the same job.
- An explicit `known_at` must not be in the future. A historical re-run uses
  `known_at = cutoff` (CLI `--known-at`). It then sees only events observed by the cutoff,
  and only the completeness, watermark, gap, closure and attestation states recorded by the
  cutoff.
- The default is not `known_at = cutoff`. Every existing workflow ingests first and then
  asks about an earlier cutoff ("the state at 10:30, read at 11:00"). With K = C, nothing
  read after the cutoff would be known, and every such run would be `SOURCE_GAP`. Users who
  want strict knowledge-time semantics set `known_at` explicitly.

What K bounds:

| Input | Used when |
|---|---|
| ledger event | `observed_time <= K` |
| completeness history entry (one per read, success or failure) | `recorded_at <= K` (the latest one decides the status) |
| gap | `detected_at <= K` |
| gap closure by a re-read | `closed_at <= K` (and only for cutoffs `>= closed_boundary`) |
| accepted-loss attestation | `approved_at <= K` |
| snapshot membership (absence of deleted rows) | snapshot read `<= K`; a later snapshot makes its missing rows *unknown*, never absent |

The completeness history is a new stored kind (`completeness_state`). Sources read before
this release have no history. For them the current source state is used, as before.

### 2. A complete read is complete only as of its boundary

A declared-complete or snapshot-boundary read records `as_of` = the start of the read. The
engine lowers the comparable cutoff to `min(C, as_of - clock uncertainty - allowed
lateness)`. Rows changed after the boundary cannot be compared with the snapshot. Such a
result stays `PENDING_WINDOW`, or `SOURCE_GAP` for absences, until a later read covers the
cutoff. The comparable cutoff is the safe minimum over every source the rule reads (§8.1).

### 3. Events without an event time are known from their observed time

An event without an `event_time` is part of the state at C only if its `observed_time` (read
time) is `<= C + clock uncertainty`. ADR-0003 kept such events at every cutoff, because
filtering them would "empty every historical re-run of a snapshot source". That reason no
longer holds. A historical cutoff before the first read of a snapshot source *is* unknown for
that source. Treating it as known used state that was observed later.

### 4. Stream watermark: provider-offered completion, per partition

At the start of a read, the Kafka/Debezium connector captures, per partition, the earliest
retained offset and the end offset. With read-committed isolation the end offset is the last
stable offset. It consumes each partition from its exact cursor, with no consumer group and
no rescan. A partition's watermark is the **start time of the latest read that caught up**
with the end offset it had at that start. The source watermark is the minimum over
partitions. A partition that never caught up leaves the stream `partial`. A read stops when
it is caught up, or when a poll returns nothing (then it stays partial). The wall clock per
message is never a watermark, and the service never falls back to "now" for streams.

Offsets deleted before they were read (first read with a start offset > 0, or a checkpoint
below the earliest retained offset) are gaps. While a Debezium snapshot is in progress, the
source is `partial` ("snapshot-in-progress") until the snapshot's last record arrives.

### 5. Allowed lateness

`time.allowedLateSeconds` is passed as `allowed_late_ms` and subtracted from every bound
(complete `as_of`, watermark). A late event inside the lateness keeps the result pending.
Lateness has no effect when the bound lies at least that far after the cutoff, because the
late event would already have been read.

### 6. API completeness needs a declaration; delta links are followed

A REST/OData read is `declared-complete` only if the approved spec declares
`completeness: declared-complete`. Otherwise it is `heuristic`, which never supports absence
inference.

The connector never sends `$top`, which caps the total in standard OData. It asks for
server-driven pages (`Prefer: odata.maxpagesize`), follows only next links, keeps a query the
location carries, and honours `Retry-After`. A new read follows an OData v4 delta link (or
a REST `deltaLink`/`delta_link` URL; an opaque REST token is never turned into a request):
removed entities with key properties become deletions, and removed entities with only `@id`
are quarantined. An expired delta link falls back to a full fresh read. A collection whose
earlier read ended in a gap is read again in full.

Authentication modes are bearer, HTTP Basic (1C publications) and OAuth2 client credentials.
The token URL must be allowlisted, the token is fetched without a new dependency and kept in
memory only, and it is refreshed once on 401. The token request is authentication, not a
write to the source.

### 7. Gaps close only by a full re-read with a boundary; attestation is four-eyes and bounded

Every gap has a kind: `offset_discontinuity`, `retention`, `unreadable_page`,
`checkpoint_skip`, `legacy_retention`, `quarantine` or `ledger_conflict`.

- A gap is **closed** only by a later read of the source in full, with the start of that
  read as boundary. Such a read is one of: a fresh snapshot or file read, a collection re-read
  without gaps or quarantined records, a stream re-read from offset 0 after a checkpoint
  reset, or a complete Debezium re-snapshot. Closing happens automatically at the end of the
  ingest. Cutoffs before the boundary keep the gap. `POST /gaps/{gap}/resolve` only finds and
  applies such a read. Without one it returns `CONFLICT`, so a note alone never closes a gap.
- A loss that cannot be re-read can be **bounded** by a four-eyes accepted-loss attestation.
  One `source.approve` holder requests it with evidence and an interval
  `[loss_from, loss_to]`. A *different* subject approves it. Cutoffs inside the interval stay
  incomplete (`partial`), and cutoffs outside it are no longer affected. Nothing becomes
  "complete" because of an attestation inside its interval, so no confirmed absence rests on
  an attested gap.
- Quarantine and ledger-conflict gaps carry the **entity type** of the records when it is
  known. The engine applies such a gap only to rules that read that source entity type
  (`by_entity_type`). Records of unknown type keep a source-wide gap.

### 8. Operator checkpoint reset

`POST /sources/{source}/checkpoints/reset` and CLI `source checkpoint reset` take a
partition and `to: start|cursor`. The caller needs both `source.approve` and `ops.write`.
The reset is audited and idempotent. Moving back re-reads data and opens no gap. Moving
forward past unread data opens a `checkpoint_skip` gap.

### 9. Infrastructure failures are not data gaps

A read that could not happen at all records a sanitized cause (`network`, `timeout`, `auth`,
`tls`). Examples: a connection refused, every first page failing with 5xx or 401/403, a
failed token request, an unreachable broker. The source completeness becomes `infra_error`,
and results that depend only on such sources are `INFRA_ERROR` instead of `SOURCE_GAP`.
The CLI gate still treats them as inconclusive (exit 4). Data failures, such as a missing
file, stay `unknown`. The stale-revision path (an entity no longer observed) still reports
`SOURCE_GAP`.

### 10. Streams that keep failing are polled with backoff

A source counts its consecutive failed reads (`consecutive_failures`, `last_failed_at`). The
connector daemon polls such a streaming source again one interval after the first failure,
then doubles the delay with every further failure, up to 30 minutes (or the interval when
that is longer). A successful read resets the count. A cancelled job does not count.

## Consequences

- Existing runs with a past cutoff keep their results, because the read time is after the
  cutoff. Runs whose cutoff is *at or after* the latest read of a snapshot source become
  `PENDING_WINDOW` or `SOURCE_GAP` until the source is read again. This is intended.
- A Kafka source whose topic has lost offsets to retention before the first read is never
  complete. Plain Kafka and RabbitMQ cannot re-read deleted history.
- Transactional topics whose last records are control markers may stay `partial` until a
  newer record arrives, because the consumer never sees the marker offsets.
- Snapshot membership is kept only for the latest complete snapshot. A historical run with
  `known_at` before that snapshot treats its missing rows as unknown, not as present or
  absent.
- The retention horizon is kept per source entity type
  (`history_purged_until_by_entity_type`) and passed to the engine as a `by_entity_type`
  gap, so it affects only rules that read that entity type. A horizon recorded before this
  change, and the horizon of events without an entity type, still cover the whole source.
  The horizon is not per key: it is the latest over the purged entities of the type, which
  is conservative.
- `investigate` (case assembly) still uses the knowledge time "now", not the
  reconciliation's `known_at`.

## Alternatives rejected

- `known_at` defaulting to the cutoff: breaks every ingest-then-reconcile workflow and all
  existing tests (see 1).
- Event-time (max `event_time`) stream watermarks: heuristic. A lagging producer would make
  absence look proven.
- Accept-loss that closes a gap: an attestation would then let absence be confirmed over
  records that were never read.
