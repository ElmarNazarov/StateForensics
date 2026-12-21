# Acceptance: Knowledge-time completeness

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

- The Kafka connector path (ListOffsets, exact-offset consumption, read-committed) is tested
  only through the JSONL fixture path, which shares the watermark, gap and caught-up logic.
  No live-broker test was run.
- Transactional topics whose tail is a control marker can stay `partial` until a newer
  record arrives.
- `investigate` uses the knowledge time "now", not the reconciliation's `known_at`.
- Snapshot membership history is not kept. With `known_at` before the latest snapshot, its
  missing rows are unknown.
- The retention horizon is per entity type, not per key: one purged entity makes cutoffs
  before its horizon a gap for the whole entity type of that source.
