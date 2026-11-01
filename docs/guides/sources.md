# Sources and connectors

Every source is described by a **SourceSpec v1** document
([schema](../../schemas/source/source-spec.v1.schema.json)). Every adapter is read-only.
Credentials are never written in the spec. They come from `secretRef: env://NAME` or
`secretRef: file://relative/path`, resolved inside the import root. Remote HTTP, OData and
webhook egress is denied unless the host is in `SF_ALLOW_HOSTS`.

| Adapter | Kind | Notes |
|---|---|---|
| `csv-v1`, `json-v1`, `jsonl-v1` | batch | numbers kept as text, duplicate headers rejected, malformed rows quarantined |
| `xlsx-v1` | batch | formulas quarantined, macro-enabled workbooks refused, zip-bomb limits |
| `postgres-snapshot-v1`, `mysql-snapshot-v1` | snapshot | `READ ONLY` repeatable-read transaction, approved tables only, no free-form SQL |
| `rest-v1`, `odata-v3`, `odata-v4` | pull | GET only, pagination, retry, delta tokens (v4) |
| `debezium-postgres-v1`, `debezium-mysql-v1` | CDC | offsets and transaction metadata kept, snapshot→stream boundary explicit |
| `kafka-v1` | stream | reads without a consumer group, so it never commits business offsets |
| `rabbitmq-mirror-v1` | stream | only a mirror queue, never the business queue |
| `webhook-v1` | push | HMAC `X-SF-Signature: t=<unix>,v1=<hex>`, nonce replay protection, stale timestamps refused |
| `otlp-json-v1` | batch | spans keep trace and parent links as explicit evidence |

## Minimal SourceSpec

```yaml
sourceId: warehouse
adapter: jsonl-v1
location: wms.jsonl
schemaVersion: wms-v1
scope: {entityType: reservation}
keys: {reservation: [external_order_id, line_no]}
fields:
  external_order_id: {type: id}        # ids keep leading zeros
  line_no: {type: id}
  reserved_qty: {type: integer}
time: {observedZone: UTC, eventTimeField: ts, allowedLateSeconds: 60}
completeness: declared-complete       # declared-complete | snapshot-boundary | watermark | unknown
```

Undeclared fields and unknown schema versions are quarantined. A new schema version is a
new reviewed spec.

## Completeness decides what can be confirmed

A record that is missing from a source counts as missing only if that source is complete
up to the cutoff. For a file, completeness is what the spec declares. For SQL, it is the
snapshot boundary. For a stream, it is the watermark of contiguous offsets. Otherwise the
finding is `SOURCE_GAP` or `PENDING_WINDOW`. An offset gap (for example 1, 2, 4) is
recorded as a gap and shown in the UI and API.

## OData (including 1C) limitations

- Only `GET` is ever issued. Entity sets must be listed in `scope.entitySets`.
- `$skiptoken` and `__next` pagination are followed. A page that fails after retries is
  recorded as a gap; the feed is not treated as complete.
- OData v3 has no delta token, so each pull is a full read of the scope. For large 1C
  databases, pull a narrow entity set or a filtered published view.
- Cyrillic field names are supported. Declare them in `fields` exactly as published.
- See [examples/1c-odata-mock](../../examples/1c-odata-mock).

## Event identity and lateness

- `eventId.field` gives the logical event id. A redelivery has the same content digest
  but a distinct delivery, and is deduplicated. The same offset with a different digest
  is a conflict and is quarantined.
- `eventId.causationField` (for example a handler's `causation_id`) creates an
  **explicit causation** edge. Timestamps alone never do.
- `allowedLateSeconds` plus the invariant's `lagSeconds` define the window. Inside the
  window a difference is `PENDING_WINDOW`. A late event that arrives later revises the
  finding to a new revision, and history is kept. See [examples/late-data](../../examples/late-data).
