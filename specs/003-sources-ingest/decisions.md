# Decisions — Read-only sources and ingestion ledger

Each decision names the requirement or limit it addresses, what was chosen and why, and what was left out.

## D-01 Entity type routing is declared, never guessed

Requirements: SF-FR-02, SF-FR-04, SF-NFR-05.

- The entity type of a record comes from `scope.entityTypeMap` for its table (SQL, XLSX sheet), topic
  (Debezium, Kafka) or entity set (REST, OData), else `scope.entityType`, else the only key type.
- With several key types and no declaration the connector assigns no type, and the service quarantines
  the record as `unknown_entity_type`. This happens the same way on every read: a type is never picked by
  map iteration order.
- `ValidateSpec` refuses a spec that declares several key types unless it sets `scope.entityType` or maps
  every table, topic or entity set of its scope. It also refuses map entries that point outside the scope
  or to types not declared in keys, and a map on an adapter that has nothing to route by.
- XLSX now reads every sheet listed in `scope.tables`, not only the first, so each sheet can be routed.

## D-02 Source lifecycle is a table with a guard

Scope: the source lifecycle (campaign lifecycle states are out of scope here).

- `domain.SourceTransitions` is the transition table and `CanTransitionSource` is its guard. Every state
  change is audited as `source.state` with `from` and `to`.
- VALIDATING is entered by a connection test. Afterwards the source returns to the state it came from,
  or to FAILED.
- QUARANTINED: a snapshot or file read that quarantined records ends here. The source leaves it when its
  quarantine gaps are resolved or the records are reprocessed. Streaming sources stay STREAMING
  (unchanged behaviour), because the gap carries the problem.
- STOPPING: a stop requested while a snapshot is read. The read ends after the page in progress (that
  page's checkpoint is committed and completeness is `partial`), and then the source becomes STOPPED.
- A user transition outside the table is refused with CONFLICT. An internal step (read, validation)
  never overrides a stop or pause requested meanwhile.

## D-03 SQL snapshot dedup without DELETE events

Limit addressed: the SQL ledger grew by one event per row on every read.

- Baseline: the newest ledger event per entity key. A row whose state digest equals the baseline is not
  appended; `batch.unchanged` counts it.
  - The state digest leaves out the read-scoped event id, partition, offset and observed time.
  - The newest event already carries the same state, so the engine projects exactly the same thing.
- Rows that are new or changed are appended. A row that was missing from the previous complete snapshot
  is also appended, even if unchanged, so that its return is a ledger observation.
- Each read stores a membership manifest as a sanitized artifact (expires after `sanitized_days`).
  - It records the entity key reference (entity type plus tokenized key, never the raw key) and the row
    digest of every row seen.
  - It lists explicitly, as `deleted`, the keys of the previous complete snapshot that a complete read no
    longer contains.
  - The batch boundary references it (`membership_digest`, `membership_artifact`, `membership_rows`), and
    `batch.deleted` counts the deletions.
- Absence semantics are unchanged: snapshot membership is still every row seen, unchanged rows included.
- Retention is unchanged: it still keeps each entity's newest event.
- No DELETE ledger event is appended for a missing row. The engine orders a source's events by event
  time. A row restored with its old `updated_at` would sort before such a delete, and the row would stay
  absent while it is present. Absence keeps coming from snapshot membership, as before.

## D-04 Schema history: immutable versions, four-eyes revisions, policy of the current spec

Requirement: SF-FR-10.

- Source approval records the approved spec's version in `schema_version` (id `<source>|<version>`).
  Versions are immutable.
- A revision (`POST /sources/{id}/revisions`) proposes a new spec, and a member other than its author
  approves it (four-eyes, with the same deployment self-approval switch as rule sets).
- Approval applies only to the spec the revision was proposed against (`base_spec_hash`). It keeps the
  source id, approval, checkpoints and ledger history, and records the new version.
- Rules checked when a revision is proposed:
  - `sourceId` and `adapter` are immutable.
  - Changing fields, keys, the entity type mapping or `schemaVersionField` needs a new `schemaVersion`.
  - A new version must not redefine an existing one.
  - The new version must satisfy the compatibility rule of the current spec:
    - `backward` (the default): keys unchanged, no field removed or retyped, fields may be added.
    - `full`: keys and field names and types unchanged.
    - `none`: no restriction.
  - Using the current spec's rule means a revision cannot relax the rule that judges it.
- Records carry a version: the spec's own, or the value of the declared `schemaVersionField` (a missing
  value is the empty version).
  - Each record is normalized with the approved version it carries.
  - Any other version is quarantined as `unknown_schema_version`, so nothing is silently reinterpreted.

