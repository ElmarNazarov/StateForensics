# RabbitMQ mirror queue

- **Adapter ids:** `rabbitmq-mirror-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Messages from a dedicated mirror queue that an operator binds to copy production traffic
(for example a second queue bound to the same fanout exchange). The specification's rule: an
independent approved mirror or test queue, never a destructive consume of the original
business queue.

## Read-only guarantees

- A queue is read only when the approved spec declares it a mirror: `scope.mirrorOf` names
  the business queue that `scope.queue` copies. The queue's name proves nothing, and the
  business queue named in `scope.mirrorOf` is never read.
- A queue that another consumer reads is refused: pulling from it would take messages away
  from that consumer.
- The queue is checked passively: StateForensics never declares, binds, purges or publishes.
  A missing queue is an error and is not created.
- Messages are pulled with `basic.get` and acknowledged on the mirror queue only after the
  ledger append and checkpoint are durable. Deliveries not committed are requeued when the
  connector closes, and are read again with the same event ids and offsets.
- A message that is not one JSON object is quarantined with its raw bytes before the ack.
- The broker host must be in `SF_ALLOW_HOSTS`; credentials come from `secretRef`.

## Configuration (SourceSpec v1)

- `secretRef`: the AMQP URL (or `location` without credentials)
- `scope.queue`: the dedicated mirror queue
- `scope.mirrorOf`: the business queue it mirrors (required, different from `scope.queue`)
- `keys`, `fields`, `eventId` (without `eventId.field` the AMQP message id, then a content digest, is the event id)

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/rabbit.go`

## Tests

- `internal/sources/rabbit_live_test.go::TestRabbitLiveMirrorReadOnly` (live broker, `just go-test-rabbitmq`, CI job `stream-live`)
- `internal/sources/sources_test.go::TestRabbitRefusesNonMirrorQueue`
- `internal/sources/egress_test.go::TestSQLAndRabbitHostsMustBeAllowlisted`

## Limits

- A mirror queue cannot re-read history: messages are gone once acknowledged, so a gap on it
  stays open until an attestation or a re-snapshot from another source closes it.
- RabbitMQ streams (`x-queue-type: stream`) are not read; a stream needs a consumer with an
  offset, which this adapter does not open.
