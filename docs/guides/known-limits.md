# Known limits

This page states what has **not** been built, measured or tested. The status of every
requirement is in [traceability-report.md](../specifications/traceability-report.md).
Items marked *mitigated* were narrowed by the audit fixes of 2026-12-20 but not closed;
items marked *open* were not changed.

## Not measured yet

| Target | Requirement | Status |
|---|---|---|
| 1M rows per side in ≤ 10 min on 8 vCPU / 32 GiB | SF-NFR-01 | not run |
| 5k events/s for 15 min on 3 nodes | SF-NFR-03 | no reference cluster |
| p95 ≤ 10 s event-to-classification | SF-NFR-04 | not measured |
| fuzzy-match precision ≥ 95 % | SF-NFR-07 | not measured; only exact-key cases are in the benchmark |
| ≥ 95 % fresh replay of certified cases | SF-NFR-11 | demo cases only |
| metadata API p95 ≤ 500 ms at 50 clients | SF-NFR-16 | not load-tested |
| worker lease recovery ≤ 5 min | SF-NFR-17 | mechanism exists, timing not measured |
| backup RPO ≤ 15 min / RTO ≤ 2 h | SF-NFR-18 | not measured |
| ≥ 85 % coverage on critical engine parts | SF-NFR-19 | not measured |

## What the benchmark does and does not show

`benchmarks/sfbench` has 104 labelled synthetic cases (80 public, 24 holdout locked by
digest). The holdout comes from the same generator templates with other seeds. So it tests
generalisation across data, not across unseen fault types. Real customer systems have not
been used, and must not be used, as fixtures.

The committed artifact (`benchmarks/results/sfbench-all-20261219T112024Z.*`) reports
20 findings outside the truth set (`AMBIGUOUS_IDENTITY` on `unresolved:*` records).
These are not verdicts. A verdict outside the truth set would count as a false positive.

## Reconciliation semantics

- **Cutoffs are event-time, not knowledge-time** (*mitigated*). Records observed only after
  the cutoff are unknown at the cutoff (`SOURCE_GAP`), and snapshot deletions apply only
  from the snapshot on. Still open: events without an `event_time` (most snapshot reads)
  count as known at the cutoff, and source completeness, watermarks and open gaps are the
  current state, not the state at the cutoff. A historical re-run can therefore use data
  read after its cutoff. See [ADR-0003](../adr/0003-audit-driven-hardening.md).
- **Snapshot comparability** (*open*): a SQL or file snapshot counts as complete as of its
  last successful read; the comparable time is not limited to `min(cutoff, snapshot time)`.
- **Unresolved identity is scoped per (entity type, source)** (*mitigated*, conservative):
  one unmatched or ambiguous record makes every missing record of that type in that source
  `AMBIGUOUS_IDENTITY` for the run. This errs towards fewer confirmed results.
- **Quarantine gaps are per source** (*open*): one quarantined record blocks absence
  conclusions for every entity type of that source until the gap is resolved.
- **Crosswalk prefix** (*open*): `ReviseCrosswalk` and the crosswalk schema do not check the
  `<entityType>:` prefix; unprefixed entries are normalised or ignored at match time.

## Sources and ingest

- **HTTP and OData** (*open*): delta links are recorded but not followed, so every pull
  re-reads finished collections in full. A collection whose page failed is kept as a gap in
  its checkpoint and is not read again; the API has no checkpoint reset.
- **SQL snapshots** (*open*) grow the ledger by one event per row per read (including
  `verify-current-state` re-reads). Retention prunes superseded reads only after
  `sanitized_days` (default 30), not as soon as a newer read exists: pruning earlier would
  turn every cutoff before the newest read into `SOURCE_GAP`. A 100k-row table read daily
  holds about 3M events within 30 days; reconciliation fails with `RESOURCE_LIMIT` above
  5,000,000 events (the error names the sources by event count). Unchanged rows are not
  deduplicated, and the event budget is not configurable.
- **Legacy retention gaps on plain streams** (*open*): a gap opened by retention in an
  earlier build can be resolved on a Debezium source after a re-snapshot read after the
  gap, but never on a plain Kafka or RabbitMQ source, which cannot re-read its history.
- **`history_purged_until`** (*mitigated*, conservative) is per source, not per entity:
  a cutoff before it makes the whole source `gap`. A value written by an earlier build
  (the newest kept event) is never lowered.
- **SQL `READ ONLY` transaction** is not exercised against a live database (SF-T-04); the
  SQL tests use a test hook with fixed rows.
- **Kafka, RabbitMQ and Debezium** are tested with fixtures only. A production Kafka profile
  (SF-FR-39) is not built.
- **Streaming retries** have no backoff: a failing stream is re-polled every interval.
- **`vault://` secretRefs** pass validation but cannot be resolved in this build.
- **Secret migration** is manual: nothing renames env variables or moves files. `doctor`
  lists refs outside the project's `SF_SECRET_<PROJECT>__*` prefix (with the variable to
  set) and missing `file://` secrets, but not env variables that are unset.