## D-05 Quarantine raw buffer and reprocessing

Requirements: SF-FR-10, SF-NFR-12.

- What is buffered: when the project keeps raw data (`retention.raw_days > 0`), each quarantined input is
  stored in the restricted CAS namespace.
  - Connector raw records are buffered as `record`, which can be re-normalized.
  - Rejected file rows are buffered as `row`, for inspection only.
  - At most 64 KiB is kept per input. The input expires with its quarantine record after `raw_days`.
- Reading raw input: needs the new `evidence.raw.read` permission (owner role only, never service tokens),
  and every read is audited (`quarantine.raw.read`).
- Reprocessing (`POST /sources/{id}/quarantine/reprocess`, permission `source.ingest`):
  - Buffered records are re-normalized with the current approved spec. They keep their own version when
    `schemaVersionField` is declared; otherwise they are re-tagged with the current version.
  - The results are appended in a new batch with method `quarantine-reprocess`.
  - The old records are marked `reprocessed` and point to that batch. Records that fail again are
    quarantined anew in the reprocess batch, which opens its own gap.
  - A batch's quarantine gap is resolved once every one of its quarantined records has been reprocessed.

## D-06 Source approval is four-eyes

Admitted limit: self-approval of sources.

- The registrant of a source (`created_by`) cannot approve it.
- The deployment switch that permits self-approval of rule sets also governs sources: `AllowSelfApproval`
  is on only for local personal mode or with `SF_ALLOW_SELF_APPROVAL=true`. When on, the approval is
  audited as `self_approved`.
- There is no per-project override. A project setting would let the same owner switch four-eyes off for
  their own source.

## D-07 Reconciliation event budget is configurable

Admitted limit: fixed event budget.

- `SF_MAX_EVENTS` sets the deployment value (default 5,000,000), which is both the default and the
  maximum.
- A project admin can set a lower or equal `reconcile_event_budget` (`PUT /v1/projects/{p}/limits`,
  audited). 0 restores the default.
- `/v1/capabilities` shows the deployment default, the maximum and the override endpoint.

## D-08 CSV encodings and uniform row limits

Requirements: SF-FR-03, SF-T-03.

- Encodings: `format.encoding` declares `utf-8` (the default), `windows-1251` or `latin1` for `csv-v1`.
  - The file is decoded to UTF-8 with `golang.org/x/text` before parsing, and the batch boundary records
    the encoding.
  - Without a declaration, legacy bytes stay quarantined as `invalid_utf8`.
- Row limits: `limits.maxRows` applies the same way to CSV, JSON/JSONL, XLSX and OTLP files: every row
  counts, rejected rows included. It also applies to SQL snapshots.
- Size and column limits were already uniform.

## D-09 MySQL least privilege and consistent snapshot

Requirements: SF-FR-04, SF-T-04, SF-NFR-13.

- MySQL privilege check: `SHOW GRANTS FOR CURRENT_USER()` is read, with the privileges of granted roles
  expanded through `USING`.
  - A write or DDL privilege on `*.*`, on the table's database (including LIKE wildcards) or on the table
    refuses the source.
  - A failure to verify privileges also refuses it (fail closed).
- PostgreSQL privilege check: TRUNCATE is now checked too.
- MySQL snapshots run in one pinned connection with `START TRANSACTION WITH CONSISTENT SNAPSHOT, READ
  ONLY`. The GTID set read before and after brackets the boundary (when GTID mode is on).
- Profile: validation profiles the approved tables (column types, nullability, exact row counts) inside a
  read-only transaction and keeps the profile. Every snapshot also records the per-table row counts and
  column types in its boundary.

## D-10 Snapshot comparability is min(cutoff, snapshot time)

Requirement: SF-FR-04 (with §8.3 comparable cutoff).

- A complete snapshot (SQL `snapshot-boundary` or a `declared-complete` file) describes its source as
  of the moment it was taken, not as of a later cutoff.
- The snapshot time is the start of the ingest run that read the snapshot in full (the batch
  `created_at` of the latest membership manifest). It precedes the read transaction, so it never
  overstates what the snapshot covers.
