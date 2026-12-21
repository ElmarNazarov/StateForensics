# Operations

## Processes

All of them ship in one image ([deploy/docker/Dockerfile](../../deploy/docker/Dockerfile)):

| Binary | Role |
|---|---|
| `stateforensics-api` | REST API, web UI (`SF_WEB_DIR`), metrics; runs an embedded worker unless `SF_EMBEDDED_WORKER` is set to something other than `1` |
| `stateforensics-worker` | job queue (ingest, reconcile, rehearse), lease reaper (every 15 s), schedules (every 30 s), retention purge (hourly), scheduled backups (`SF_BACKUP_DIR`, every `SF_BACKUP_INTERVAL`) |
| `stateforensics-connector` | submits an ingest job for every approved streaming source each `SF_STREAM_INTERVAL_SECONDS` |
| `stateforensics-labsvc` | isolated lab fixture for profile `compose-demo@1` |
| `stateforensics-mcp` | MCP server over stdio, or Streamable HTTP with `-http`; see [integrations](integrations.md#mcp) |
| `stateforensics` | CLI (local in-process or `--server`); also `keygen`, `backup`, `restore`, `doctor` |

## Configuration

Every environment variable the Go binaries read:

| Variable | Read by | Default | Purpose |
|---|---|---|---|
| `SF_DATA_DIR` | all | `.stateforensics` | local state: file store (`meta/`), file CAS (`cas/`), signing key (`keys/`), file secrets (`secrets/<project-id>/`), bootstrap token, `cli.json` |
| `SF_DATABASE_URL` | all | (file store) | PostgreSQL metadata store; migrations run on start. Local CLI mode refuses to start when it is set |
| `SF_S3_ENDPOINT`, `SF_S3_BUCKET`, `SF_S3_ACCESS_KEY`, `SF_S3_SECRET_KEY` | all | (file CAS); bucket `stateforensics` | S3-compatible content-addressed storage |
| `SF_S3_INSECURE` | all | (TLS) | any non-empty value makes the S3 client use plain HTTP |
| `SF_IMPORT_ROOT` | all | CLI `.`; servers `$SF_DATA_DIR/imports`; image `/imports` | the only directory file sources may read (see [sources](sources.md#files-and-the-import-root)) |
| `SF_ALLOW_HOSTS` | all | (deny) | comma-separated hosts or `host:port` that HTTP, REST, OData, SQL, Kafka and RabbitMQ adapters may reach; `*` = any |
| `SF_SECRET_<PROJECT>__<NAME>` | all | — | source credentials named by `secretRef: env://...`; see [sources](sources.md#credentials-secretref) |
| `SF_ENGINE_BIN` | all | `sf-engine` next to the binary, else on `PATH` | the Rust engine |
| `SF_BUNDLE_SIGNING_KEY` | all | (generated in `$SF_DATA_DIR/keys`) | base64 32-byte Ed25519 seed shared by every pod; generate with `stateforensics keygen`. It also signs audit checkpoints |
| `SF_AUDIT_DAYS` | all | `90` | audit retention (30–3650 days) for deployment-wide events and events of deleted projects; projects use their own `audit_days` |
| `SF_BACKUP_DIR` | worker | (off) | directory for scheduled backups (metadata snapshot plus a copy of every CAS object) |
| `SF_BACKUP_INTERVAL` | worker | `10m` | scheduled backup period (at least `1m`); it bounds the recovery point |
| `SF_BACKUP_KEEP` | worker | `7` | number of scheduled backups kept |
| `SF_BUNDLE_PUBLIC_KEY` | all | (derived) | optional; must match the seed, otherwise start-up of signing fails |
| `SF_ALLOW_SELF_APPROVAL` | all | `false` | `true` lets authors approve their own rules, plans and schedules (personal deployments only); local CLI mode on a file store always allows it |
| `SF_LAB_PROFILES` | all | (none) | `profile=url` pairs, for example `compose-demo@1=http://lab:8099` |
| `SF_LAB_ALLOW_HOSTS` | all | (loopback only) | comma-separated lab hostnames accepted besides loopback; required when `SF_LAB_PROFILES` points at another host |
| `SF_LAB_PROFILE` | all | `compose-demo@1` | profile used when a rehearsal names none |
| `SF_LAB_INPROCESS` | all | `0` | `1` starts the lab fixture in-process on loopback when no `SF_LAB_PROFILES` is set (local CLI mode always does) |
| `SF_AI_CMD` | all | (off) | AI helper command; see [integrations](integrations.md#ai-assistance) |
| `SF_AI_PROVIDER` | all | (none) | the external provider (`openai` or `anthropic`) the operator configured; `local` needs nothing |
| `SF_AI_MODEL`, `SF_AI_BASE_URL`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` | AI helper | — | forwarded only to the helper, and only for the provider a project selected |
| `SF_LISTEN` | api | `127.0.0.1:8080` | API listen address |
| `SF_WEB_DIR` | api | (none) | serve the exported web UI on the same origin |
| `SF_BOOTSTRAP_ADMIN` | api | (none) | subject of a one-time admin token (see below) |
| `SF_OIDC_ISSUER`, `SF_OIDC_CLIENT_ID`, `SF_OIDC_SUBJECT_CLAIM` | api | (off); claim `sub` | accept OIDC access tokens in addition to `sf_` tokens |
| `SF_EMBEDDED_WORKER` | api | `1` | run a worker inside the API process |
| `SF_WORKER_CONCURRENCY` | api, worker | 2 (api), 4 (worker) | parallel jobs |
| `SF_HEALTH_LISTEN` | worker | (off) | worker `/healthz` endpoint |
| `SF_STREAM_INTERVAL_SECONDS` | connector | `30` | streaming poll interval |
| `SF_LAB_LISTEN` | labsvc | `127.0.0.1:8099` | lab fixture listen address |
| `SF_MCP_HTTP`, `SF_MCP_TLS_CERT`, `SF_MCP_TLS_KEY` | mcp | (stdio) | same as `-http`, `-tls-cert`, `-tls-key` |
| `SF_MCP_SUBJECT` | mcp | `svc:mcp-agent` | subject of the token the local stdio MCP server issues itself |
| `SF_SERVER`, `SF_TOKEN` | cli, mcp | (local) | use a running API server instead of the local data directory |
| `SF_PROJECT` | cli | — | default `--project` |
| `SF_LOG` | cli | — | `debug` enables CLI logging |

The compose file also reads `SF_DB_PASSWORD` and `SF_IMPORTS_DIR`; these are compose
variables, not read by the binaries.

## Health and metrics

`/healthz` reports liveness and `/readyz` checks the store. `/metrics` (Prometheus)
exposes `sf_http_requests_total`, `sf_http_request_seconds` and the Go runtime collectors.
`GET /v1/ops/doctor` and `stateforensics doctor` (admin) check the engine, metadata store,
CAS, lab, `source-secrets` (sources whose `secretRef` uses an unsupported form or points at
a missing `file://` secret; see [sources](sources.md#credentials-secretref)) and memory, and
confirm that live execution is disabled. A failing check makes the CLI exit 5.
`GET /v1/ops/connector-health` lists source states, completeness and last errors.

## Bootstrap admin

With `SF_BOOTSTRAP_ADMIN=<subject>` the API issues one admin token (90 days) per
installation, records that it did so in the metadata store, and writes the token to
`$SF_DATA_DIR/bootstrap-admin.token` (mode 0600, never logged) on the pod that issued it.
If that file is lost (for example a pod without a persistent `/data` restarted), revoke the
token and issue a new admin token; the API will not issue a second bootstrap token.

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

Limits: the chain is unkeyed, so someone who can write the backup can recompute it end to
end, and a cut tail is visible only through the `ops.restore` event.

### Scheduled backups

With `SF_BACKUP_DIR` set, the worker writes a backup every `SF_BACKUP_INTERVAL` (default
10 minutes; one worker per interval when several share the directory):

- `sf-backup-<UTC time>.json` — one consistent metadata snapshot (PostgreSQL: one
  `REPEATABLE READ` read-only transaction), published by rename, so a crash never leaves a
  partial file under that name;
- `cas/<namespace>/<hex digest>` — every CAS object, copied once (content-addressed, never
  rewritten) and checked against its digest;
- `sf-backup-<UTC time>.cas` — the objects that backup needs.

The newest `SF_BACKUP_KEEP` backups are kept; objects that no kept backup lists are removed
with the backup that rotated out, so evidence deleted by retention leaves the backups within
`SF_BACKUP_KEEP × SF_BACKUP_INTERVAL`. A restore from a scheduled backup puts its objects
back into the CAS (an object already present is left alone) and then restores the metadata
as above. Copy the backup directory off the host; the recovery point assumes it survives
the failure.

Measured with `just bench-ops` (`benchmarks/sfops`, artifact in `benchmarks/results/`):
the lease recovery time of SF-NFR-17 with the production lease and reaper timings, and the
backup duration, restore time and restored-state comparison of SF-NFR-18 for a reference
dataset. The RPO bound is the backup interval plus the measured backup duration; results
hold for the dataset size and machine recorded in the artifact.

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

## Retention

Per-project settings (`retention` on the project): `sanitized_days` (default 30),
`raw_days` (default 7), `audit_days` (default 90) and `legal_hold`. The
worker applies retention hourly; `POST /v1/ops/purge` applies it at once.

| What | Rule |
|---|---|
| Quarantine records (raw) | deleted `raw_days` after they were quarantined |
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
them still has. From that time on the ledger still holds the state of every entity; a
reconciliation or investigation whose cutoff is earlier treats that source as a gap
(`SOURCE_GAP`). Later cutoffs are unaffected, so with repeated SQL snapshot reads only
cutoffs before the oldest kept read become gaps. Pruning works per source key, so when a
crosswalk maps several keys of one source to one logical entity, the history kept for that
entity may not be contiguous.

Audit retention: all projects share one hash chain, so only its head can be deleted. The
longest prefix of expired events is pruned behind a checkpoint (sequence, hash of the last
pruned event, running count) signed with the deployment's Ed25519 key; verification starts
at the checkpoint, and a restore refuses a backup whose checkpoint this deployment's key did
not sign. An expired event that sits behind a kept one (for example a later event of a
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
connector and the lab fixture, all bound to 127.0.0.1. Put files for file sources in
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

Pods run as non-root with a read-only root filesystem, all capabilities dropped, and no
service account token. The lab Deployment gets a NetworkPolicy that allows ingress only
from the API and worker, and no egress at all. The chart passes `helm lint` and
`helm template` checks (`scripts/dev/deploy-check.sh`); it has not been installed on a real
cluster in this repository.
