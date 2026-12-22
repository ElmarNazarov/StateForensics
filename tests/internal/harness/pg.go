package harness

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// FreshPG creates an empty database next to SF_TEST_PG_DSN, dropped when the test ends, and
// returns its DSN; without SF_TEST_PG_DSN the test is skipped (the PostgreSQL CI job and
// `just go-test-pg` set it and fail on a skipped PostgreSQL test). A database per test keeps
// these suites apart from the package tests that share SF_TEST_PG_DSN.
func FreshPG(t testing.TB, prefix string) string {
	t.Helper()
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("sf_%s_%d", prefix, time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	})
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(dsn, "/"+cfg.Database+"?", "/"+name+"?", 1)
}
