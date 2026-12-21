# Tasks: Knowledge-time completeness

Checked = implemented and covered by the tests in `test-plan.md`.

- [x] Engine: `as_of`, `allowed_late_ms`, `by_entity_type` in coverage; `INFRA_ERROR` status and category
- [x] Engine: an event without `event_time` is known from its observed time
- [x] Service: completeness history (`completeness_state`) per read, success and failure
- [x] Service: `known_at` on the request, pinned on the reconciliation; events, completeness, gaps, closures and attestations as of `known_at`
- [x] Service: gap kinds; closure by a full re-read with a boundary (automatic and `resolve`)
- [x] Service: four-eyes accepted-loss attestation with evidence and an interval
- [x] Service: quarantine and ledger-conflict gaps per entity type
- [x] Service: gap and quarantine writes fail the read before checkpoints move (pull and webhook)
- [x] Service: Debezium snapshot in progress → `snapshot-in-progress` (partial)
- [x] Service: stream watermark = minimum over partitions of caught-up read starts; no wall-clock fallback
- [x] Service, API and CLI: checkpoint reset (audited, idempotent, forward skip opens a gap)
- [x] Connector: OData without `$top`, `Prefer: odata.maxpagesize`, location query kept, `Retry-After`
- [x] Connector: delta links (deletions, `@id`-only quarantined, expiry falls back to a full read)
- [x] Connector: a new read restarts a collection whose page failed
- [x] Connector: Basic and OAuth2 client-credentials auth, refresh on 401, credentials redacted
- [x] Connector: API completeness heuristic unless declared
- [x] Connector: Kafka start and end offsets, exact-offset consumption, read-committed, caught-up watermark, retention gaps
- [x] Connector: infrastructure classification of failed reads
- [x] 1C mock: standard `$top` and `maxpagesize`, Basic mode
- [x] Service: retention horizon per entity type (`history_purged_until_by_entity_type`), applied through `by_entity_type`
- [x] Service and daemon: consecutive read failures counted; streaming sources polled with exponential backoff
- [x] Connector: REST `deltaLink`/`delta_link` URLs followed; opaque tokens not
- [ ] Kafka path against a live broker (only the fixture path is tested; see acceptance)
