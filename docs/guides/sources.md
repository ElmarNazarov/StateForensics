# Sources and connectors

Every source is described by a **SourceSpec v1** document
([schema](../../schemas/source/source-spec.v1.schema.json)). Every adapter is read-only.

| Adapter | Kind | Notes |
|---|---|---|
| `csv-v1`, `json-v1`, `jsonl-v1` | batch | numbers kept as text, duplicate headers rejected, malformed rows quarantined; CSV may declare `format.encoding` |
| `xlsx-v1` | batch | every sheet in `scope.tables` is read, formulas quarantined, macro-enabled workbooks refused, zip-bomb limits |
| `postgres-snapshot-v1`, `mysql-snapshot-v1` | snapshot | `READ ONLY` consistent-snapshot transaction, approved tables only, read-only role required, no free-form SQL; every pull is a new snapshot (see below) |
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
reviewed [revision](#schema-versions-and-revisions) of the spec.

### Entity types

Every record gets its entity type from the spec, never by guessing:

1. `scope.entityTypeMap` maps a SQL table or XLSX sheet (`scope.tables`), a Debezium or Kafka
   topic (`scope.topics`) or an OData entity set (`scope.entitySets`) to an entity type
   declared in `keys`;
2. otherwise `scope.entityType`;
3. otherwise the only type in `keys`.

A spec whose `keys` declare several types must set `scope.entityType` or map every table,
topic or entity set of its scope; validation refuses it otherwise. A record that still has no
type is quarantined as `unknown_entity_type`.

```yaml
adapter: postgres-snapshot-v1
scope:
  tables: [orders, order_lines]
  entityTypeMap: {orders: order, order_lines: order_line}
keys: {order: [order_no], order_line: [order_no, line]}
```

### File encodings and limits

`csv-v1` reads UTF-8 by default. A file in another encoding declares it, and is decoded to
UTF-8 before parsing; the batch boundary records the encoding:

```yaml
format: {encoding: windows-1251}       # utf-8 | windows-1251 | latin1
```

Without the declaration, bytes that are not UTF-8 are quarantined as `invalid_utf8`.
`limits.maxRows` stops every file adapter (CSV, JSON, JSONL, XLSX, OTLP) and SQL snapshots
after that many rows, rejected rows included; `limits.maxBytes` and `limits.maxColumns`
apply as before.

## Source lifecycle

Every state change goes through one transition table (`domain.SourceTransitions`) and is
audited (`source.state`, with `from` and `to`); a requested change outside the table is
refused with `409 CONFLICT`. Approval and revocation are flags of the source, not states;
revoking also stops it.

| State | Entered when |
|---|---|
| `CREATED` | the source is registered, a read ended normally, or its open gaps were resolved |
| `VALIDATING` | a connection test runs; afterwards the source returns to its earlier state, or `FAILED` |
| `SNAPSHOTTING` / `STREAMING` | a read runs (`STREAMING` stays while a streaming source is polled) |
| `QUARANTINED` | a snapshot or file read quarantined records; it is left when the gaps are resolved or the records are reprocessed |
| `GAP_DETECTED` | a read found an offset gap or an unreadable page |
| `STOPPING` | a stop was requested while a snapshot is read; the read ends after the page in progress (completeness `partial`), then `STOPPED` |
| `PAUSED`, `STOPPED`, `FAILED` | as named; a read or validation never overrides a pause or stop requested meanwhile |

## Schema versions and revisions

Approving a source records its `schemaVersion` as an immutable schema version
(`GET /v1/projects/{p}/sources/{id}/schema-versions`). To change the spec of an approved
source (a new schema version, mapping, scope or limits) propose a revision; a member other
than its author approves it:

```sh
POST /v1/projects/{p}/sources/{id}/revisions               # {"spec": {...}, "reason": "..."}
POST /v1/projects/{p}/sources/{id}/revisions/{rev}/approve
```

Approval keeps the source id, approval, checkpoints and ledger history. It applies only to
the spec the revision was proposed against. A proposal is refused when:

- it changes `sourceId` or `adapter`;
- it changes fields, keys, the entity type mapping or `schemaVersionField` without a new
  `schemaVersion`, or redefines an existing version;
- the new version breaks the current spec's `schemaCompatibility`: `backward` (default; keys
  unchanged, no field removed or retyped, new fields allowed), `full` (keys and fields
  unchanged) or `none`.

Records whose version is not approved stay quarantined (`unknown_schema_version`). With
`schemaVersionField` each record carries its own version (for example a `schema` column), so
records of every approved version are read side by side, each with the fields of its own
version; without it every record carries the spec's `schemaVersion`.

### Quarantine raw buffer and reprocessing

