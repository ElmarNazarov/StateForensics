# Sources and connectors

Every source is described by a **SourceSpec v1** document
([schema](../../schemas/source/source-spec.v1.schema.json)). Every adapter is read-only.

| Adapter | Kind | Notes |
|---|---|---|
| `csv-v1`, `json-v1`, `jsonl-v1` | batch | numbers kept as text, duplicate headers rejected, malformed rows quarantined |
| `xlsx-v1` | batch | formulas quarantined, macro-enabled workbooks refused, zip-bomb limits |
| `postgres-snapshot-v1`, `mysql-snapshot-v1` | snapshot | `READ ONLY` repeatable-read transaction, approved tables only, no free-form SQL; every pull is a new snapshot (see below) |
| `rest-v1`, `odata-v3`, `odata-v4` | pull | GET only, pagination, retry; every pull re-reads each finished collection in full. A v4 `@odata.deltaLink` (or REST `delta_token`) is recorded in the batch boundary but is **not** followed |
| `debezium-postgres-v1`, `debezium-mysql-v1` | CDC | offsets and transaction metadata kept, snapshot→stream boundary explicit |
| `kafka-v1` | stream | reads without a consumer group, so it never commits business offsets |
| `rabbitmq-mirror-v1` | stream | only a mirror queue, never the business queue |
| `webhook-v1` | push | HMAC `X-SF-Signature: t=<unix>,v1=<hex>`, replay protection, stale timestamps refused |
| `otlp-json-v1` | batch | spans keep trace and parent links as explicit evidence |

## Minimal SourceSpec

```yaml
sourceId: warehouse
adapter: jsonl-v1
location: wms.jsonl                    # relative to the import root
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

## Files and the import root

File adapters (`csv-v1`, `json-v1`, `jsonl-v1`, `xlsx-v1`, `otlp-json-v1`) read only below
the import root. `location` is relative to it; absolute paths, `..`, and symlinked
directories below the root are refused.

| Where | Import root |
|---|---|
| CLI, local mode | `--import-root`, else `SF_IMPORT_ROOT`, else the current directory `.` |
| API, worker, connector, MCP (no `--import-root` flag) | `SF_IMPORT_ROOT`, else `$SF_DATA_DIR/imports` (created on start) |
| Container image | `SF_IMPORT_ROOT=/imports` |
| Docker Compose | `deploy/compose/imports/` on the host (or `$SF_IMPORTS_DIR`), mounted read-only at `/imports`; files must be readable by uid 10001 |
| Helm | `imports.existingClaim`, mounted read-only at `/imports`; without it `/imports` is an empty directory |

A server refuses to start when the import root is the data directory, contains it, or lies
inside one of its reserved entries (`bootstrap-admin.token`, `cli.json`, `keys`, `secrets`,
`cas`, `meta`, `tmp`). Local CLI mode may use an import root that contains the data
directory, but every read of a reserved entry is still refused.

## Credentials: `secretRef`

Credentials are never written in the spec. `location` must not embed them either:
`user:pass@` URLs are refused, and so is any URL query parameter whose name looks like a
credential (`token`, `secret`, `password`, `signature`, `apikey`, `key`, `sig`, `auth`,
`*_key`, ...). Validation returns `400 INVALID_INPUT` on field `location`.

`secretRef` takes one of these forms:

| Form | Resolves to |
|---|---|
| `env://SF_SECRET_<PROJECT>__<NAME>` | an environment variable of the server process. `<PROJECT>` is the project id upper-cased, with every character other than A–Z and 0–9 replaced by `_`. Project `prj_01abc` and name `DSN` give `SF_SECRET_PRJ_01ABC__DSN`. |
| `file://<name>` | the file `$SF_DATA_DIR/secrets/<project-id>/<name>`, trimmed. Relative paths only; no `..`, no absolute path, no symlinked directory. |
| `vault://...` | accepted by validation, but this build has **no** Vault resolver: ingest fails with "unsupported secret reference scheme". |

A project can never name another project's env secret, a shared `SF_SECRET_*` variable
without its own project prefix, or platform configuration such as `SF_DATABASE_URL`. Every
refusal names the form to use instead, and never contains a secret value.

**Upgrading from an earlier build.** References written before the hardening are refused
at validation and at ingest, with a message naming the replacement:

- `env://ERP_DSN` → set `SF_SECRET_<PROJECT>__ERP_DSN` and use that name;
- an unscoped `env://SF_SECRET_ERP_DSN` → rename it with the project prefix;
- `file://` paths that resolved against the import root → copy the file into
  `$SF_DATA_DIR/secrets/<project-id>/` and use `file://<name>`.

