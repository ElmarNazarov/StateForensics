# Debezium change events

- **Adapter ids:** `debezium-postgres-v1`, `debezium-mysql-v1`
- **Status:** partial
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Debezium change events (PostgreSQL or MySQL connector envelope) from approved Kafka topics, or from a JSON Lines fixture file.

## Read-only guarantees

- Consumes an existing, approved CDC pipeline; StateForensics never installs a connector against a live database.
- Partitions are read without a consumer group, so no offsets are committed to the broker.
- Offsets, transaction metadata and the snapshot-to-stream boundary are kept; offset discontinuities and retention losses are gaps.

## Configuration (SourceSpec v1)

- `location`: `kafka://host:port[,host:port]` (every broker in `SF_ALLOW_HOSTS`) or a fixture path below the import root
- `scope.topics`, `scope.entityTypeMap`
- `scope.consumerGroup` is ignored with a discovery warning: no consumer group is ever joined
- `keys`, `fields`, `eventId`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/stream.go`
- `internal/sources/egress.go`

## Tests

- `internal/sources/sources_test.go::TestDebeziumFixtureBoundaryAndOffsetGap`
- `internal/sources/routing_test.go::TestDebeziumTopicsRouteEntityTypes`
- `internal/sources/sources_test.go::TestStreamWatermarkIsReadStartOfCaughtUpRead`
- `internal/sources/sources_test.go::TestStreamRetentionBeforeReadIsGap`

## Examples

- `examples/events-demo`

## Limits

- Partial: the Debezium envelope is tested only with JSON Lines fixtures. The broker read path is the one `kafka-v1` uses (tested live against Redpanda), but no test runs a real Debezium / Kafka Connect pipeline.