When the project keeps raw data (`retention.raw_days > 0`) each quarantined input is kept
in the restricted CAS namespace (at most 64 KiB per input) until its quarantine record
expires after `raw_days`. `GET .../sources/{id}/quarantine/{record}/raw` returns it only to
members with `evidence.raw.read` (the owner role; never service tokens), and every read is
audited. After an approved revision,
`POST .../sources/{id}/quarantine/reprocess` (`source.ingest`, optional `{"ids": [...]}`)
normalizes the buffered records again with the current spec and appends them in a new batch
(method `quarantine-reprocess`). Reprocessed records are marked `reprocessed`, a batch's
quarantine gap is resolved once all of its records are reprocessed, and records that fail
again are quarantined in the new batch. Rejected file rows (`raw_kind: row`) can be read but
not reprocessed: fix the file and read it again.

Field types are `string`, `id`, `decimal`, `integer`, `bool`, `timestamp`, `date`, and the
collections `list` and `set`, which read a JSON array of scalars (in CSV, a cell holding a
JSON array). A collection names its element type in `items`, for example
`tags: {type: set, items: {type: string}}`; the element's `unit`, `scale` and `nullTokens`
apply to each element. A `list` keeps order; a `set` is stored in canonical order with
duplicates removed, so `["b","a","a"]` and `["a","b"]` are the same value. Nested arrays,
objects and collection elements are refused (quarantined), and key fields must be scalar.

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

**Unsupported forms** are refused at validation and at ingest, with a message naming the
replacement:

- `env://ERP_DSN` → set `SF_SECRET_<PROJECT>__ERP_DSN` and use that name;
- an unscoped `env://SF_SECRET_ERP_DSN` → rename it with the project prefix;
- a `file://` path outside the project's secrets directory → copy the file into
  `$SF_DATA_DIR/secrets/<project-id>/` and use `file://<name>`.

`stateforensics doctor` (and `GET /v1/ops/doctor`) has a `source-secrets` check that lists
stored sources whose reference cannot resolve, each with the exact variable to set
(`SF_SECRET_<PROJECT>__<NAME>` for that source's project). It flags env names outside the
project's own prefix, including unscoped `SF_SECRET_*` names, `file://` paths outside the
project's secrets directory and missing `file://` secrets. It does not check that an env
variable is set.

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
approved the source's read scopes. Approval is four-eyes: the member who registered a source
cannot approve it (`403 POLICY_DENIED`), unless the deployment allows self-approval
(`SF_ALLOW_SELF_APPROVAL=true`, or local CLI mode on a file store), in which case the approval
is audited as `self_approved`. There is no per-project switch.

A connection test of an approved source (`validate`) checks privileges, discovers the
approved tables or fields and keeps the result as the source profile
(`GET /v1/projects/{p}/sources/{id}/profile`; for SQL: column types, nullability and exact row
counts). A SQL login that can write to an approved table (PostgreSQL INSERT, UPDATE, DELETE
or TRUNCATE; MySQL any write or DDL grant on `*.*`, the database or the table, including
through roles) is refused; so is a login whose privileges cannot be read.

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

A complete snapshot shows its source as of the time it was taken (the start of the run that
read it), not as of a later cutoff. At a cutoff after that time the source is comparable only
up to min(cutoff, snapshot time): it is passed to the engine as a watermark at the snapshot
time, so a difference that rests on changes observed elsewhere after the snapshot is
`PENDING_WINDOW`, not `CONFIRMED_MISMATCH`. Read the source again to compare at a later
cutoff. At a cutoff at or before the snapshot time the source stays complete.

## SQL snapshots

Every pull opens a new `READ ONLY` transaction and reads the approved tables from the start.
PostgreSQL uses a repeatable-read transaction and records `pg_snapshot`; MySQL pins one
connection, runs `START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY` and records the GTID
set before and after when GTID mode is on. The boundary also records each table's row count
and column types. Records of one read share the partition `snapshot:<read id>` and,
without `eventId.field`, get the event id `snap:<read id>:<n>`. Each read is therefore a new
set of observations: a changed row is a new observation, not a ledger conflict, and the
newest read wins.

A read appends only rows that are new, changed against their newest ledger event, or back
after being absent from the previous complete read; unchanged rows are counted in the
batch's `unchanged`. Each read keeps a membership manifest (sanitized artifact, expiring
after `sanitized_days`): the tokenized key and row digest of every row it saw, and the keys
the previous complete read had and this one lacks (`deleted`, counted in the batch's
`deleted`). Absence still comes from snapshot membership, which includes unchanged rows. No
delete event is written to the ledger. Reconciliation streams the whole ledger of the rule
set's sources, superseded events included. Above the project's event budget
(`SF_MAX_EVENTS`, default 5,000,000, which a project admin may lower with
`PUT /v1/projects/{p}/limits`) it fails with `RESOURCE_LIMIT` and names the sources by event
count. Read large tables less often, or lower `sanitized_days`. The checkpoint key
is `snapshot`. Between reads, a SQL source counts as complete up to the time of its last
successful read (see above); a failed read makes it `unknown`.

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
source every `SF_STREAM_INTERVAL_SECONDS` (default 30), including streaming sources in
`FAILED` or `GAP_DETECTED`. The next good read clears the error. There is no backoff: a
stream that keeps failing is re-polled every interval. A snapshot or file source whose
read fails is `FAILED` until it is read again.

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
