# Operations

## Processes

All of them ship in one image ([deploy/docker/Dockerfile](../../deploy/docker/Dockerfile)):

| Binary | Role |
|---|---|
| `stateforensics-api` | REST API, web UI (`SF_WEB_DIR`), metrics; can run an embedded worker (`SF_EMBEDDED_WORKER=1`) |
| `stateforensics-worker` | job queue (ingest, reconcile, rehearse), lease reaper, schedules, retention purge |
| `stateforensics-connector` | polls approved STREAMING sources |
| `stateforensics-labsvc` | isolated lab fixture for profile `compose-demo@1` |
| `stateforensics-mcp` | MCP server over stdio |
| `stateforensics` | CLI (local in-process or `--server`) |

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `SF_DATA_DIR` | `.stateforensics` | local state, file CAS, bootstrap token |
| `SF_DATABASE_URL` | (file store) | PostgreSQL metadata store; migrations run on start |
| `SF_S3_ENDPOINT`, `SF_S3_BUCKET`, `SF_S3_ACCESS_KEY`, `SF_S3_SECRET_KEY`, `SF_S3_INSECURE` | (file CAS) | S3-compatible content-addressed storage, needed when several pods share artifacts |
| `SF_LISTEN` | `127.0.0.1:8080` | API listen address |
| `SF_WEB_DIR` | (none) | serve the exported web UI on the same origin |
| `SF_BOOTSTRAP_ADMIN` | (none) | subject for a one-time admin token written to `$SF_DATA_DIR/bootstrap-admin.token` (mode 0600, never logged) |
| `SF_OIDC_ISSUER`, `SF_OIDC_CLIENT_ID`, `SF_OIDC_SUBJECT_CLAIM` | (off) | accept OIDC access tokens in addition to `sf_` tokens |
| `SF_LAB_PROFILES` | (none) | `profile=url` pairs, for example `compose-demo@1=http://lab:8099` |
| `SF_LAB_INPROCESS` | `0` | start the lab fixture in-process on loopback (development) |
| `SF_IMPORT_ROOT` | `.` | the only directory file sources and `file://` secrets may read |
| `SF_ALLOW_HOSTS` | (deny) | comma-separated hosts that HTTP, OData and webhook adapters may reach |
| `SF_ENGINE_BIN` | `sf-engine` on PATH | the Rust engine |
| `SF_AI_CMD` | (off) | AI helper command; see [integrations](integrations.md) |
| `SF_ALLOW_SELF_APPROVAL` | `false` | let authors approve their own items (personal deployments only) |
| `SF_HEALTH_LISTEN` | (off) | worker health endpoint |

## Health and metrics

`/healthz` reports liveness and `/readyz` checks the store. `/metrics` (Prometheus)
exposes `sf_http_requests_total`, `sf_http_request_seconds` and the Go runtime collectors.
`GET /v1/ops/doctor` (admin) checks the engine, store, CAS, lab and runtime, and confirms
that live execution is disabled. `GET /v1/ops/connector-health` lists source states,
completeness and last errors.

## Backup, restore, disaster recovery

```sh
stateforensics backup --out meta.json      # admin; metadata only, file mode 0600
stateforensics restore --in meta.json
```

The CAS holds immutable, content-addressed artifacts. Back it up with your object-store
or volume tooling. Restoring metadata whose artifacts are missing is reported by `doctor`
and by bundle replay, and is never silently accepted. PostgreSQL should use its own
PITR/WAL archiving. The RPO ≤ 15 min and RTO ≤ 2 h targets (SF-NFR-18) have **not** been
measured yet.

A lost worker's lease expires, and the reaper re-queues the job. Ingest commits a
checkpoint only after the ledger entry is durable, so a retry never duplicates an accepted
record.

## Retention

Per-project defaults: sanitized artifacts 30 days, raw quarantine 7 days, audit 90 days.
A `legal_hold` stops deletion. `POST /v1/ops/purge` applies retention immediately, and the
worker applies it periodically. Deleting a project under legal hold is refused.

## Kubernetes

```sh
kubectl create secret generic stateforensics --from-literal=SF_DATABASE_URL=postgres://...
helm install sf deploy/helm/stateforensics --set api.bootstrapAdmin=admin \
  --set s3.enabled=true --set s3.endpoint=minio.example:9000
```

Pods run as non-root with a read-only root filesystem, all capabilities dropped, and no
service account token. The lab Deployment gets a NetworkPolicy that allows ingress only
from the API and worker, and no egress at all.
