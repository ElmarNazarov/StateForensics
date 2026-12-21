# Sources and connectors

Every source is described by a **SourceSpec v1** document
([schema](../../schemas/source/source-spec.v1.schema.json)). Every adapter is read-only.

| Adapter | Kind | Notes |
|---|---|---|
| `csv-v1`, `json-v1`, `jsonl-v1` | batch | numbers kept as text, duplicate headers rejected, malformed rows quarantined |
| `xlsx-v1` | batch | formulas quarantined, macro-enabled workbooks refused, zip-bomb limits |
| `postgres-snapshot-v1`, `mysql-snapshot-v1` | snapshot | `READ ONLY` repeatable-read transaction, approved tables only, no free-form SQL; every pull is a new snapshot (see below) |
| `rest-v1`, `odata-v3`, `odata-v4` | pull | GET only, pagination, retry; the next pull follows a collection's OData v4 `@odata.deltaLink` or REST `deltaLink`/`delta_link` URL, and otherwise re-reads each finished collection in full. An opaque REST `delta_token` is recorded in the batch boundary but is not followed |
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
approved the source's read scopes. Approval is not four-eyes: the person who registered a
source may approve it.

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
  `?query`) is followed the same way; an opaque `delta_token` is not, and such sources
  re-read collections in full. Without `eventId.field`, generated event ids include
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
