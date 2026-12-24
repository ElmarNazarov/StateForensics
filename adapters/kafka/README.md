# Kafka

- **Adapter ids:** `kafka-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Records from approved Kafka topics (read committed).

## Read-only guarantees

- Direct partition assignment without a consumer group: nothing is committed to the broker and business consumers are unaffected.
- Every broker, including brokers advertised later by cluster metadata, must be in `SF_ALLOW_HOSTS`.
- A read stops at the end offsets taken when it started; offsets lost to retention are gaps.

## Configuration (SourceSpec v1)

- `location`: `kafka://host:port[,host:port]`
- `scope.topics`, `scope.entityTypeMap`
- `keys`, `fields`, `eventId`, `time.allowedLateSeconds`
- `eventId.messageKeyField`: a declared field that receives the record key, so per-key order can be checked from the ledger

A message that is not one JSON object (trailing data, duplicate keys, invalid UTF-8) is quarantined with its bytes.

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/stream.go`
- `internal/sources/egress.go`

## Tests

- `internal/sources/kafka_live_test.go::TestKafkaLiveReadOnlyResume`
- `internal/sources/egress_test.go::TestKafkaDialerEnforcesAllowlist`
- `internal/sources/sources_test.go::TestStreamRetentionBeforeReadIsGap`
- `internal/sources/stream_debezium_test.go::TestStreamKeepsMessageKeyAndRejectsTrailingData`

## Limits

- The live test runs against a throwaway Redpanda broker (`just go-test-kafka`, CI job `team-profile`). Throughput: `benchmarks/stream/README.md` (SF-NFR-03, single-host simulation).
