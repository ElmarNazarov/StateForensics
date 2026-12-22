# MySQL snapshot

- **Adapter ids:** `mysql-snapshot-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Approved tables of a MySQL database as one consistent snapshot per read.

## Read-only guarantees

- One pinned connection runs `START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY` and records the GTID set before and after when GTID mode is on.
- Only tables in `scope.tables`; no free-form SQL.
- A login with any write or DDL grant on `*.*`, the database or the table (also through roles) is refused, and so is a login whose grants cannot be read.
- The host must be in `SF_ALLOW_HOSTS`.

## Configuration (SourceSpec v1)

- `secretRef`: the DSN
- `scope.tables`, `scope.entityTypeMap`
- `limits.maxRows`
- `keys`, `fields`, `eventId.field`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/sql.go`
- `internal/sources/egress.go`

## Tests

- `internal/sources/mysql_grants_test.go::TestMySQLGrantsDetectWritePrivileges`
- `internal/sources/sources_test.go::TestSQLRequiresApprovedTablesAndSecret`
- `internal/sources/egress_test.go::TestSQLAndRabbitHostsMustBeAllowlisted`
- `internal/sources/sql_live_test.go::TestSQLLiveMySQLReadOnlySnapshot`

## Limits

- The live test runs against a throwaway MySQL 8.4 container (CI job `sql-live`).
