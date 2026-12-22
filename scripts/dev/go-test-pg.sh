#!/bin/sh
# Runs every PostgreSQL test (names containing PG) against SF_TEST_PG_DSN and fails when one
# of them was skipped, so a missing database or engine cannot pass as a green run.
# Used by `just go-test-pg` and the CI postgres job.
set -u
: "${SF_TEST_PG_DSN:?SF_TEST_PG_DSN must point at a throwaway PostgreSQL database}"
log=$(mktemp)
go test -count=1 -v -run PG ./internal/... ./tests/contract/ ./tests/recovery/ >"$log" 2>&1
rc=$?
grep -E -- '^(=== RUN|--- (PASS|FAIL|SKIP)|ok|FAIL|PASS)' "$log"
if [ $rc -ne 0 ]; then
  cat "$log"
  exit $rc
fi
if grep -q -- '--- SKIP' "$log"; then
  echo "a PostgreSQL test was skipped:" >&2
  grep -A2 -- '--- SKIP' "$log" >&2
  exit 1
fi
echo "PostgreSQL tests: $(grep -c -- '--- PASS' "$log") passed, none skipped"
