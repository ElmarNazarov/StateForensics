# Debezium change events

- **Adapter ids:** `debezium-postgres-v1`, `debezium-mysql-v1`
- **Status:** partial (PostgreSQL connector tested live in CI; MySQL envelope with fixtures only)
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Debezium change events (PostgreSQL or MySQL connector envelope) from approved Kafka topics, or from a JSON Lines fixture file.

## Read-only guarantees

- Consumes an existing, approved CDC pipeline; StateForensics never installs a connector against a live database.
- Partitions are read without a consumer group, so no offsets are committed to the broker.
- Offsets, transaction metadata and the snapshot-to-stream boundary are kept; offset discontinuities and retention losses are gaps.
- The event id comes from the source position (log position, transaction, table, operation) and the row key, never from the envelope: a change re-emitted after a connector restart, at a new offset with a new `ts_ms`, deduplicates; the same position with different content is a conflict.
- Transaction metadata events (`provide.transaction.metadata`, BEGIN/END) are boundary markers (`tx-begin:<id>@<offset>`, `tx-end:<id>@<offset>;events=<n>`), not records. Kafka tombstones after a delete are skipped without a gap.
- A message that is not one JSON object (trailing data, duplicate keys, invalid UTF-8) is quarantined with its bytes.

## Configuration (SourceSpec v1)

- `location`: `kafka://host:port[,host:port]` (every broker in `SF_ALLOW_HOSTS`) or a fixture path below the import root
- `scope.topics`, `scope.entityTypeMap`
- `scope.consumerGroup` is ignored with a discovery warning: no consumer group is ever joined
- `keys`, `fields`, `eventId`; `eventId.messageKeyField` keeps the Kafka record key (the key payload as canonical JSON) in a declared field

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/stream.go`
- `internal/sources/egress.go`

## Tests

- `internal/sources/sources_test.go::TestDebeziumFixtureBoundaryAndOffsetGap`
- `internal/sources/routing_test.go::TestDebeziumTopicsRouteEntityTypes`
- `internal/sources/sources_test.go::TestStreamWatermarkIsReadStartOfCaughtUpRead`
- `internal/sources/sources_test.go::TestStreamRetentionBeforeReadIsGap`
- `internal/sources/stream_debezium_test.go::TestDebeziumEventIDIgnoresEnvelopeAndOffset`
- `internal/sources/stream_debezium_test.go::TestDebeziumTransactionMetadataIsBoundary`
- `internal/sources/stream_debezium_test.go::TestStreamKeepsMessageKeyAndRejectsTrailingData`
- `internal/sources/debezium_live_test.go::TestDebeziumLiveChangeEvents` (PostgreSQL 17 + Debezium 3.3 on Kafka Connect + Redpanda, `just go-test-debezium`, CI job `stream-live`)

## Examples

- `examples/events-demo`

## Limits

- The live test `TestDebeziumLiveChangeEvents` passed in the CI job `stream-live` on `main` on 2026-12-24 (ci run 51641225837); `stream-live` is not a required check. It covers the PostgreSQL connector (snapshot, inserts, updates, deletes with their tombstones, a multi-row transaction, a schema change). The status stays partial because the MySQL envelope is tested with fixtures only; MySQL schema-change events (the schema history topic) are not read.
- A schema change shows as new fields in later events; undeclared fields are quarantined until a reviewed schema revision declares them (SF-FR-10).