- **Env secrets per project** can be named only after the project exists, and the server
  reads its environment at start: adding one means restarting `api`, `worker` and
  `connector`. `file://` secrets avoid the restart.
- **Source approval is not four-eyes**: whoever has `source.approve` may approve a source
  they registered.
- **Numeric keys** (*mitigated*): events, streams and webhooks that delivered non-canonical
  numeric keys (`007`, `+7`) before the numeric-key change keep their old keys until they
  are re-ingested.

## Investigation and recovery

- **`EXPERIMENT_SUPPORTED` is unreachable** (*open*): lab rehearsals are recovery evidence,
  and no cause-injection lab trial exists, so no hypothesis reaches that class.
- **Lab**: one fixture profile, `compose-demo@1` (ERP/warehouse reservations). Other
  systems need their own lab adapters.
- **Plans and approvals expire after 24 hours**, and plan inputs expire with the project's
  `sanitized_days`; after that, rehearsal and verification are `INCONCLUSIVE`.

## Bundles and export

- **Finding-level export** (*mitigated*): only `CONFIRMED_MISMATCH` findings with an
  export-approved recovery plan can be exported. Other categories are refused with
  `UNSUPPORTED`; there is no finding-scoped export approval.
- **Identifiers are not tokenized** (*mitigated*): a `pii`/`secret` field in an entity key,
  or a finding about a restricted field, refuses the export instead of tokenizing it.
- **Leak check and generated ids** (*mitigated*, fail closed): short or numeric restricted
  values are not matched inside offsets, partitions, timestamps and event ids generated from
  ledger positions (SQL, file, stream), but still inside other generated ids (webhook
  `wh:<signature>:<n>`, Debezium and AMQP digests), which can refuse an export.
- **`signer_matches_supplied_key`** (API replay) is `true` for every valid bundle not signed
  by the deployment key, even if no matching key was supplied. `trusted` is correct.

## Surfaces

- **MCP over HTTP** authenticates with StateForensics bearer tokens, not the MCP OAuth
  protected-resource-metadata flow. Resources are capped summaries (20 items, `total`,
  `truncated`), not paginated with cursors. Host compatibility is tested only with the Go
  MCP SDK client.
- **Schedules** cannot send alerts: `alert_webhook` is refused with `UNSUPPORTED`, and the
  sanitized result alert of scenario S10 is not implemented.
- **Plugins**: registry and approval only, with no out-of-process execution, and no test of
  the registry or approval flow.
- **Web UI**: plain React state and fetch instead of TanStack Query; the graph is drawn with
  SVG and no graph library. There are no Playwright end-to-end tests, and keyboard use was
  checked by hand only.
- **Scope parity** across API, CLI, MCP and SDK is enforced by one service layer, but no test
  runs the same read-only token against every surface.

## Operations

- **Audit retention is not enforced** (*open*): `audit_days` is recorded, but audit events
  are kept indefinitely, because all projects share one hash chain.
- **Audit chain** (*mitigated*): restore recomputes and checks the chain, but the chain is
  unkeyed (anyone who can write a backup can recompute it), a cut tail shows only in the
  `ops.restore` event, and PostgreSQL rows written by older builds may fail verification
  (fail closed).
- **Local file store** is single-process: the CLI cannot run while another process (other
  than the per-request local MCP server) holds the data directory.
- **Retention pruning** is per source key; with a crosswalk that maps several keys of one
  source to one entity, the kept history may not be contiguous.
- **Not tested in this repository**: the lease reaper re-queueing a job (only lease
  ownership is tested), schedule revocation, cross-project lab access, that tokens are
  stored hashed, and the PostgreSQL store, which is tested only by `just go-test-pg`
  (`TestPGStoreContract` skips without `SF_TEST_PG_DSN`). The PostgreSQL changes
  (purge by sequence, canonical audit hash) were not run against PostgreSQL by the fix
  rounds.
- **Deployment**: the Helm chart passes lint and template checks; it has not been installed
  on a cluster here. Compose has not been run end to end as a clean install by an
  independent party.

## Stack deviations from the specification (ADR-0002)

- **Orchestration:** jobs run on a PostgreSQL/file-backed queue with leases. Temporal is
  not used.
- **Analytics:** there is no ClickHouse team profile and no DuckDB. Reconciliation runs in
  the Rust engine over JSON lines. Apache Arrow/Parquet chunks are not used, and decimals
  travel as exact strings.
- **Streaming:** Kafka is read through fixtures and a group-less reader.
- **Plugins:** registry and approval only.

## Release

No release has been signed or published. Publication and the Apache-2.0 licence need the
owner's approval (SD-11, SF-FR-40).
