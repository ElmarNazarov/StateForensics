# Decisions: Knowledge-time completeness

The authoritative record is `docs/adr/0004-knowledge-time-cutoffs.md`. Summary:

| # | Decision | Why |
|---|---|---|
| D1 | `known_at` defaults to the job start, not the cutoff | Ingest-then-reconcile on a past cutoff is the normal workflow. Strict K = C would make all of it `SOURCE_GAP`. Explicit `known_at` gives exact historical re-runs |
| D2 | A complete read is complete only as of its start (`as_of`) | Fixes stale-snapshot confirmations. The read start is the conservative boundary |
| D3 | An event without `event_time` is known from its `observed_time` | Without it, a historical cutoff used state observed later |
| D4 | Stream watermark = start of a caught-up read, per partition, minimum over partitions | Provider-offered completion (end offsets at read start). The wall clock and max event time are not proof |
| D5 | Allowed lateness is subtracted from every bound | A single place (coverage) and no separate window logic. No effect when the bound lies far after the cutoff |
| D6 | API reads are heuristic unless declared complete | Offset or skip pagination can shift rows between pages |
| D7 | Gaps close only by a full re-read with a boundary. Attestation is four-eyes, needs evidence, is interval-bounded and never closes a gap | "No confirmed absence may rest on an attested gap" |
| D8 | Quarantine and ledger-conflict gaps carry the entity type | Gaps scoped per (source, entity type) when the type is known |
| D9 | A checkpoint reset needs `source.approve` and `ops.write`, and a forward skip opens a gap | Operator control without silent data loss |
| D10 | A read that could not happen at all gives `infra_error`. A page failing mid-read stays a data gap | Distinguishes connectivity from data incompleteness without losing the gap of a partial read |
| D11 | Retention horizon per source entity type, not per key | A per-key horizon needs the engine to know the purge horizon per key. The per-type horizon (latest over the purged entities of the type) is conservative and reuses `by_entity_type`. Older source-level horizons still cover the whole source |
| D12 | REST delta links are followed only when they are URLs | An opaque token has no standard request form; guessing one could read the wrong data |
| D13 | Exponential backoff for failing streams, capped at 30 minutes | A source that keeps failing must not be hammered every interval, and must recover quickly after a good read |