Sources are validated when they are created, so a source approved before the upgrade keeps
its old reference until ingest fails. `stateforensics doctor` (and `GET /v1/ops/doctor`) has
a `source-secrets` check that lists such sources, each with the exact variable to set
(`SF_SECRET_<PROJECT>__<NAME>` for that source's project). It flags env names outside the
project's own prefix, including the unscoped `SF_SECRET_*` names an earlier build accepted,
`file://` paths outside the project's secrets directory and missing `file://` secrets. It
does not check that an env variable is set.

Each project needs its own env variables: project ids are generated, so you can name them
only after the project exists, and the server reads its environment at start, so the
`api`, `worker` and `connector` processes must be restarted after you add one. In Compose,
add `SF_SECRET_<PROJECT>__<NAME>` variables to the `environment` block and run
`docker compose up -d`. In Helm, add them as keys of the `existingSecret` Secret (every key
becomes an environment variable of the pods) and restart the pods. If projects are added at
runtime, prefer `file://<name>` under `/data/secrets/<project-id>/`, which needs no restart. `file://` secrets need the shared `/data` volume
(`persistence`); with `persistence.enabled=false`, `/data` is per pod and file secrets are
not shared.

## Egress allowlist

Every remote connection an adapter opens must go to a host listed in `SF_ALLOW_HOSTS`
(comma-separated, no spaces; deny by default). This covers HTTP, REST and OData pages and
`next` links, PostgreSQL and MySQL hosts including fallback hosts, RabbitMQ brokers, and
every Kafka broker, including brokers that cluster metadata advertises later.

- An entry is a host or `host:port`. For HTTP, REST and OData the entry must equal the
  URL's host as written, so a URL with an explicit port needs a `host:port` entry.
- `*` allows any host. Unix-socket database connections are refused unless `*` is listed.
- Redirects and `next` links are checked again on every hop. A hop to a host that is not
  listed, or from `https` to `http`, is refused. At most 10 redirects are followed.

## Validation before approval is static

`POST /v1/projects/{p}/sources/{id}/validate` (and `stateforensics source validate`) does
only static checks while the source is not approved: spec shape, adapter, keys, field
types, `secretRef` form and `location`. It opens no connection, reads no sample and
discovers no fields, and returns the warning "static checks only". Connectivity, field
discovery and the PII preview run only after a user with `source.approve` permission has
approved the source's read scopes. Approval is not four-eyes: the person who registered a
source may approve it.

## Completeness decides what can be confirmed

A record that is missing from a source counts as missing only if that source is complete
for the evaluation. For a file, completeness is what the spec declares. For SQL, it is the
snapshot boundary. For a stream, it is the watermark of contiguous offsets. Otherwise the
finding is `SOURCE_GAP` or `PENDING_WINDOW`. In addition:

- an offset gap (for example 1, 2, 4) and a page that cannot be read are recorded as gaps;
- a quarantined record opens a gap for its source until someone with `source.approve`
  resolves it, because the source has a record the ledger does not;
- a run stopped by `max_pages` before the connector reported the end is `partial`;
- a failed or interrupted read sets completeness to `unknown`;
- the watermark is the one the connector reports (the read time when it reports none).

A complete snapshot that was read in full by one run (a file read from its start, a SQL
snapshot) also records which keys the source contained. Keys missing from it are absent for
that source from that snapshot's ingest time on. At an earlier cutoff such a row was
deleted at an unknown time, and results that depend on it are `SOURCE_GAP`.

Gaps opened by retention in an earlier build ("retention purged ledger events") can be
resolved only after a fresh complete read of the source taken after the gap; `ResolveGap`
returns `CONFLICT` otherwise. For a file or SQL source that is a snapshot read in full from
its start. A stream continues at its checkpoint and never re-reads purged entities, so for
a Debezium source it is a re-snapshot read entirely after the gap: every batch from the one
in which the snapshot was in progress first up to the one that read its `last` record was
created after the gap, and none recorded an offset gap, a quarantined record or an
unfinished read. Plain Kafka and RabbitMQ streams cannot re-read their history, so such a
gap on them stays open. Current retention opens no gaps; see
[operations](operations.md#retention).

## SQL snapshots

Every pull opens a new `READ ONLY` repeatable-read transaction and reads the approved
tables from the start. Records of one read share the partition `snapshot:<read id>` and,
without `eventId.field`, get the event id `snap:<read id>:<n>`. Each read is therefore a new
set of observations: a changed row is a new observation, not a ledger conflict, and the
newest read wins. The ledger grows by one event per row per read (including the re-reads
done by `verify-current-state`) until retention prunes superseded rows, which happens only
for reads older than the project's `sanitized_days`. Reconciliation streams the whole
ledger of the rule set's sources, superseded reads included; above 5,000,000 events it
fails with `RESOURCE_LIMIT` and names the sources by event count. Read large tables less
often, or lower `sanitized_days`. The checkpoint key
is `snapshot`. Between reads, a SQL source counts as complete as of its last successful
read; a failed read makes it `unknown`.

## OData (including 1C) limitations

- Only `GET` is ever issued. Entity sets must be listed in `scope.entitySets`.
- `$skiptoken` and `__next` pagination are followed. A page that fails after retries is
  recorded as a gap and the collection is marked as a gap in its checkpoint. Later pulls
  skip that collection and report `partial`, and the API has no checkpoint reset, so such a
  collection is not read again in this build.
- Delta links are not followed: each pull re-reads finished collections in full. Without
  `eventId.field`, generated event ids include a content digest, so an unchanged item
  re-read later is a duplicate and a changed one is a new observation.
- For large 1C databases, pull a narrow entity set or a filtered published view.
- Cyrillic field names are supported. Declare them in `fields` exactly as published.
- See [examples/1c-odata-mock](../../examples/1c-odata-mock), which uses a project-scoped
  `env://SF_SECRET_<PROJECT>__ONEC_TOKEN`.

## Streaming sources stay polled

Sources with a streaming adapter (`debezium-*`, `kafka-v1`, `rabbitmq-mirror-v1`) and
sources set to `STREAMING` stay `STREAMING` whatever one run finds. A failed run (including
a cancelled job or a lost lease) records `last_error` and sets completeness to `unknown`; a
quarantined record opens a gap. `stateforensics-connector` polls every approved streaming
source every `SF_STREAM_INTERVAL_SECONDS` (default 30), and also polls streaming adapters
that an earlier build left in `FAILED` or `GAP_DETECTED`. The next good read clears the
error. There is no backoff: a stream that keeps failing is re-polled every interval. A
snapshot or file source whose read fails is `FAILED` until it is read again.

Every ingest batch, pull or webhook push, carries `revision`, from a monotonic per-source
counter (`batch_revision` on the source). The source also records `history_purged_until` once
retention has pruned its history.

## Webhooks

`POST /v1/webhooks/{project}/{source-id}` accepts a delivery for an approved `webhook-v1`
source. The signature is `X-SF-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret,
"<t>." + body)>`, with the secret from `secretRef`.

| Response | When |
|---|---|
| `401` | bad signature, or timestamp more than 5 minutes from server time |
| `409` | replay: the same signature was already ingested, or the `X-SF-Nonce` was already used |
| `403` | the secret cannot be resolved (the server log names the reason, never the value) |
| `404` | unknown, unapproved, paused or stopped source |

Replay protection is keyed on the signature, which the sender cannot vary without the
secret. `X-SF-Nonce` is optional and not signed: a reused nonce is refused, but a new nonce
never makes a replayed signature acceptable. Replay keys are kept in the metadata store, so
every API replica sees them; they expire after 10 minutes and the retention job deletes
them (also for projects under legal hold). A delivery that
passed verification but could not be ingested releases its keys, so the sender may retry
the same signed body; a delivery that was ingested is refused as a replay.

## Event identity and lateness

- `eventId.field` gives the logical event id. A redelivery has the same content digest
  but a distinct delivery, and is deduplicated. The same offset with a different digest
  is a conflict and is quarantined.
- `eventId.causationField` (for example a handler's `causation_id`) creates an
  **explicit causation** edge. Timestamps alone never do. A causation reference may be
  source-qualified as `<source>:<event id>`. A bare id that matches events in several
  sources, or that reads both as a literal id and as `<source>:<id>` naming different
  events, is flagged `ambiguous_causation_ref` and is not used as causation.
- `allowedLateSeconds` plus the invariant's `lagSeconds` define the window. Inside the
  window a difference is `PENDING_WINDOW`. A late event that arrives later revises the
  finding to a new revision, and history is kept. See [examples/late-data](../../examples/late-data).
- Cutoff semantics (which events count at a cutoff) are described in
  [rules](rules.md#cutoffs).
