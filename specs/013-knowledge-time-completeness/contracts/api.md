# Contract: API additions

All routes are under `/v1/projects/{project}`. The generated contract is `api/openapi.yaml`.

| Route | Body | Authorization | Result |
|---|---|---|---|
| `POST /reconciliations` | `ReconcileRequest` + `known_at` (RFC 3339, optional, not in the future) | `reconcile.run` | Job; the reconciliation records `known_at` |
| `POST /sources/{source}/checkpoints/reset` | `{partition, to: start\|cursor, cursor?}` | `source.approve` and `ops.write` | `{checkpoint, gap?, changed}`; audited `source.checkpoint.reset`; idempotent |
| `POST /gaps/{gap}/resolve` | `{note}` | `source.approve` | The gap closed by the full read that covers it, or `CONFLICT` |
| `POST /gaps/{gap}/attest` | `{evidence, loss_from, loss_to?, note?}` | `source.approve` | Gap with a pending attestation; audited `gap.attest.request` |
| `POST /gaps/{gap}/attest/approve` | `{note}` | `source.approve`, a subject other than the requester | Gap with an approved attestation; audited `gap.attest.approve` |

The CLI adds `stateforensics source checkpoint reset SOURCE --partition P --to start|cursor
[--cursor C]` and `stateforensics reconcile run --known-at T`.
