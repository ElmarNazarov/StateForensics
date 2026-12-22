# compose-demo@1: ERP and warehouse

- **Profile:** `compose-demo@1`
- **Fixture version:** `compose-demo@1+fixture.3`
- **Entity type:** `order_line`; authority source `erp`
- **Code:** `internal/lab/profiles.go::ComposeDemo`; served by `cmd/labsvc/main.go` with `SF_LAB_FIXTURE=compose-demo@1`

An ERP order-line system with a warehouse reservation handler. The ERP is authoritative for `quantity`; the warehouse keeps `reserved`, a durable allocation ledger (`allocated`) and a read view (`reserved_view`). It is the default profile and the one the benchmark (`benchmarks/sfbench`) and the S1 example use.

## Action adapters

| Adapter | Kind | Idempotency | Note |
|---|---|---|---|
| `warehouse.replay-reservation@1` | replay_event | keyed | replays the authoritative order event into the reservation handler |
| `warehouse.regenerate-projection@1` | regenerate_projection | natural | rebuilds `reserved` from the durable allocation ledger |
| `warehouse.backfill-reservations@1` | rerun_backfill | natural | backfills reservations from APPROVED ERP order lines |
| `warehouse.compensate-overallocation@1` | compensating_event | keyed | releases reservations above the approved quantity |
| `warehouse.recompute-view@1` | recompute_view | natural | recomputes the read view from durable reservations |
| `warehouse.naive-redelivery@1` | compensating_event | unknown | negative control: re-delivery without idempotency |
| `warehouse.cached-replay@1` | replay_event | keyed | negative control: deduplicates only in handler memory, unsafe across a restart |

Negative controls are known-unsafe adapters kept so the lab oracle can prove it catches
them; they are never valid plan actions.

## Faults (cause-injection experiments)

| Fault | Effect | Hypotheses tested |
|---|---|---|
| `handler_failure` | the handler fails and reserves nothing | downstream_processing_failure |
| `partial_failure` | the handler crashes after reserving part of the quantity | downstream_processing_failure |
| `duplicate_delivery` | the event is delivered twice to a handler without deduplication | duplicate_processing, redelivery |
| `drop_event` | the event never reaches the warehouse | unobserved_events |

## Protocol

`stateforensics-labsvc` serves the profile under `/v1/lab` (`internal/lab/labsvc.go`):
`GET /v1/lab/profile` (isolation handshake: profile name and `"network": "isolated"`), and per
run `POST {run}/reset`, `GET {run}/state`, `POST {run}/actions/{adapter}`, `POST {run}/restart`,
`POST {run}/upstream/{entity}` (newer authority version), `POST {run}/deliver/{entity}` (deliver
the upstream event, optionally with a fault) and `DELETE {run}`. Every call except the handshake carries an HMAC-SHA256 signature for its
project and trial (`SF_LAB_SECRET`).

## Deployment

Compose service `lab` in `deploy/compose/docker-compose.yml` (lab network only); the team overlay `deploy/compose/docker-compose.team.yml` routes the lab worker pool to it. Helm: `deploy/helm/stateforensics`.

## Tests

- `internal/lab/contract_test.go::TestAdapterContracts`
- `internal/lab/contract_test.go::TestManualAndDirectNeverExecute`
- `internal/lab/contract_test.go::TestFaultsInjectDocumentedEffects`
- `internal/lab/lab_test.go::TestNaiveRedeliveryWithoutWarehouseState`
- `internal/lab/auth_test.go::TestFixtureAuthenticationAndScoping`
- `internal/service/lab_evidence_test.go::TestRehearsalEvidenceTokenizedControlsAndManifest`
- `internal/service/lab_evidence_test.go::TestRehearsalOfUnsafeAdapterFails`
- `scripts/dev/lab-isolation-check.sh`
