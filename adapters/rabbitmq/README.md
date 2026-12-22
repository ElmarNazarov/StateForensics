# RabbitMQ mirror queue

- **Adapter ids:** `rabbitmq-mirror-v1`
- **Status:** partial
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Messages from a dedicated mirror queue that an operator binds to copy production traffic.

## Read-only guarantees

- Only a queue whose name contains `mirror` is accepted; business queues are never consumed.
- The queue is checked passively: StateForensics never declares, binds or purges.
- Deliveries are acknowledged on the mirror queue only after the ledger append and checkpoint are durable.
- The broker host must be in `SF_ALLOW_HOSTS`; credentials come from `secretRef`.

## Configuration (SourceSpec v1)

- `secretRef`: the AMQP URL (or `location` without credentials)
- `scope.queue`
- `keys`, `fields`, `eventId`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/rabbit.go`

## Tests

- `internal/sources/sources_test.go::TestRabbitRefusesNonMirrorQueue`
- `internal/sources/egress_test.go::TestSQLAndRabbitHostsMustBeAllowlisted`

## Limits

- Partial: only the refusal paths are tested. No test reads from a live RabbitMQ broker, and a mirror queue cannot re-read history, so a gap on it stays open.
