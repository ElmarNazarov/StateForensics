# Writing an adapter or plugin

## Built-in source adapters (Go)

An adapter implements `internal/sources.Connector`:

```go
type Connector interface {
    Discover(ctx context.Context) (Discovery, error)                              // schema, sample, read scopes, PII preview
    ReadPage(ctx context.Context, cursor map[string]string, limit int) (Page, error)
    Close() error
}
```

Streaming adapters also implement `Committer.AfterCommit`. It is called only after the
ledger append and checkpoint are durable.

Rules every adapter must follow. Tests live in `internal/sources/*_test.go`; rule 1 for SQL
(the `READ ONLY` transaction) runs against live PostgreSQL and MySQL in the CI job `sql-live`
(`internal/sources/sql_live_test.go`, SF-T-04).

1. It is read-only. It issues no writes, no business acknowledgements and no consumer-group
   commits. SQL runs inside a `READ ONLY` transaction on approved tables, and there is no
   free-form SQL.
2. Credentials come only from `secretRef`, resolved by the service's `EnvSecrets`:
   `env://SF_SECRET_<PROJECT>__<NAME>` (the project's own prefix) or `file://<name>` under
   `$SF_DATA_DIR/secrets/<project-id>/` (never the import root). They never appear in
   `location` (credential-like query parameters are refused), evidence, logs or errors.
3. Every remote connection must target a host in `SF_ALLOW_HOSTS`, including redirects,
   `next` links, database fallback hosts and Kafka brokers advertised by the cluster. Use
   the `egressClient` / `egressDialer` helpers in `internal/sources/egress.go`; a redirect
   may never downgrade `https` to `http`.
4. Malformed input is quarantined with a reason and its raw digest.
5. A page that cannot be read is a gap, not an empty page.
6. Numbers are passed as text, and ids keep leading zeros. Typing is the engine's job.
7. Completeness is reported honestly: `declared-complete`, `snapshot-boundary`,
   `watermark` or `unknown`.

Register the adapter name and its capabilities in `internal/sources/connector.go`, then
add it to the capabilities list and to [sources](sources.md).

## Plugins

Source adapters are built in. Plugins extend two places: **transform** plugins
(`sf.transform/v1`) map a source's raw records to canonical fields before normalization, and
**lab-adapter** plugins (`sf.lab-action/v1`) implement recovery actions inside the isolated
`plugin-lab@1` lab profile. Connector plugins are refused.

### Sandbox

A plugin is a WebAssembly module (WASI preview1 command, for example built with
`GOOS=wasip1 GOARCH=wasm go build`) that reads one `sf-plugin/1` request envelope on stdin
and writes one response envelope on stdout. It runs inside the in-process wazero runtime:

- no filesystem (no pre-opened directory), no network (no socket, and a module importing
  any host function other than WASI preview1 is refused), no environment variables;
- deterministic: the wall clock is fixed at 2000-01-01T00:00:00Z plus virtual time,
  sleeps return at once, randomness is a fixed stream, so the same artifact and input
  always give the same output;
- quotas from the manifest (capped by host maxima): `limits.memory_mb` (linear memory),
  `timeout_ms` and `limits.cpu_ms` (the run is stopped at the smaller one),
  `limits.output_bytes` (stdout), `limits.max_retries` (only after a `RETRYABLE` refusal).
  Breaches end the run with `TIMEOUT` or `QUOTA_EXCEEDED`; a crash is `PLUGIN_FAILED`;
- every response is validated against the typed contract (every record answered once,
  only canonical fields, mocked `mock://` outbound effects only).

Because nothing can be reached from inside the sandbox, `capabilities` must be empty.

### Registry and approval

1. An administrator installs the module under `$SF_PLUGIN_DIR/<name>/<version>/` together
   with `conformance.json` (golden requests and expected outputs). Nothing is downloaded.
2. `POST /v1/plugins` registers the manifest: static preflight (name, semantic version,
   kind and contract, `sf-plugin/1`, pinned `sha256` digest of the installed module, SPDX
   licence, quotas, no capabilities). `name@version` is immutable; a new artifact needs a
   new version and a new approval.
3. `POST /v1/plugins/{plugin}/conformance` runs the contract suite in the sandbox
   (preflight, normal, denied, mismatch, timeout, cancel, retry, cleanup) and stores the
   result with a reproducible digest.
4. `POST /v1/plugins/{plugin}/approve` with `conformance_digest` approves the plugin only for
   the digest of a stored passing run of that exact artifact, by an administrator other than
   the registrant (unless self-approval is enabled).
5. `POST /v1/plugins/{plugin}/revoke` stops every later run; sources using it fail closed.

A source opts in with `"transform": {"plugin": "<name>@<version>", "digest": "sha256:..."}`.
The digest is checked before every run, so a module replaced on disk fails closed. Records
the plugin rejects are quarantined with reason `transform_rejected`; any plugin failure
fails the page (nothing appended, checkpoint unchanged).

