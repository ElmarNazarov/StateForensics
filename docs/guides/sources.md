# Sources and connectors

Every source is described by a **SourceSpec v1** document
([schema](../../schemas/source/source-spec.v1.schema.json)). Every adapter is read-only.

| Adapter | Kind | Notes |
|---|---|---|
| `csv-v1`, `json-v1`, `jsonl-v1` | batch | numbers kept as text, duplicate headers rejected, malformed rows quarantined; CSV may declare `format.encoding` |
| `xlsx-v1` | batch | every sheet in `scope.tables` is read, formulas quarantined, macro-enabled workbooks refused, zip-bomb limits |
| `postgres-snapshot-v1`, `mysql-snapshot-v1` | snapshot | `READ ONLY` consistent-snapshot transaction, approved tables only, read-only role required, no free-form SQL; every pull is a new snapshot (see below) |
| `rest-v1`, `odata-v3`, `odata-v4` | pull | GET only, pagination, retry; the next pull follows a collection's OData v4 `@odata.deltaLink` or REST `deltaLink`/`delta_link` URL, or sends a REST source's opaque delta token back as `delta` declares, and otherwise re-reads each finished collection in full; a `200` page without its collection array is a gap |
| `debezium-postgres-v1`, `debezium-mysql-v1` | CDC | offsets and transaction metadata kept (BEGIN/END markers as boundaries), snapshot→stream boundary explicit, event ids from the source position so restart re-emissions deduplicate |
| `kafka-v1` | stream | reads without a consumer group, so it never commits business offsets |
| `rabbitmq-mirror-v1` | stream | only a queue the spec declares a mirror (`scope.mirrorOf`) and no other consumer reads, never the business queue; ack after commit |
| `webhook-v1` | push | HMAC `X-SF-Signature: t=<unix>,v1=<hex>`, replay protection, stale timestamps refused |
| `otlp-json-v1` | batch | OTLP JSON trace export files (the specified trace import; no receiver); spans keep trace and parent links as explicit evidence |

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
| `vault://<path>[#<field>]` | HashiCorp Vault KV version 2: the field (default `value`) of the secret at `<mount>/data/<prefix>/<project-id>/<path>` (defaults `secret` and `stateforensics`). The server adds the project id, so a path is always relative to the project's own prefix; segments are letters, digits, `.`, `_`, `-`, without `..`. Needs `SF_VAULT_ADDR` and `SF_VAULT_TOKEN_FILE` (see [operations](operations.md#configuration)); without them resolution fails with a message naming those settings. |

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
for the evaluation. Completeness is recorded per read, so a reconciliation can be evaluated
as of a knowledge time (see [rules](rules.md#cutoffs) and
[ADR-0004](../adr/0004-knowledge-time-cutoffs.md)).

| Source | Complete when | Bound (`as_of` or watermark) |
|---|---|---|
| file | the spec declares `declared-complete` or `snapshot-boundary` and the file was read from its start | start of the read |
| SQL | every read (`READ ONLY` snapshot) | start of the read |
| REST/OData | only with `completeness: declared-complete` in the approved spec; otherwise `heuristic` | start of the read |
| Kafka / Debezium | every partition caught up with the end offset it had when a read started | start of the latest caught-up read, minimum over partitions |
| Debezium snapshot in progress | never (`snapshot-in-progress`, treated as partial) | none |

A complete source is complete **only as of its bound**. At a cutoff after the bound, a
difference stays `PENDING_WINDOW` and an absence stays `SOURCE_GAP` until a later read
covers the cutoff. The bound is lowered by the clock uncertainty and by
`time.allowedLateSeconds`. In addition:

- offset discontinuities (for example 1, 2, 4), offsets lost to retention before they were
  read, and pages that cannot be read are recorded as gaps;
- a quarantined record opens a gap for its source and entity type. A rule that does not read
  that entity type of the source is not affected. A record whose type is unknown blocks the
  whole source;
- a run stopped by `max_pages` before the connector reported the end is `partial`;
- a read that failed for a data reason (missing file, bad page) records `unknown`. A read
  that could not happen at all records `infra_error` with a sanitized cause (`network`,
  `timeout`, `auth`, `tls`), and results that depend only on such sources are `INFRA_ERROR`.
  Both count as not complete. The cause is also shown as `last_error_code` on the source;
- gaps and quarantined records are stored before the checkpoints move. If they cannot be
  stored, the read fails and the next read finds them again.

A complete snapshot that was read in full by one run (a file read from its start, a SQL
snapshot) also records which keys the source contained. Keys missing from it are absent for
that source from that snapshot's ingest time on. At an earlier cutoff such a row was
deleted at an unknown time, and results that depend on it are `SOURCE_GAP`. Only the latest
snapshot's membership is kept: with a `known_at` before that snapshot, missing keys are
unknown.

### Closing a gap

A gap is closed only by a **later full read** of the source. The start of that read is the
gap's boundary: cutoffs from the boundary on are covered again, and earlier cutoffs keep the
gap. A full read is one of these:

- a file or SQL snapshot read from its start;
- a REST/OData read of every collection without a failed page or a quarantined record;
- a stream read from offset 0 of every partition (for example after a
  [checkpoint reset](#checkpoint-reset) to `start`) that caught up without gaps;
- for a Debezium source, a complete re-snapshot taken entirely after the gap.

Closing is automatic at the end of the ingest that performs the full read.
`POST /gaps/{gap}/resolve` only looks for such a read. Without one
it returns `CONFLICT`: a note never closes a gap. Plain Kafka and RabbitMQ streams cannot
re-read history lost to retention, so such a gap on them stays open.

A loss that cannot be re-read can be **bounded** by a four-eyes accepted-loss attestation
(API only; there is no CLI command):

```sh
# needs source.approve; evidence and the loss interval are required
curl -X POST .../gaps/$GAP/attest -d '{"evidence":"broker log: offsets 3-4 were test traffic","loss_from":"2026-12-19T10:00:00Z","loss_to":"2026-12-19T10:10:00Z"}'
# a different subject with source.approve
curl -X POST .../gaps/$GAP/attest/approve -d '{"note":"checked"}'
```

An approved attestation does not close the gap. Cutoffs inside `[loss_from, loss_to]`
stay incomplete, so no absence there is ever confirmed. Cutoffs outside the interval are no
longer affected. Both steps are audited (`gap.attest.request`, `gap.attest.approve`).

### Checkpoint reset

`stateforensics source checkpoint reset SOURCE --partition P --to start|cursor [--cursor C]`
(API `POST /sources/{source}/checkpoints/reset`) moves one checkpoint. It needs both
`source.approve` and `ops.write`, is audited (`source.checkpoint.reset`), and does nothing
when the checkpoint is already there. It is refused while a snapshot is being taken.

- `--to start` re-reads the partition from the beginning: for a stream that re-reads
  retained offsets (a changed record at an old offset becomes a ledger conflict); for an
  OData collection it re-reads the collection.
- `--to cursor` moving back re-reads data and opens no gap. Moving forward past unread data
  opens a `checkpoint_skip` gap.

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

## REST and OData (including 1C)

- Only `GET` is ever issued (plus the OAuth2 token request below). Entity sets must be
  listed in `scope.entitySets`. A query in `location` (for example a published filter) is
  kept on every collection request.
- `$top` is never sent, because in OData it caps the total. The connector asks for
  server-driven pages with `Prefer: odata.maxpagesize` and follows `$skiptoken`,
  `@odata.nextLink` and `__next` links only. `429` and `503` responses are retried, and
  `Retry-After` is honoured (capped at 60 seconds).
- A page that still fails is recorded as an `unreadable_page` gap. The next pull reads that
  collection again from its start, and a read without failures closes the gap.
- OData v4 delta links (`@odata.deltaLink`) are followed by the next pull. Removed entries
  (`@removed`, `@odata.removed`, `$deletedEntity`) that carry the key properties become
  deletions, and removed entries with only an `@id` are quarantined. A delta link the server
  rejects with a `4xx` (other than `401`/`403`/`429`) falls back to a full read. A `rest-v1`
  response that carries a `deltaLink` or `delta_link` URL (absolute, root-relative or a
  `?query`) is followed the same way. An opaque token (`delta_token`, or the field
  `delta.tokenField` names) is sent back by the next pull as the query parameter
  `delta.queryParam` or the header `delta.header`; `410 Gone` re-reads the collection in
  full, another `4xx` refusal is a gap closed by the next full read. Without `delta` the
  token is recorded but not sent, and such sources re-read collections in full. Without `eventId.field`, generated event ids include
  a content digest, so an unchanged item re-read later is a duplicate and a changed one is a
  new observation.
- Completeness is `heuristic` unless the approved spec declares
  `completeness: declared-complete`: page-based reads can shift rows between pages.
- If every first request of a pull fails (connection refused, `401`/`403`, `5xx` after
  retries, failed token request), the pull fails with an `infra_error` instead of recording
  gaps.
- For large 1C databases, pull a narrow entity set or a filtered published view.
- Cyrillic field names are supported. Declare them in `fields` exactly as published.
- See [examples/1c-odata-mock](../../examples/1c-odata-mock), which uses a project-scoped
  `env://SF_SECRET_<PROJECT>__ONEC_TOKEN`.

### Authentication

`secretRef` resolves the credential, and `auth.type` says how it is used:

| `auth.type` | Secret value | Request |
|---|---|---|
| `bearer` (default) | token | `Authorization: Bearer <token>` |
| `basic` | `user:password` (split at the first `:`) | HTTP Basic, as 1C publications use |
| `oauth2-client-credentials` | `client_id:client_secret` | `POST auth.tokenUrl` with `grant_type=client_credentials` and `auth.scopes`. The access token is kept in memory only and fetched again once on `401` |

```yaml
auth: {type: oauth2-client-credentials, tokenUrl: "https://idp.example/token", scopes: [orders.read]}
```

The token URL must be on the egress allowlist and use the scheme of `location`. Credentials
and tokens are redacted from errors and gaps.

## Streaming sources stay polled

Kafka and Debezium reads take, at their start, each partition's earliest retained offset
and its end offset (the last stable offset: transactions are read committed). Each partition
is consumed from its checkpoint without a consumer group, and nothing is committed to the
broker. A read stops when every partition reaches the end offset it had at the start. It also
stops when a poll returns nothing, and then stays `partial`. The watermark is the start of
the latest read that caught up, and the source watermark is the minimum over partitions.
Offsets deleted by retention before they were read are a `retention` gap. A topic whose last
records are transaction markers may stay `partial` until a newer record arrives.

Sources with a streaming adapter (`debezium-*`, `kafka-v1`, `rabbitmq-mirror-v1`) and
sources set to `STREAMING` stay `STREAMING` whatever one run finds. A failed run (including
a cancelled job or a lost lease) records `last_error` and sets completeness to `unknown`; a
quarantined record opens a gap. `stateforensics-connector` polls every approved streaming
source every `SF_STREAM_INTERVAL_SECONDS` (default 30), including streaming sources in
`FAILED` or `GAP_DETECTED`. The next good read clears the error. A source records
`consecutive_failures` and `last_failed_at`; while its reads keep failing, it is polled again
only one interval after the first failure, then after twice as long with every further
failure, up to 30 minutes (or the interval, if that is longer). A successful read resets
the count. A snapshot or file source whose
read fails is `FAILED` until it is read again.

Every ingest batch, pull or webhook push, carries `revision`, from a monotonic per-source
counter (`batch_revision` on the source). The source also records `history_purged_until` once
retention has pruned its history, and the same horizon per entity type
(`history_purged_until_by_entity_type`).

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
  window a difference is `PENDING_WINDOW`. `allowedLateSeconds` also lowers the source's
  completeness bound, so a cutoff less than that far before the latest read stays pending. A late event that arrives later revises the
  finding to a new revision, and history is kept. See [examples/late-data](../../examples/late-data).
- Cutoff semantics (which events count at a cutoff) are described in
  [rules](rules.md#cutoffs).
