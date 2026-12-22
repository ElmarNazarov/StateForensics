# shipping-demo@1: orders and shipping

- **Profile:** `shipping-demo@1`
- **Fixture version:** `shipping-demo@1+fixture.1`
- **Entity type:** `shipment`; authority source `orders`
- **Code:** `internal/lab/profiles.go::ShippingDemo`; served by `cmd/labsvc/main.go` with `SF_LAB_FIXTURE=shipping-demo@1`

A non-ERP profile: an order service is authoritative for a shipment's item count and status; the shipping service keeps `items`, `status`, a durable manifest (`manifest_items`) and a tracking read view (`tracking_view`). It shows the lab is not tied to one domain.

## Action adapters

| Adapter | Kind | Idempotency | Note |
|---|---|---|---|
| `shipping.replay-order-event@1` | replay_event | keyed | replays the order event into the shipping handler |
| `shipping.rebuild-manifest@1` | regenerate_projection | natural | rebuilds the item count from the durable manifest |
| `shipping.resync-backfill@1` | rerun_backfill | natural | resyncs shipments from the order service |
| `shipping.cancel-compensation@1` | compensating_event | keyed | cancels a shipment whose order was cancelled |
| `shipping.recompute-tracking-view@1` | recompute_view | natural | recomputes the tracking view from the shipment status |
| `shipping.naive-status-push@1` | replay_event | unknown | negative control: pushes the order again without deduplication |

Negative controls are known-unsafe adapters kept so the lab oracle can prove it catches
them; they are never valid plan actions.

## Faults (cause-injection experiments)

| Fault | Effect | Hypotheses tested |
|---|---|---|
| `drop_event` | the order event never reaches the shipping service | unobserved_events |
| `handler_failure` | the handler updates the status but fails before recording items | downstream_processing_failure |
| `duplicate_delivery` | the order event is processed twice | duplicate_processing, redelivery |

## Protocol

`stateforensics-labsvc` serves the profile under `/v1/lab` (`internal/lab/labsvc.go`):
`GET /v1/lab/profile` (isolation handshake: profile name and `"network": "isolated"`), and per
run `POST {run}/reset`, `GET {run}/state`, `POST {run}/actions/{adapter}`, `POST {run}/restart`,
`POST {run}/upstream/{entity}` (newer authority version), `POST {run}/deliver/{entity}` (deliver
the upstream event, optionally with a fault) and `DELETE {run}`. Every call except the handshake carries an HMAC-SHA256 signature for its
project and trial (`SF_LAB_SECRET`).

## Deployment

Compose service `lab-shipping` in `deploy/compose/docker-compose.yml` (lab network only).

## Tests

- `internal/lab/contract_test.go::TestAdapterContracts`
- `internal/lab/contract_test.go::TestFaultsInjectDocumentedEffects`
- `internal/service/lab_evidence_test.go::TestRehearsalEvidenceTokenizedControlsAndManifest`