- At a cutoff after the snapshot time the service reports the source to the engine as `watermark` with
  the snapshot time as watermark. The engine's comparable cutoff is then min(cutoff, snapshot time):
  changes observed elsewhere after the snapshot stay PENDING_WINDOW instead of being compared with a
  stale snapshot. At a cutoff at or before the snapshot time the source stays `complete`.
- A source without a recorded complete snapshot keeps its previous completeness handling.

## D-11 Live SQL tests run in CI

Requirements: SF-FR-04, SF-T-04, SF-NFR-13.

- `just go-test-sql-live` starts throwaway `postgres:17-alpine` and `mysql:8.4` containers and runs
  the SQLLive tests with `SF_REQUIRE_LIVE_TESTS=1`.
- The CI job `sql-live` runs the same tests against service containers of the same images, so the
  READ ONLY transaction is checked on live PostgreSQL and MySQL for every pull request.

## D-12 REST opaque delta tokens are sent back as declared

Requirements: SF-FR-05, SF-T-05.

- `spec.delta` (rest-v1 only) names the response field carrying the token (default
  `delta_token`) and exactly one of `queryParam` or `header` for sending it back. Credential
  and protocol headers are refused. Without the declaration the token is recorded, not sent.
- `410 Gone`: the token expired; the collection is read again in full in the same pull and
  the boundary records the reset. Another `4xx` refusal (not 401/403/429) is a gap: the
  changes since the previous read are unknown; the next pull reads in full and closes it.
- A `200` page without its collection array is a gap, never an empty finished collection;
  elements that are not objects are rejects.

## D-13 Mirror queues are declared, and stream input is decoded strictly

Requirements: SF-FR-07, SF-T-07, SF-NFR-10.

- `scope.mirrorOf` declares, in the approved spec, the business queue that `scope.queue`
  mirrors; a queue name no longer makes a queue a mirror. A queue another consumer reads is
  refused at open. Malformed messages keep their raw bytes in the reject before the ack.
- Every JSON input path (files, REST/OData, Kafka/Debezium, RabbitMQ, webhooks) decodes one
  value strictly: invalid UTF-8, trailing data and duplicate keys are rejects, and dotted-key
  collisions are refused instead of resolved in map order.
- Webhook bodies must be an object or a non-empty array of objects; a refused body is a bad
  request and records no replay key.
- `eventId.messageKeyField` keeps the Kafka record key in a declared field.

## D-14 Debezium event identity and transaction markers

Requirements: SF-FR-06, SF-FR-09, SF-T-06.

- The event id is built from the source position (log position, transaction, table,
  operation) and the row key, never from the envelope, so a change re-emitted after a
  connector restart deduplicates and the same position with different content conflicts.
- BEGIN/END events of the transaction metadata topic are boundary markers, not records.

## D-15 Live stream tests; OTLP stays a file import

Requirements: SF-FR-07, SF-FR-06, SF-T-07, SF-T-06.

- `scripts/dev/stream-live.sh` (just go-test-rabbitmq, go-test-debezium; CI job
  `stream-live`) runs the RabbitMQ mirror test against rabbitmq:4.0.9 and the Debezium test
  against PostgreSQL 17, Debezium 3.3 on Kafka Connect and Redpanda.
- The specification asks for OTel trace JSON import (support matrix, section 2), not a
  receiver; `otlp-json-v1` reads exported OTLP JSON files and no OTLP receiver is added.

## D-16 Out-of-order offsets are no gap; a missing change inside a CDC transaction is

Requirements: SF-FR-06, SF-FR-09, SF-T-06.

An offset discontinuity whose every offset arrives later in the same read (out-of-order
delivery) is not a gap, and the cursor never moves backwards. A Debezium change whose
transaction `total_order` jumps (offsets contiguous) is a gap at that offset: a change of the
transaction is missing.

## D-17 File source paths are confined on Windows too

Requirements: SF-FR-02, SF-T-02.

- A location with a leading `/` is refused on every OS. On Windows `/etc/passwd` is not an
  absolute path for `filepath.IsAbs` but names the root of the current drive.
- A path component that is a symlink or another reparse point (`os.ModeIrregular`, which covers
  Windows directory junctions that need no privilege to create) is refused.
- A component that exists but cannot be inspected is refused (fail closed); only a missing tail
  is accepted, because nothing below a missing component can redirect the path.
