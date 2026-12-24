# ADR-0003: Cutoff semantics, retention, secret scoping and schedule alerts

- Status: accepted for the current build; the cutoff model and audit retention are to be
  revisited (see "Open"). Decision 1 (cutoff semantics) and the "Knowledge-time cutoffs" open
  item are superseded by [ADR-0004](0004-knowledge-time-cutoffs.md).
- Date: 2026-12-20

## Context

In several places the specification allows more than one reading, or a complete solution
needs a product decision: cutoff semantics, retention, secret scoping and schedule alerts.
This record states the choices made, so that the guides, tests and traceability can point
to one place.
The technical specification itself is unchanged.

## Decisions

### 1. Cutoff semantics: event time, with "unknown" instead of "absent"

Superseded by [ADR-0004](0004-knowledge-time-cutoffs.md): completeness, gaps and events are
now taken as known at the reconciliation's `known_at`, a complete read is complete only as of
its start, and events without an `event_time` count only from their observed time. The text
below records the earlier decision.

A reconciliation evaluates the state at its cutoff by **event time**:

- events whose `event_time` is after cutoff + the source's clock uncertainty are not
  projected; an entity whose every observation in a source is that late is *unknown at the
  cutoff* for that source, and every result that depends on it (including parent aggregates
  and authorities on that source) is `SOURCE_GAP`, never a confirmed absence;
- rows missing from a complete snapshot are absent only from that snapshot's ingest time
  on; at earlier cutoffs they are `SOURCE_GAP`;
- events without an `event_time` are treated as known at the cutoff, because their observed
  time is the read time; filtering them by observed time would empty every historical
  re-run of a snapshot source;
- source completeness, watermarks and open gaps are the current state; a cutoff earlier than
  `history_purged_until` makes the source a gap;
- an omitted cutoff is resolved when the job starts, so a retried request is the same job.

Alternative rejected for now: a full knowledge-time model (what was known at the cutoff).
It needs completeness and membership history per source and a product decision on which
time a user means by "cutoff".

### 2. Retention prunes only superseded history; audit is kept

Ledger retention removes, per source and entity key, only the prefix of events observed
before `now - sanitized_days`. The current-state event and the newest event of each entity
are always kept, so a purge never changes current state and needs no gap. The source records
`history_purged_until`, and an earlier cutoff sees that source as a gap. CAS objects are
deleted only when no project references them. `legal_hold` stops deletion.

Audit events are **not** purged: all projects share one hash chain, and deleting entries
would break its verification. `audit_days` stays in the data model, recorded but not
enforced. Alternatives (per-project chains, chain checkpoints) need a design change.

Restore recomputes every audit hash over a canonical encoding, requires the chain to start
at sequence 1, archives the replaced chain in the CAS and records an `ops.restore` event.

### 3. Secrets are scoped per project; files are read from a dedicated import root

- `env://` secret references must name `SF_SECRET_<PROJECT>__<NAME>` (project id upper-cased,
  other characters as `_`). A project can never reference another project's secret, a
  shared secret or platform configuration. The operator sets these variables per project.
- `file://` secrets resolve under `$SF_DATA_DIR/secrets/<project-id>/`, never under the
  import root.
- File sources read only the import root: `$SF_DATA_DIR/imports` for servers, `/imports`
  in the image, `.` for the local CLI. Servers refuse an import root that is, contains or
  sits inside reserved parts of the data directory.
- Other `env://` and `file://` references are refused with a message naming the supported form;
  `doctor` lists stored sources whose reference cannot resolve. Nothing is rewritten
  automatically.

Alternatives rejected: a per-project allowlist of env names held in project settings (more
moving parts, still shared variables), and keeping the import root as the secret root (a
file source could read secrets).

### 4. Schedule alerts are pull-based; `alert_webhook` is rejected

StateForensics sends no outbound message. A safe push path would need the egress allowlist,
redirect checks, signing and a sanitized payload, and the project rules forbid adding paths
that send real messages. Instead, every scheduled run, skipped slot and suspension appends
one sanitized alert record (scenario S10): counts per finding category, rule ids and
versions, and a coverage summary (source names, completeness status, open gap count). It
never holds logical ids, keys, field values or free-text error messages; skip and suspend
reasons are fixed codes. Alerts are pulled:

- `GET /v1/projects/{project}/alerts` (cursor paginated, filters `severity` and
  `schedule_id`; ids are gapless per project, so a poller resuming from its cursor never
  misses one);
- `GET /v1/projects/{project}/alerts/stream` (Server-Sent Events, resumes after
  `Last-Event-ID`);
- the `sf_schedule_alerts_total{project,severity}` counter on `/metrics`, which the
  operator's own Prometheus and Alertmanager turn into notifications (example rules in
  `deploy/prometheus/schedule-alerts.rules.yml`).

Creating a schedule with `alert_webhook` still returns `UNSUPPORTED`; the field remains in
the stored schedule format.

### 5. Related choices

- Unresolved identity blocks absence conclusions per (entity type, source), which is
  conservative: fewer `CONFIRMED_MISMATCH` results, never a false one from that cause.
- Lab rehearsals are recovery evidence and never raise a hypothesis to
  `EXPERIMENT_SUPPORTED`; that class needs a cause-injection trial, which does not exist.
- Finding-level export is limited to `CONFIRMED_MISMATCH` findings with an export-approved
  recovery plan; no finding-scoped approval kind was added. Restricted values inside
  identifiers refuse the export instead of being tokenized.
- The local MCP server opens the file store per request, so the CLI can approve between
  calls; the file store itself stays single-process.
- Helm defaults to a ReadWriteMany claim for `/data`, and refuses to render without shared
  storage or a shared signing key.

## Consequences

Deployments need operator configuration (per-project secret names, file secrets, the import
directory, shared storage for Helm); see [operations](../guides/operations.md).
Historical re-runs can still use data read after their cutoff, audit storage grows without
bound, and schedule alerts must be pulled (no push delivery). These are listed in
[known limits](../guides/known-limits.md) and in the requirement statuses of `specs/revision-manifest.json`.

## Open

- Knowledge-time cutoffs (as-of completeness and membership).
- Audit retention that keeps the chain verifiable.
- A finding-scoped export approval.
- Push delivery of schedule alerts (deliberately absent; pull-based alerts cover S10).
