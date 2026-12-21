# Checklists — Read-only sources and ingestion ledger

## Change review (source lifecycle and ingestion breadth)

- [x] No code path writes to a source. SQL runs only SELECT/SHOW inside a READ ONLY transaction. The live
      tests prove that a write inside that transaction fails (PostgreSQL 25006, MySQL 1792).
- [x] Least privilege is checked for both SQL engines and fails closed. A writer role is refused at
      validation and at snapshot time.
- [x] No credential is in fixtures, logs or evidence. Live tests use throwaway roles with synthetic
      passwords inside disposable containers.
- [x] Restricted raw input is readable only with `evidence.raw.read` (owner role), is audited, and
      expires with `raw_days`.
- [x] Four-eyes applies to source approval and to source revisions (the self-approval switch is deployment
      only).
- [x] Every source state change goes through the transition table and is audited.
- [x] Absence semantics are unchanged by SQL dedup: snapshot membership still includes unchanged rows.
- [x] Requirement IDs are unchanged. Traceability and known-limits changes are reported for the owners of
      those files.

## Running the live SQL tests

1. `just go-test-sql-live` (set `SF_SQL_TEST_PREFIX` to give the containers and network a unique prefix).
2. It starts `postgres:17-alpine` and `mysql:8.4` on a private network, waits for TCP readiness, and runs
   `go test -run SQLLive ./internal/sources/` with `SF_REQUIRE_LIVE_TESTS=1`, so a missing database
   fails the run.
3. The containers and the network are removed on exit.

In CI the job `sql-live` runs the same tests with PostgreSQL and MySQL service containers.