- Tests: `TestSafeJoinRejectsTraversal` (now also on Windows), `TestSafeJoinRejectsSymlinkedDirectory`
  and the Windows-only `TestSafeJoinRejectsDirectoryJunction` (CI job `cli-windows`).

## D-18 Classification and scope are validated at registration

Requirements: SF-FR-02, SF-T-02.

- `fieldClassifications` values must be one of the schema enum (public, internal, pii, secret,
  money), matched case-sensitively; "Secret" or "PII" are refused instead of failing open (an
  unknown class is not restricted, so the field would be exported in clear text). Keys must name
  declared fields.
- The scope is checked per adapter: SQL snapshots need `tables` (valid identifiers), Kafka and
  Debezium against a broker (`kafka://`) need `topics`, RabbitMQ needs `queue` (its mirror declaration is D-13); a scope
  kind the adapter does not read is refused. File adapters accept no scope kinds except XLSX sheets.
- The registry record's `adapter_version` is the adapter id and the connector build
  (`csv-v1@<version>`), also after an approved revision.

## D-19 Project ingest quotas: refuse or stop at a page, never drop

Requirements: SF-NFR-09, SF-NFR-03 (no unbounded queue), SF-NFR-15 (per-project isolation of
resources), SF-FR-38 (operations); §11 "event quarantine overflow / CDC lag", §17.3 storage
budgets, §13 storage-quota alert.

- Quotas per project, in `ProjectLimits` next to the reconcile event budget:
  `quarantine_records` (open quarantined records: not reprocessed, not expired),
  `storage_bytes` (unexpired CAS artifact bytes plus ledger record bytes appended by
  ingestion, less bytes retention purged) and `ingest_bytes` (ledger record bytes appended
  in the current ingest period, UTC epoch-aligned, one day by default).
- The deployment sets each with `SF_QUOTA_QUARANTINE_RECORDS`, `SF_QUOTA_STORAGE_BYTES`,
  `SF_QUOTA_INGEST_BYTES` (KiB/MiB/GiB/TiB suffixes) and `SF_QUOTA_INGEST_PERIOD`. The value is
  the default and the maximum of every project; unset means unlimited (the behaviour before
  quotas). A project admin sets a lower value with `PUT /v1/projects/{p}/limits` (audited
  `project.limits`); a negative value or one above the deployment maximum is refused.
  `GET .../limits` shows effective value, deployment maximum and usage of each quota, and
  `/v1/capabilities` the deployment values.
- Refusal: a pull read that starts with a quota reached fails with `RESOURCE_LIMIT` (HTTP 429)
  before anything is read. The source gets an open gap of kind `quota` (an open one is
  reused), so it is not complete and absence is never inferred; `quota_limited` on the
  source names the quota. Audited `source.ingest.refused`.
- Backpressure: a read that reaches a quota stops before reading its next page. Checkpoints
  cover only what was appended, so the unread remainder stays at the source. The batch records
  `quota_stopped`; the read is partial with a quota gap. A page already read is recorded in
  full, quarantined records included, even when that crosses a quota. Audited
  `source.ingest.backpressure`.
- Webhook push over a quota: 429, the delivery is not acknowledged and its replay keys are
  released, so the sender's retry is accepted when there is room. No gap: nothing was
  acknowledged. Quarantine reprocess is refused over the storage or ingest-bytes quota (the
  records stay quarantined and their gaps open).
- Quota gaps close like every gap: by a later read of the source in full or a four-eyes
  accepted-loss attestation.
- Metrics: `sf_ingest_quota_refused_total{project,quota,kind}`,
  `sf_ingest_backpressure_total{project,quota}`, the state gauge
  `sf_project_ingest_quota_usage_ratio{project,quota}` (only quotas with a limit) and
  `sf_open_confirmed_mismatches{project}` (open CONFIRMED_MISMATCH chain heads, not
  dispositioned false_positive or expected_difference) for invariant drift. Alerts:
  `StateForensicsIngestQuotaNearLimit`, `StateForensicsIngestQuotaReached`,
  `StateForensicsIngestQuotaRefusals`, `StateForensicsIngestBackpressure` and
  `StateForensicsInvariantDrift`, each with promtool unit tests.
- Record bytes are counted from this release on: batches written before have no byte count.
  Usage is measured at the start of each operation; during a pull read the run's appended
  bytes and quarantined records are added to it (raw quarantine artifacts written by the run
  count from the next measurement).
