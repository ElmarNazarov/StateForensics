# Contract — runner ↔ lab fixture HTTP (sf-lab/v1)

Base path `/v1/lab`. JSON bodies. Every route except the handshake requires:

```
X-SF-Lab-Project: <project id>
X-SF-Lab-Trial:   <trial or experiment id>
Authorization:    Bearer hex(HMAC-SHA256(SF_LAB_SECRET, "sf-lab/v1\n" + project + "\n" + trial))
```

A run id must start with `<trial>-` (`[A-Za-z0-9_-]{1,120}`). A run of another project is
`404`. Unsigned or wrongly signed calls are `401`.

| Route | Body | Result |
|---|---|---|
| `GET /profile` (no auth) | — | `{profile, fixture_version, entity_type, authority_source, fingerprint, adapters{id→{kind, idempotency, description, negative_control}}, faults{id→{description, hypotheses}}, network:"isolated", outbound:"mock://outbox", auth:"hmac-sha256/sf-lab/v1"}` |
| `POST /{run}/reset` | `{entities:[EntityView], pre_fault?:[lab id]}` | `200 {run, entities}`; `400` for a non-lab id (`^[a-z][a-z0-9_]*:lab-[0-9a-f]{16,64}$`) or evidence; `429` over quota (256 runs, 64 per project, 2,000 entities) |
| `POST /{run}/actions/{adapter}` | `{logical_id, params, idempotency_key, precondition_digest?, after?:[key]}` | `200 {applied, deduplicated?, note?}`; `403` direct/manual; `404` adapter not implemented; `409` stale precondition, dependency not applied, or state conflict; `400` keyed action without key |
| `GET /{run}/state` | — | `{entities, ledger{key→count}, outbound, log, faults, restarts}` |
| `POST /{run}/restart` | `{}` | handler restart: in-memory state lost, ledger kept |
| `POST /{run}/upstream/{lab id}` | `{}` | newer authority version of the entity |
| `POST /{run}/deliver/{lab id}` | `{fault, params{expected}}` | delivers the upstream event with the typed fault (`""` = none): `{fault_acknowledged}`; `404` unknown fault |
| `DELETE /{run}` | — | `204` |
