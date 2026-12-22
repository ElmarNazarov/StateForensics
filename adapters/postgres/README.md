# PostgreSQL snapshot

- **Adapter ids:** `postgres-snapshot-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Approved tables of a PostgreSQL database as one consistent snapshot per read.

## Read-only guarantees

- Every read runs in a `READ ONLY` repeatable-read transaction and records `pg_snapshot`.
- Only tables listed in `scope.tables` are read; there is no free-form SQL.
- A login that can INSERT, UPDATE, DELETE or TRUNCATE an approved table is refused at validation.
- The host must be in `SF_ALLOW_HOSTS`, including fallback hosts.

## Configuration (SourceSpec v1)

- `secretRef`: the DSN (`env://SF_SECRET_<PROJECT>__<NAME>`, `file://<name>` or `vault://<path>`); never in `location`
- `scope.tables`, `scope.entityTypeMap`
- `limits.maxRows`
- `keys`, `fields`, `eventId.field`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/sql.go`
- `internal/sources/egress.go`

## Tests

- `internal/sources/sources_test.go::TestSQLRequiresApprovedTablesAndSecret`
- `internal/sources/sources_test.go::TestSQLNewSnapshotIgnoresStaleCursor`
- `internal/sources/routing_test.go::TestSQLMultiTableRoutesEntityTypes`
- `internal/sources/egress_test.go::TestSQLAndRabbitHostsMustBeAllowlisted`
- `internal/sources/sql_live_test.go::TestSQLLivePostgresReadOnlySnapshot`

## Limits

- The live test (`just go-test-sql-live`, CI job `sql-live`) runs against a throwaway PostgreSQL 17 container.
