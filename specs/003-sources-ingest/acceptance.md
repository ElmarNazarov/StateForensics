# Acceptance — Read-only sources and ingestion ledger

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

- SF-FR-04 and SF-T-04: proposed for **verified** by the sources-breadth work package; the live
  SQL tests run only with `just go-test-sql` (Docker), not in `just test` or CI.
- Campaign lifecycle states (VALIDATING, QUARANTINED, STOPPING for campaigns) are not part of this
  feature folder's work; only the source lifecycle is done.
- SQL snapshot deletions are recorded in the membership manifest, not as ledger delete events
  (decision D-03).
