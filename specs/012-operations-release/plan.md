# Plan — Operations, scale and release

## Where it lives

- `internal/cas/cas_test.go`
- `internal/storage/store_test.go`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml`, engine JSON protocol in `crates/engine`.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.

## Measurements (sfperf)

- `benchmarks/sfperf` with `just bench-scale`, `just bench-latency`, `just bench-api`; results and
  method in `benchmarks/README.md`, artifacts in `benchmarks/results/nfr*.json|md`.
- SF-NFR-01: scaling points 100k (30.4 s) and 500k rows per side (150.9 s) measured; the 1M run
  ingested both sides but its reconciliation ran out of memory on the 15.6 GiB benchmark host
  (reference: 32 GiB) — measured-missed on this host, not measured on the reference machine.
- SF-NFR-04: local profile only (100k lines per side, lag window 0): p95 8.5 s under normal
  host load, 12.7 s under heavy contention. The team reference load is not measured.
- File store: object, lease and idempotency writes are appended to `objects.log` and compacted
  into a new generation of `objects.json` once the journal outgrows the snapshot; journal records
  of an older generation are ignored (`internal/storage/store_test.go`:
  `TestFileStoreJournalReplaysEveryWriteAfterRestart`, `TestFileStoreIgnoresJournalOfOlderGeneration`,
  `TestFileStoreJournalToleratesTornTail`, `TestFileStoreCompactsJournal`). Rewriting the whole
  snapshot per write made large local runs quadratic.
- Engine pipeline: input events, mapped events and views are moved, not copied, when the
  output needs no views, events or focus (lower peak memory; same results).
