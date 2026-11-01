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

Rules every adapter must follow, each with a test in `internal/sources/sources_test.go`:

1. It is read-only. It issues no writes, no business acknowledgements and no consumer-group
   commits. SQL runs inside a `READ ONLY` transaction on approved tables, and there is no
   free-form SQL.
2. Credentials come only from `secretRef` (`env://` or `file://` inside the import root).
   They never appear in `location`, evidence, logs or errors.
3. Remote hosts must be in `SF_ALLOW_HOSTS`.
4. Malformed input is quarantined with a reason and its raw digest.
5. A page that cannot be read is a gap, not an empty page.
6. Numbers are passed as text, and ids keep leading zeros. Typing is the engine's job.
7. Completeness is reported honestly: `declared-complete`, `snapshot-boundary`,
   `watermark` or `unknown`.

Register the adapter name and its capabilities in `internal/sources/connector.go`, then
add it to the capabilities list and to [sources](sources.md).

## Plugin registry

`POST /v1/plugins` registers a manifest: name, version, kind (`connector`, `transform` or
`lab-adapter`), a pinned `sha256` digest, an SPDX licence, a typed contract id and its
capabilities. `network:any`, `fs:host`, `exec` and `secret:*` cannot be granted. A
registered plugin stays unapproved until an administrator approves it after conformance
tests.

**Current limit:** the registry and the approval flow exist, but out-of-process plugin
execution does not. Adapters are built in. See [known limits](known-limits.md).
