# Operations

## Processes

All of them ship in one image ([deploy/docker/Dockerfile](../../deploy/docker/Dockerfile)):

| Binary | Role |
|---|---|
| `stateforensics-api` | REST API, web UI (`SF_WEB_DIR`), metrics; runs an embedded worker unless `SF_EMBEDDED_WORKER` is set to something other than `1` |
| `stateforensics-worker` | job queue (ingest, reconcile, rehearse, experiment), lease reaper (every 15 s), schedules (every 30 s), retention purge (hourly), scheduled backups (`SF_BACKUP_DIR`, every `SF_BACKUP_INTERVAL`) |
| `stateforensics-connector` | submits an ingest job for every approved streaming source each `SF_STREAM_INTERVAL_SECONDS` |
| `stateforensics-labsvc` | isolated lab fixture for one profile: `compose-demo@1` (default) or `shipping-demo@1` (`SF_LAB_FIXTURE`) |
| `stateforensics-mcp` | MCP server over stdio, or Streamable HTTP with `-http`; see [integrations](integrations.md#mcp) |
| `stateforensics` | CLI (local in-process or `--server`); also `keygen`, `backup`, `restore`, `doctor` |

## Configuration

Every environment variable the Go binaries read:

| Variable | Read by | Default | Purpose |
|---|---|---|---|
| `SF_DATA_DIR` | all | `.stateforensics` | local state: file store (`meta/`), file CAS (`cas/`), signing key (`keys/`), file secrets (`secrets/<project-id>/`), bootstrap token, `cli.json` |
| `SF_DATABASE_URL` | all | (file store) | PostgreSQL metadata store; migrations run on start. Local CLI mode refuses to start when it is set. Sessions get an idle-in-transaction timeout and TCP keepalives unless the URL sets them (see [backup, restore, disaster recovery](#backup-restore-disaster-recovery)) |
| `SF_S3_ENDPOINT`, `SF_S3_BUCKET`, `SF_S3_ACCESS_KEY`, `SF_S3_SECRET_KEY` | all | (file CAS); bucket `stateforensics` | S3-compatible content-addressed storage |
| `SF_S3_INSECURE` | all | (TLS) | any non-empty value makes the S3 client use plain HTTP |
| `SF_IMPORT_ROOT` | all | CLI `.`; servers `$SF_DATA_DIR/imports`; image `/imports` | the only directory file sources may read (see [sources](sources.md#files-and-the-import-root)) |
| `SF_ALLOW_HOSTS` | all | (deny) | comma-separated hosts or `host:port` that HTTP, REST, OData, SQL, Kafka and RabbitMQ adapters may reach; `*` = any |
| `SF_SECRET_<PROJECT>__<NAME>` | all | — | source credentials named by `secretRef: env://...`; see [sources](sources.md#credentials-secretref) |
| `SF_ENGINE_BIN` | all | `sf-engine` next to the binary, else on `PATH` | the Rust engine |
| `SF_BUNDLE_SIGNING_KEY` | all | (generated in `$SF_DATA_DIR/keys`) | base64 32-byte Ed25519 seed shared by every pod; generate with `stateforensics keygen`. It also signs audit checkpoints |
| `SF_AUDIT_DAYS` | all | `90` | audit retention (30–3650 days) for deployment-wide events and events of deleted projects; projects use their own `audit_days` |
| `SF_AUDIT_ANCHOR_INTERVAL` | worker | `15m` | how often a worker signs the audit chain head (at least `1m`); see [audit integrity](#audit-integrity) |
| `SF_AUDIT_TRUSTED_KEYS` | all | (none) | comma-separated base64 Ed25519 public keys of previous signing keys; their audit anchors and checkpoints still verify after a key rotation |
| `SF_BACKUP_DIR` | worker | (off) | directory for scheduled backups (metadata snapshot plus a copy of every CAS object) |
| `SF_BACKUP_INTERVAL` | worker | `10m` | scheduled backup period (at least `1m`); it bounds the recovery point |
| `SF_BACKUP_S3_BUCKET` | worker | (off) | S3-compatible bucket for scheduled backups instead of `SF_BACKUP_DIR` (setting both is refused) |
| `SF_BACKUP_S3_PREFIX` | worker | (none) | key prefix inside the backup bucket |
| `SF_BACKUP_S3_ENDPOINT`, `SF_BACKUP_S3_ACCESS_KEY`, `SF_BACKUP_S3_SECRET_KEY`, `SF_BACKUP_S3_INSECURE` | worker | the `SF_S3_*` CAS values | backup bucket endpoint and credentials, when they differ from the CAS |
| `SF_BACKUP_KEEP` | worker | `7` | number of scheduled backups kept |
| `SF_BUNDLE_PUBLIC_KEY` | all | (derived) | optional; must match the seed, otherwise start-up of signing fails |
| `SF_SCHEDULE_SIGNING_KEY` | all | (derived from `SF_BUNDLE_SIGNING_KEY`, else generated in `$SF_DATA_DIR/keys`) | base64 key (at least 32 bytes) for the HMAC that signs approved schedules; every API and worker pod must agree |
| `SF_PLUGIN_DIR` | all | (off) | directory of installed plugin artifacts (`<name>/<version>/`); unset, plugins can be registered but never run. See [plugins](adapters.md#plugins) |
| `SF_ALLOW_SELF_APPROVAL` | all | `false` | `true` lets authors approve their own rules, plans, schedules, sources and source revisions (personal deployments only; audited as `self_approved`); local CLI mode on a file store always allows it |
| `SF_MAX_EVENTS` | all | `5000000` | reconciliation event budget: the default for every project and the most a project may set (see [Project limits](#project-limits)); a value that is not a positive integer stops start-up |
| `SF_QUOTA_QUARANTINE_RECORDS` | all | (unlimited) | per-project quota of open quarantined records: the default for every project and the most a project may set (see [Project limits](#project-limits)) |
| `SF_QUOTA_STORAGE_BYTES` | all | (unlimited) | per-project storage quota in bytes (unexpired CAS artifacts plus ledger record bytes); accepts `KiB`, `MiB`, `GiB`, `TiB` |
| `SF_QUOTA_INGEST_BYTES` | all | (unlimited) | per-project quota of ledger record bytes appended per ingest period; accepts `KiB`, `MiB`, `GiB`, `TiB` |
| `SF_QUOTA_INGEST_PERIOD` | all | `24h` | accounting period of `SF_QUOTA_INGEST_BYTES` (Go duration, 1m to 744h), aligned to the Unix epoch in UTC; every API and worker replica must use the same `SF_QUOTA_*` values |
| `SF_LAB_PROFILES` | all | (none) | `profile=url` pairs, for example `compose-demo@1=http://lab:8099,shipping-demo@1=http://lab-shipping:8099` |
| `SF_LAB_SECRET` | all, labsvc | (none; required by labsvc, at least 16 bytes) | shared key signing every runner → lab call per project and trial (HMAC-SHA256); the lab refuses unsigned calls. Local in-process labs use a random key |
| `SF_LAB_ALLOW_HOSTS` | all | (loopback only) | comma-separated lab hosts accepted besides loopback: hostnames, IP addresses or CIDR ranges; required when `SF_LAB_PROFILES` points at another host. An allowlisted hostname must resolve to loopback, private or allowlisted addresses; lab calls ignore `HTTP_PROXY`/`HTTPS_PROXY` |
| `SF_PLUGIN_LAB_AUTHORITY_SOURCE` | api, worker | (whole entity) | source whose record version `plugin-lab@1` pins actions to (stale-precondition refusals); unset pins the whole entity |
| `SF_LAB_PROFILE` | all | `compose-demo@1` | profile used when a rehearsal names none |
| `SF_LAB_INPROCESS` | all | `0` | `1` starts the lab fixture in-process on loopback when no `SF_LAB_PROFILES` is set (local CLI mode always does) |
| `SF_AI_CMD` | all | (off) | AI helper command; see [integrations](integrations.md#ai-assistance) |
| `SF_AI_PROVIDER` | all | (none) | the external provider (`openai` or `anthropic`) the operator configured; `local` needs nothing |
| `SF_AI_MODEL`, `SF_AI_BASE_URL`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` | AI helper | — | forwarded only to the helper, and only for the provider a project selected |
| `SF_LISTEN` | api | `127.0.0.1:8080` | API listen address. A non-loopback address needs TLS (`SF_TLS_CERT`/`SF_TLS_KEY`) or one of the two explicit settings below; otherwise the API refuses to start |
| `SF_TLS_CERT`, `SF_TLS_KEY` | api | (none) | PEM certificate and key: the API serves HTTPS (TLS 1.2 or later) and marks the session cookie `Secure` (`__Host-sf_session`) |
| `SF_TLS_TERMINATED_UPSTREAM` | api | `false` | `true` when a trusted Ingress, proxy or mesh terminates TLS in front of the API: a plaintext listener on the private network is accepted and session cookies are `Secure` |
| `SF_LISTEN_PUBLISHED_LOOPBACK_ONLY` | api | `false` | `true` only for a container that binds all interfaces but whose port is published on the host loopback (the Compose demo); logged as a warning |
| `SF_TOKEN_DEFAULT_TTL_HOURS`, `SF_TOKEN_MAX_TTL_HOURS` | api | 168, 2160 | lifetime of an API token issued without one, and the longest lifetime that may be requested |
| `SF_SESSION_TTL_HOURS` | api | 8 | longest browser session; a session never outlives the token or ID token it was opened with |
| `SF_VAULT_ADDR`, `SF_VAULT_TOKEN_FILE` | all | (off) | resolve `vault://` secretRefs through Vault KV v2; the token is read from the file on every resolution (rotation needs no restart) and never logged. `http://` only to loopback unless `SF_VAULT_ALLOW_PLAINTEXT=true` |
| `SF_VAULT_KV_MOUNT`, `SF_VAULT_PREFIX`, `SF_VAULT_NAMESPACE`, `SF_VAULT_CACERT` | all | `secret`, `stateforensics`, —, — | KV v2 mount, path prefix (secrets live at `<prefix>/<project-id>/...`), Vault Enterprise namespace, CA bundle for the Vault certificate |
| `SF_WEB_DIR` | api | (none) | serve the exported web UI on the same origin |
| `SF_BOOTSTRAP_ADMIN` | api | (none) | subject of a one-time admin token (see below) |
| `SF_OIDC_ISSUER`, `SF_OIDC_CLIENT_ID`, `SF_OIDC_SUBJECT_CLAIM`, `SF_OIDC_NAMESPACE` | api | (off); claim `sub`; namespace `oidc:<issuer host>` | accept OIDC ID tokens (audience = client id; valid for at most 24 h) in addition to `sf_` tokens. Subjects become `oidc:<issuer host>:<claim value>`; with claim `email` the token must carry `email_verified: true`. Add members by that subject |
| `SF_EMBEDDED_WORKER` | api | `1` | run a worker inside the API process |
| `SF_WORKER_CONCURRENCY` | api, worker | 2 (api), 4 (worker) | parallel jobs |
| `SF_HEALTH_LISTEN` | worker | (off) | worker `/healthz` endpoint |
| `SF_METRICS_LISTEN` | worker, connector | (off) | serve `/metrics` and `/healthz` on this address (the API serves `/metrics` on `SF_LISTEN`) |
| `SF_METRICS_TOKEN`, `SF_METRICS_TOKEN_FILE` | api, worker, connector | (none) | bearer token required on `/metrics`; the file form is preferred |
| `SF_METRICS_STATE` | api, worker, connector | `1` | `0` turns off the store-derived gauges (queue, sources, backup, clock, disk) in this process |
| `SF_OTEL_EXPORTER` | api, worker, connector | `none` | `otlp` exports OpenTelemetry spans over OTLP/HTTP; `none` keeps them in-process (ids still correlate) |
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS`, `OTEL_SERVICE_NAME`, `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | api, worker, connector | OTel defaults | standard OpenTelemetry SDK variables for the `otlp` exporter |
| `SF_DOCTOR_MIN_FREE_DISK_MB`, `SF_DOCTOR_MIN_MEMORY_MB`, `SF_DOCTOR_MAX_CLOCK_SKEW_MS` | all | 1024, 2048, 2000 | `doctor` thresholds |
| `SF_STREAM_INTERVAL_SECONDS` | connector | `30` | streaming poll interval |
| `SF_LAB_LISTEN` | labsvc | `127.0.0.1:8099` | lab fixture listen address |
| `SF_LAB_FIXTURE` | labsvc | `compose-demo@1` | lab profile the fixture serves (`compose-demo@1` or `shipping-demo@1`) |
| `SF_MCP_HTTP`, `SF_MCP_TLS_CERT`, `SF_MCP_TLS_KEY` | mcp | (stdio) | same as `-http`, `-tls-cert`, `-tls-key` |
| `SF_MCP_PUBLIC_URL` | mcp | (derived per request) | same as `-public-url`: public URL of the HTTP endpoint, published as its OAuth resource identifier (RFC 9728) |
| `SF_MCP_SUBJECT` | mcp | `svc:mcp-agent` | subject of the token the local stdio MCP server issues itself |
| `SF_MCP_PAGE_SIZE` | mcp | `100` | resources per `resources/list` page (maximum 1000) |
| `SF_SERVER`, `SF_TOKEN` | cli, mcp | (local) | use a running API server instead of the local data directory |
| `SF_PROJECT` | cli | — | default `--project` |
| `SF_LOG` | cli | — | `debug` enables CLI logging |

The compose file also reads `SF_DB_PASSWORD` and `SF_IMPORTS_DIR`; these are compose
variables, not read by the binaries.

## Project limits

`GET /v1/projects/{p}/limits` shows a project's effective reconciliation event budget, its
own setting and the deployment maximum (`SF_MAX_EVENTS`). A project admin can lower it with
`PUT /v1/projects/{p}/limits` (`{"reconcile_event_budget": <n>}`, at most the maximum; `0`
restores the deployment default); the change is audited as `project.limits`.
`GET /v1/capabilities` reports the deployment default, the maximum and this endpoint under
`limits`. A reconciliation whose sources hold more ledger events than the budget fails with
`RESOURCE_LIMIT` and names the sources by event count.

### Ingest quotas

The same endpoints carry three ingest quotas per project: `quarantine_records` (open
quarantined records), `storage_bytes` (unexpired CAS artifacts plus ledger record bytes,
less what retention purged) and `ingest_bytes` (ledger record bytes appended in the current
period). Each `SF_QUOTA_*` value is the default and the maximum of every project; unset means
unlimited. A project admin may set a lower value (`0` restores the default); the limits view
shows for each quota the effective value, the deployment maximum (`*_max`) and the current
usage (`*_used`), plus the current period's start.

Quotas never make the platform drop data it holds or acknowledge data it did not keep:

- A source read that starts while a quota is reached fails with `RESOURCE_LIMIT` (HTTP 429).
  The source gets an open gap of kind `quota` and shows the quota in `quota_limited`, so it
  is not complete and no absence is inferred from it.
- A read that reaches a quota stops before its next page. The checkpoint covers only what was
  appended (the rest stays at the source), the batch records `quota_stopped`, and the read is
  partial with a quota gap. Records of a page already read are always kept.
- A webhook push over a quota gets 429 without being acknowledged; its replay keys are
  released, so the sender's retry is accepted once there is room. A quarantine reprocess is
  refused over the storage or ingest-bytes quota.
- Quota gaps close by a later full read of the source (or a four-eyes accepted-loss
  attestation). Refusals and stops are audited (`source.ingest.refused`,
  `source.ingest.backpressure`, `webhook.refused`, `quarantine.reprocess.refused`).

To make room: reprocess quarantined records after a spec revision or let them expire
(`raw_days`), shorten `sanitized_days`, or raise the limit. Ledger record bytes are counted
from the release that introduced quotas on.

## Health and metrics

`/healthz` reports liveness and `/readyz` checks the store.
`GET /v1/ops/connector-health?project=<id>` lists source states, completeness and last errors
of a project for its operators (`ops.read`); `GET /v1/ops/worker-pools?project=<id>` the
queue depth of its jobs. Without `project` both give the deployment-wide view, for global
administrators only (CLI or API; browsers never hold an administrator token).

### Metrics

`/metrics` (Prometheus text format) is served by the API on its listener and by the worker
and connector on `SF_METRICS_LISTEN`. Set `SF_METRICS_TOKEN` (or `SF_METRICS_TOKEN_FILE`)
to require `Authorization: Bearer <token>`. Every metric is declared in one catalogue
(`internal/telemetry/metrics.go`): HTTP requests and latency by route pattern, load shedding,
ingest records and batches, gaps, findings by category, jobs (submitted, finished, duration,
cancellations, lease expiries), queue depth and lag, lab rehearsals, actions and verdicts
(always labelled `environment="lab"`), AI calls, time and tokens, retention and cleanup,
artifact bytes, data-directory space, backup age, clock skew against the database,
schedule budgets, ingest quota usage, refusals and backpressure, and open confirmed
mismatches per project (invariant drift). Labels hold only generated project and source ids or bounded enums: a
value outside its rule is recorded as `other` or `invalid`, so a business key, a raw path or
a source name never becomes a label. Store-derived gauges are recomputed at most every 15 s
and are reported by every replica; aggregate them with `max`, not `sum`.

Sanitized schedule alerts are counted in `sf_schedule_alerts_total{project,severity}` with
`sf_schedule_alert_last_timestamp_seconds` (example alerting rules:
`deploy/prometheus/schedule-alerts.rules.yml`; see [rules](rules.md#schedules)).

### Traces and correlation ids

Every API request continues the caller's W3C `traceparent` or starts a trace. Its trace id is
returned as `correlation_ref` in problem+json and in the `X-Correlation-Ref` header, next to
`request_id`; jobs keep the request id and trace of the request that submitted them, and the
worker, engine subprocess (`TRACEPARENT`), lab calls and AI helper continue that trace. Log
lines are JSON with `trace_id`, `span_id` and `request_id`; attributes named like secrets or
raw payloads (`token`, `password`, `dsn`, `payload`, `row`, …) are redacted. The CLI prints
both ids when a call fails, so a report can quote them.

Trace export is off by default (`SF_OTEL_EXPORTER=none`). With `SF_OTEL_EXPORTER=otlp` spans
go over OTLP/HTTP to `OTEL_EXPORTER_OTLP_ENDPOINT` (standard OTel variables for headers, TLS
and sampling). Span attributes are platform ids, enums and counts: no record values, source
names, query text, URLs with paths, or credentials.

### Alerts and dashboard

`deploy/observability/prometheus/alerts.yaml` holds Prometheus alert rules for availability,
API errors and latency, load shedding, job backlog, lease expiry, job failures, stale sources,
gaps, quarantine growth, unresolved identities, lab and AI provider failures, backup age,
clock skew, data-directory space, cleanup failures, schedule budgets, ingest quotas (near,
at, refusals, backpressure) and invariant drift (open confirmed mismatches rising for 30
minutes).
`deploy/observability/grafana/stateforensics-overview.json` is a Grafana dashboard over the
same catalogue (import it, or use the Compose `observability` profile, which provisions both).
Thresholds are starting points, not measured service levels. `just deploy-check` runs
`promtool check rules`; Go tests check that rules and panels name only catalogued metrics and
that every catalogued metric is on the dashboard.

### Doctor

`stateforensics doctor` (local or against `SF_SERVER`, admin) and `GET /v1/ops/doctor` check
versions (build, API contract, engine, store and schema level), Go runtime, memory and disk
against the `SF_DOCTOR_*` thresholds, the metadata store and its clock skew, the CAS (write,
read back, verify, remove the probe), every lab profile endpoint (isolation handshake),
`source-secrets` (sources whose `secretRef` uses an unsupported form or points at a missing
`file://` secret; see [sources](sources.md#credentials-secretref)), permissions of the data
directory, secrets, keys and token files, the import root, capabilities and the telemetry
configuration, and confirm that live execution is disabled. Each check is `ok`, `warn` or
`fail`; a failing check makes the CLI exit 5, warnings do not.

## Tokens, sessions and access

- **Issue, list, revoke.** `stateforensics token create|list|revoke` (or `POST /v1/tokens`,
  `GET /v1/tokens`, `POST /v1/tokens/{id}/revoke`, and the SDKs). Revoking a token takes
  effect on the next request and also revokes every token and browser session minted with
  it. A global administrator can list (`token list --subject '*'`) and revoke any token.
  Tokens default to 7 days; `--projects` and `--sources` restrict a token (a source-restricted
  connector token can only read the project and ingest those sources).
- **Administrator tokens for others.** A global administrator issues tokens for service
  subjects (`svc:...`) and the first personal token of a subject that is not yet a member of any
  project. A token for a subject that already is a project member is break-glass
  impersonation: `token create --subject <member> --reason "..."` (10..500 characters), at most
  24 hours, scopes read/write/ingest/reconcile/lab only, never evidence, exports, approvals or
  policy, no further tokens or sessions; the member's project owners see
  `token.issue.impersonation` in their audit trail.
- **Web console.** Sign in with a *personal* token (`stateforensics token create --subject
  <you>` run by an administrator before `project add-member`): the console exchanges it once
  for an 8-hour `HttpOnly; SameSite=Strict` session cookie and does not keep it. Global
  administrator and service tokens are refused. With OIDC, an ID token can be exchanged the
  same way (`POST /v1/sessions`).
- **No implicit administrator access.** A global administrator sees no project it is not a
  member of. In an emergency, `stateforensics project break-glass -p <id> --role auditor|owner
  --reason "..." [--ttl-hours 1..24]` creates an expiring membership that the project's owners
  see in its audit trail (`member.add.breakglass`).
- **Project policy.** `GET /v1/projects/{id}/policy` (`stateforensics project policy`) shows
  the versioned, hashed policy: self-approval, exports, role overrides within each role's
  bounds. Owners change it with `PUT` and the version they read; plan approvals made under an
  older policy must be given again.
- **Owner decisions.** Enabling a cloud AI provider, deleting a project, changing the policy
  and granting or removing owner, admin or reviewer need an owner.

## Bootstrap admin

With `SF_BOOTSTRAP_ADMIN=<subject>` the API issues one admin token (90 days) per
installation, records that it did so in the metadata store, and writes the token to
`$SF_DATA_DIR/bootstrap-admin.token` (mode 0600, never logged) on the pod that issued it.
It is for the CLI and API only: the web console refuses administrator tokens. Use it to issue
personal tokens (`stateforensics --server ... --token <bootstrap> token create --subject
alice`), then revoke it (`token revoke <id>`, the id is logged at issue time) and keep
administrator tokens in a secret manager. If the file is lost (for example a pod without a
persistent `/data` restarted), revoke the token and issue a new admin token with another
administrator token; the API will not issue a second bootstrap token.

## Bundle signing key

Every process that exports bundles must sign with the same key.

```sh
stateforensics keygen                          # prints SF_BUNDLE_SIGNING_KEY and SF_BUNDLE_PUBLIC_KEY
stateforensics keygen --out bundle-signing.env # writes the env file (mode 0600, refuses to overwrite)
kubectl create secret generic sf-bundle-signing --from-env-file=bundle-signing.env
```

`keygen` needs no server or data directory. Without `SF_BUNDLE_SIGNING_KEY`, the first
process generates a key in `$SF_DATA_DIR/keys/bundle-signing.json`; processes sharing that
directory publish it atomically and all read the same key. A malformed seed, or a
`SF_BUNDLE_PUBLIC_KEY` that does not match it, makes signing fail with a message naming
`keygen`.

## The local file store

Without `SF_DATABASE_URL`, metadata lives in `$SF_DATA_DIR/meta`, and the process that opens
it holds an exclusive OS lock until it closes the store. Only one process can use a data
directory at a time: a second process gets "data directory is in use by another
StateForensics process". Run one API server (or use PostgreSQL) when several processes
need the same data.

The local MCP server (no `SF_SERVER`, no `SF_DATABASE_URL`) is the exception: it opens the
store only for the length of each MCP request, so the CLI can use the same directory
between calls, for example to approve a plan. An MCP request made while the CLI holds the
directory waits up to 30 s, then returns `CONFLICT`. A CLI command started during an MCP
request fails at once with the lock error; run it again.

A torn last line of a store file (crash during append) is repaired on open: a complete
record missing only its newline is kept, an incomplete one is truncated. Corruption in the
middle of a file is an error.

## Backup, restore, disaster recovery

```sh
stateforensics backup --out meta.json      # admin; metadata only, file mode 0600
stateforensics restore --in meta.json      # admin
```

A backup holds the metadata store, including every audit event and the idempotency
records. Restore refuses a malformed backup (`400 INVALID_INPUT`) and one whose audit trail
is not an unbroken hash chain: every hash is recomputed over a canonical encoding, the
chain must start at sequence 1, and edited, spliced or head-truncated chains are refused.
Before replacing anything, restore archives the current audit chain in the CAS (class
`restricted`) and then writes an `ops.restore` audit event with the backup digest, the
replaced head and the archive digest.

A backup first signs the current audit head (an anchor, see below), so it carries a signed
anchor over its whole chain. Restore checks every anchor in the backup against the trusted
keys and the backup's chain, and refuses a backup whose history was rewritten (with
recomputed hashes) or cut below an anchor. After the `ops.restore` event the head is
anchored again.

### Audit integrity

The hash chain makes edits visible only to someone who cannot write the store: with write
access to the database or the data directory, every event can be edited and every later hash
recomputed. Workers therefore sign the chain head with the deployment's Ed25519 key (the
bundle signing key, `SF_BUNDLE_SIGNING_KEY`, which the store never holds) every
`SF_AUDIT_ANCHOR_INTERVAL`, before every backup, after a restore and when they stop. The
anchors are stored apart from the chain (`audit_anchors`).

```sh
stateforensics audit verify      # admin; exit 0 only when the status is verified
stateforensics audit anchor      # admin; sign the current head now
```

`GET /v1/ops/audit/verify` reports one status:

| Status | Meaning |
|---|---|
| `verified` | the chain verifies from its checkpoint, every anchor and the checkpoint are signed by a trusted key, and the chain still carries the head each anchor signed; `unanchored_events` counts the events after the latest anchor |
| `unanchored` | the hash chain verifies but no signed anchor covers it: a rewrite with recomputed hashes would not be detected |
| `tampered` | the chain is broken, does not match an anchor or the checkpoint (history rewritten, or events removed below an anchor), or a signature does not verify |
| `key_unavailable` | the signing key cannot be loaded, so nothing can be verified or anchored |

Limits: events written after the latest anchor are protected by their hash links only, so
`SF_AUDIT_ANCHOR_INTERVAL` bounds what someone with write access could rewrite undetected.
Someone who can also delete anchors can roll the evidence back to an older anchor; the
anchors themselves can be copied off the host (`audit anchor --output json` prints the
signed anchor) for an external record. After rotating `SF_BUNDLE_SIGNING_KEY`, list the
previous public key in `SF_AUDIT_TRUSTED_KEYS`; anchors signed by a key that is not trusted
are counted as `untrusted_anchors` and never count as proof, and a retention checkpoint
signed by such a key makes the trail `tampered` until its key is trusted again.

### Scheduled backups

With `SF_BACKUP_DIR` (a directory) or `SF_BACKUP_S3_BUCKET` (an S3-compatible bucket) set,
the worker writes a backup every `SF_BACKUP_INTERVAL` (default 10 minutes; one worker per
interval when several share the target):

- `sf-backup-<UTC time>.json` — one consistent metadata snapshot (PostgreSQL: one
  `REPEATABLE READ` read-only transaction), written last and published as a whole (rename in
  a directory, a single PUT in a bucket), so a crash never leaves a partial snapshot under
  that name;
- `cas/<namespace>/<hex digest>` — every CAS object, copied once (content-addressed, never
  rewritten) and checked against its digest;
- `sf-backup-<UTC time>.cas` — the objects that backup needs.

The newest `SF_BACKUP_KEEP` backups are kept; objects that no kept backup lists are removed
with the backup that rotated out, so evidence deleted by retention leaves the backups within
`SF_BACKUP_KEEP × SF_BACKUP_INTERVAL`. A restore from a scheduled backup puts its objects
back into the CAS (an object already present is left alone) and then restores the metadata
as above. In a bucket, every object is uploaded with `Content-MD5` and its SHA-256 in object
metadata; the upload is read back, and a restore refuses an object whose bytes do not match
(each CAS object is also checked against its digest) before any metadata is replaced. The
recovery point assumes the backup target survives the failure: use a bucket on other
infrastructure than the deployment, or copy the backup directory off the host. Restoring
holds the metadata snapshot in memory (about 0.5 KB per ledger event; see the drill below).

Measured with `just bench-ops` (`benchmarks/sfops`, artifact in `benchmarks/results/`):
the lease recovery time of SF-NFR-17 with the production lease and reaper timings, and the
backup duration, restore time and restored-state comparison of SF-NFR-18 for a reference
dataset. The RPO bound is the backup interval plus the measured backup duration; results
hold for the dataset size and machine recorded in the artifact. `just bench-backup-drill`
runs the same drill on the team profile (PostgreSQL metadata, S3 CAS, S3 backup bucket, in
throwaway containers) at fractions of a declared reference dataset and extrapolates to the
reference size (`benchmarks/results/nfr18-backup-*`).

The CAS holds immutable, content-addressed artifacts. Without scheduled backups, back it up
with your object-store or volume tooling. Restoring metadata whose artifacts are missing is reported by `doctor`
and by bundle replay, and a rehearsal or verification that needs a missing object returns
`INCONCLUSIVE`. PostgreSQL can additionally use its own PITR/WAL archiving.

A lost worker's lease expires, and the reaper re-queues the job. Leases are held by a
per-execution token (`<worker-id>#exe_<id>`), so a stale execution can neither renew nor
overwrite the job's new owner. Ingest commits a checkpoint only after the ledger entry is
durable, so a retry never duplicates an accepted record. Owner and membership changes are
serialised per project; a change that cannot take the project lock within about 2 s returns
`CONFLICT` (retry).

A lost node never closes its PostgreSQL connections: no FIN or RST reaches the server, and a
transaction it left open would keep its row locks and the project's ledger lock until the
server's TCP keepalive gives up (two hours by default), stalling every other writer of the
project, re-run jobs included. Every pooled connection therefore sets
`idle_in_transaction_session_timeout = 60s` and TCP keepalives (`tcp_keepalives_idle = 30`,
`tcp_keepalives_interval = 10`, `tcp_keepalives_count = 3`) with `set_config` after
connecting (accepted through PgBouncer): the server ends such a transaction and frees its locks
within a minute. A value set in `SF_DATABASE_URL` wins, for example
`?idle_in_transaction_session_timeout=5min`, or `0` to turn the timeout off.

## Retention

Per-project settings (`retention` on the project): `sanitized_days` (default 30),
`raw_days` (default 7), `audit_days` (default 90) and `legal_hold`. The
worker applies retention hourly; `POST /v1/ops/purge` applies it at once.

| What | Rule |
|---|---|
| Quarantine records (raw) | deleted `raw_days` after they were quarantined, together with their restricted raw input (kept only when `raw_days > 0`) |
| SQL snapshot membership manifests | sanitized artifacts, expiring after `sanitized_days` like other artifacts |
| Artifacts (bundles: 30 days; other artifacts: `sanitized_days`) | metadata deleted at expiry; the CAS object is deleted only when no artifact of any project still references it |
| Ledger history | only superseded history is pruned (below) |
| Webhook replay keys | deleted after they expire (10 minutes), also under legal hold |
| Audit events | expire `audit_days` after they were written (deployment-wide events and events of deleted projects: `SF_AUDIT_DAYS`); see audit retention below |

Ledger pruning: per source and entity key, in the engine's projection order, the prefix of
events observed more than `sanitized_days` ago is deleted. The event that defines the
entity's current state and the entity's newest ledger event are always kept, as are events
without an entity key. Pruning never changes the current state and opens no gap. The
source records `history_purged_until`: the latest, over the entities whose history was
pruned, of the earliest event time (observed time for events without one) that each of
them still has, and the same horizon per entity type
(`history_purged_until_by_entity_type`). From that time on the ledger still holds the state
of every entity; a reconciliation or investigation whose cutoff is earlier treats that
entity type of the source as a gap (`SOURCE_GAP`) for the rules that read it. Later cutoffs are unaffected, so with repeated SQL snapshot reads only
cutoffs before the oldest kept read become gaps. Pruning works per source key, so when a
crosswalk maps several keys of one source to one logical entity, the history kept for that
entity may not be contiguous.

Audit retention: all projects share one hash chain, so only its head can be deleted. The
longest prefix of expired events is pruned behind a checkpoint (sequence, hash of the last
pruned event, running count) signed with the deployment's Ed25519 key; verification starts
at the checkpoint, and a restore refuses a backup whose checkpoint was not signed by this
deployment's key or a key in `SF_AUDIT_TRUSTED_KEYS`. Anchors behind the new checkpoint are
dropped with the events they covered. An expired event that sits behind a kept one (for example a later event of a
project with longer retention or under legal hold) cannot be deleted yet: its free-form
`detail` is redacted instead. Events written since audit retention commit to a digest of
their detail, so a redacted event still verifies; actor, action, object, time and request id
stay until the event can be pruned. Each pass that removes something writes a
`retention.audit` event. Without a signing key nothing is pruned (the pass records a
`retention.error` event); redaction needs no key.

`legal_hold` stops every deletion above except webhook replay keys. Deleting a project
under legal hold is refused.

## Docker Compose

`deploy/compose/docker-compose.yml` runs PostgreSQL, the API with the web UI, a worker, a
connector and the lab fixture, all bound to 127.0.0.1. The API listens in plaintext inside
its container with `SF_LISTEN_PUBLISHED_LOOPBACK_ONLY=true` because its port is published on
the host loopback only; to expose it further, add `SF_TLS_CERT`/`SF_TLS_KEY` or put a TLS
proxy in front and set `SF_TLS_TERMINATED_UPSTREAM=true` instead. Put files for file sources in
`deploy/compose/imports/` (or set `SF_IMPORTS_DIR`); they are mounted read-only at
`/imports` and must be readable by uid 10001.

Add `SF_SECRET_<PROJECT>__<NAME>` variables to the `environment` block; put `file://`
secrets in `/data/secrets/<project-id>/`. Env secrets are per project: each new project
needs its own variables, which you can only name once the project exists (its id is
generated), and the containers read them at start, so run `docker compose up -d` again to
recreate `api`, `worker` and `connector`. `file://` secrets need no restart, which suits
deployments that add projects often.

## Kubernetes

```sh
kubectl create secret generic stateforensics --from-literal=SF_DATABASE_URL=postgres://...
helm install sf deploy/helm/stateforensics --set api.bootstrapAdmin=admin
```

Without S3 the install creates a ReadWriteMany claim `<release>-stateforensics-data`
(`persistence.enabled`, `size`, `storageClass`; kept on uninstall) and mounts it at `/data`
in every pod, so the CAS, file secrets, the generated signing key and the bootstrap token
file are shared. The cluster needs a ReadWriteMany storage class, otherwise the claim stays
`Pending`; `persistence.existingClaim` uses your own claim. `persistence.enabled` is unset
(`null`) by default, which means "on unless `s3.enabled`": an S3 install keeps its per-pod
`/data` on upgrade and gets no new claim. Set `persistence.enabled=true` to add the shared
claim to an S3 install, or `false` to opt out explicitly. Without RWX storage:

```sh
stateforensics keygen --out bundle-signing.env
kubectl create secret generic sf-bundle-signing --from-env-file=bundle-signing.env
helm install sf deploy/helm/stateforensics --set api.bootstrapAdmin=admin \
  --set persistence.enabled=false --set s3.enabled=true --set s3.endpoint=minio.example:9000 \
  --set bundleSigning.existingSecret=sf-bundle-signing
```

Rendering fails without shared storage (S3 with an endpoint, or a claim) and when pods would
each generate their own signing key (S3 without a shared `/data` and without
`bundleSigning.existingSecret`). Every key of the `existingSecret` Secret becomes an
environment variable of the pods: `SF_DATABASE_URL`, the S3 keys when `s3.enabled`, and the
`SF_SECRET_<PROJECT>__<NAME>` source credentials. Each project needs its own keys, added
after the project exists; pods read them at start, so run
`kubectl rollout restart deployment -l app.kubernetes.io/instance=<release>` after changing
the Secret. For projects added at runtime prefer `file://` secrets on the shared `/data`
volume. Without a shared claim (S3 with `persistence.enabled` unset or `false`), `/data` is
per pod, so `file://` secrets and the bootstrap token file are not shared. Files for file
sources come from `imports.existingClaim`, mounted read-only at `/imports`.

TLS: by default `api.tls.terminatedUpstream=true` assumes an Ingress or mesh terminates TLS
in front of the ClusterIP service. To serve TLS from the API pods, create a
`kubernetes.io/tls` Secret and set `api.tls.existingSecret=<name>` (probes switch to HTTPS).
Rendering fails when neither is set, and for a `NodePort`/`LoadBalancer` service without
`api.tls.existingSecret`. For source credentials prefer `vault://` references
(`SF_VAULT_ADDR`, `SF_VAULT_TOKEN_FILE` pointing at a file written by a Vault agent) over
`SF_SECRET_*` keys in the `existingSecret`.

Pods run as non-root with a read-only root filesystem, all capabilities dropped, and no
service account token. The lab Deployment gets a NetworkPolicy that allows ingress only
from the API and worker, and no egress at all. The chart passes `helm lint` and
`helm template` checks (`scripts/dev/deploy-check.sh`), and the CI job `helm-kind` installs
it on a throwaway single-node kind cluster (`scripts/dev/helm-kind.sh`, values in
`deploy/helm/ci/`) and runs `helm test`. It has not been installed on a multi-node or
production cluster in this repository.

## Team profile

The team profile (spec SF-FR-39) adds worker pools, quotas, Kafka stream sources and an
optional ClickHouse index on top of the PostgreSQL deployment. The job queue is still the
lease-based queue on the metadata store; nothing here replaces it.

**Worker pools.** Every job belongs to a pool fixed at submission: `rehearse` and `experiment` to `lab`,
everything else (ingest, reconciliation) to `core`. `SF_WORKER_POOLS` (`core`, `lab`,
`core,lab`; empty or `all` = every pool) selects what a worker or the API's embedded worker
runs. A worker listing `lab` refuses to start without a lab profile (`SF_LAB_PROFILES`).
Run core workers without a lab profile and off the lab network, and lab workers as the only
role attached to it.

**Quotas.** Enforced by the scheduler across all workers that share the database; give every
process the same values. `SF_QUOTA_PROJECT_RUNNING` bounds running jobs per project,
`SF_QUOTA_POOL_RUNNING` (`core=8,lab=2`) running jobs per pool; both use lease-backed slots,
so a crashed worker's slot frees itself after the lease TTL (30 s) and a job at quota simply
stays queued. `SF_QUOTA_PROJECT_QUEUED` refuses a submission beyond that many queued jobs of
the project with `RESOURCE_LIMIT` (HTTP 429); the refused request leaves no idempotency key
behind and can be retried unchanged. Zero or unset means unlimited.

**Kafka.** `kafka-v1` and Debezium sources read the approved topics by direct partition
assignment: no consumer group is joined, no offset is committed and nothing is produced. Each
read starts every partition at its StateForensics checkpoint (new partitions at the earliest
record), and an offset jump after retention is reported as a gap. Brokers must be listed in
`SF_ALLOW_HOSTS`. The connector does not submit another ingest job for a source while the
previous one is queued or running. `just go-test-kafka` runs the read-only checks against a
throwaway local Redpanda broker.

**ClickHouse.** With `SF_CLICKHOUSE_URL` (and `SF_CLICKHOUSE_USER`, `SF_CLICKHOUSE_PASSWORD`,
`SF_CLICKHOUSE_DATABASE`, default `stateforensics`), one core worker at a time (lease
`analytics:clickhouse`) appends new ledger events and the current finding states to
`sf_events` and `sf_findings` every `SF_CLICKHOUSE_SYNC_SECONDS` (60), and rebuilds each
project from PostgreSQL every `SF_CLICKHOUSE_REBUILD_HOURS` (24), which carries retention
purges and deleted projects into the index. The index is derived and rebuildable; PostgreSQL
stays the source of truth. Every row carries its project id and every query binds it as a
parameter. Credentials go in headers, never in the URL. `just go-test-clickhouse` runs the
live checks against a throwaway local server.

**Compose.** `docker compose -f deploy/compose/docker-compose.yml -f
deploy/compose/docker-compose.team.yml up --build -d` starts a core worker, a lab worker,
example quotas, a local Redpanda broker for synthetic topics and a local ClickHouse.

**Helm.** `labWorker.enabled=true` adds a `lab-worker` Deployment (pool `lab`); the
`worker` Deployment and the API's embedded worker then serve only `core`, core workers and
the connector get no lab profile, and the lab NetworkPolicy admits only the API and lab
workers. `quotas.*`, `clickhouse.*` (credentials from `clickhouse.existingSecret`) and
`kafka.allowHosts` set the variables above. Rendering fails when `labWorker.enabled` is set
without `lab.enabled`.

**Throughput.** `benchmarks/stream/run.sh` measures SF-NFR-03 with three worker containers on
one Docker host; see `benchmarks/stream/README.md` for the result and its limits.
