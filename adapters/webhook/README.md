# Signed webhooks

- **Adapter ids:** `webhook-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Deliveries pushed to `POST /v1/webhooks/{project}/{source}`. Not listed in the specification's section 10 tree; documented here so the catalog covers every registered adapter.

## Read-only guarantees

- A signed body must be one JSON object or a non-empty array of objects; anything else is refused with `400` before a replay key is recorded.
- Push only: the adapter never calls the sender.
- `X-SF-Signature: t=<unix>,v1=<hex HMAC-SHA256>` with the secret from `secretRef`; stale timestamps and replayed signatures or nonces are refused.
- Replay keys live in the metadata store so every API replica sees them.

## Configuration (SourceSpec v1)

- `secretRef`: the HMAC secret
- `keys`, `fields`, `eventId`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/webhook.go`
- `internal/api/handlers.go`

## Tests

- `internal/sources/webhook_body_test.go::TestWebhookRefusesScalarAndMalformedBodies`
- `internal/sources/sources_test.go::TestWebhookSignatureReplayAndStale`
- `internal/sources/webhook_replay_test.go::TestWebhookReplayWithFreshNonceRejected`
