# Plan: Knowledge-time completeness

## Where it lives

- `internal/service/completeness.go`: completeness as of (cutoff, known_at), gap kinds and
  effects, closure by re-read, attestation, checkpoint reset.
- `internal/service/reconcile.go`: `known_at` resolution and pinning, known-time filtering
  of ledger events and snapshot membership.
- `internal/service/sources.go`: completeness history per read, stream watermark merge,
  Debezium snapshot state, quarantine gaps per entity type, durable gap writes, `infra_error`
  classification.
- `internal/sources/http.go`: server-driven paging, `Retry-After`, delta links, auth modes,
  declared versus heuristic completeness, gap-cursor restart.
- `internal/sources/stream.go`: start and end offsets per read, exact-offset consumption,
  read-committed isolation, caught-up watermarks per partition, retention gaps.
- `internal/sources/readerror.go`: sanitized infrastructure classification.
- `crates/diff/src/reconcile.rs`: `coverage()` with `as_of`, `allowed_late_ms`,
  `by_entity_type`; `INFRA_ERROR`.
- `crates/engine/src/pipeline.rs`: an event without `event_time` is known from its observed
  time.
- API `internal/api`, CLI `cmd/cli`, `scripts/spec/gen_openapi.py`, `api/openapi.yaml`,
  `schemas/source/source-spec.v1.schema.json` (auth).

## Contracts

- `contracts/completeness-map.md`: the per-source completeness object passed to the engine.
- `contracts/api.md`: `known_at`, checkpoint reset, gap attestation.

## Decisions

- `decisions.md`, ADR-0004.
