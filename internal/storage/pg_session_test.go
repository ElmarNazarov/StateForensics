package storage

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestPGSessionGuardsDefaultsAndDSNOverrides (SF-NFR-17): every pooled connection gets the
// idle-in-transaction timeout and TCP keepalives, so a transaction of a process whose node
// vanished (no FIN/RST ever reaches the server) cannot hold its row and advisory locks
// forever; a parameter set in the DSN wins over the default. No database needed.
func TestPGSessionGuardsDefaultsAndDSNOverrides(t *testing.T) {
	cfg, err := pgPoolConfig("postgres://u:p@db:5432/sf?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	got := sessionGuardSQL(cfg.ConnConfig.RuntimeParams)
	for _, want := range []string{
		"set_config('idle_in_transaction_session_timeout', '60s', false)",
		"set_config('tcp_keepalives_idle', '30', false)",
		"set_config('tcp_keepalives_interval', '10', false)",
		"set_config('tcp_keepalives_count', '3', false)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("session guards %q lack %s", got, want)
		}
	}
	if cfg.AfterConnect == nil {
		t.Fatal("the pool does not apply the session guards to new connections")
	}

	cfg, err = pgPoolConfig("postgres://u:p@db:5432/sf?sslmode=disable&idle_in_transaction_session_timeout=0")
	if err != nil {
		t.Fatal(err)
	}
	got = sessionGuardSQL(cfg.ConnConfig.RuntimeParams)
	if strings.Contains(got, "idle_in_transaction_session_timeout") {
		t.Errorf("a DSN value must win over the default: %q", got)
	}
	if v := cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"]; v != "0" {
		t.Errorf("the DSN value is sent as given, got %q", v)
	}
	if !strings.Contains(got, "tcp_keepalives_idle") {
		t.Errorf("other guards stay on: %q", got)
	}
}

// TestPGAbandonedTransactionReleasesLocks (SF-NFR-17): a transaction whose client stops
// talking (here: idles past a 1 s timeout set in the DSN) is ended by the server, and the
// project ledger lock it held is free for the next writer. Without the guard the next
// writer waits until the server's TCP keepalive gives up, two hours by default.
func TestPGAbandonedTransactionReleasesLocks(t *testing.T) {
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	ctx := context.Background()

	// The default guards reach the session.
	cfg, err := pgPoolConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var idle, keep string
	if err := pool.QueryRow(ctx, "SELECT current_setting('idle_in_transaction_session_timeout'), current_setting('tcp_keepalives_idle')").Scan(&idle, &keep); err != nil {
		t.Fatal(err)
	}
	if idle != "1min" {
		t.Errorf("idle_in_transaction_session_timeout = %q, want 1min", idle)
	}
	if keep != "30" && keep != "0" { // 0 on a Unix-domain socket, where keepalives do not apply
		t.Errorf("tcp_keepalives_idle = %q, want 30", keep)
	}

	// An abandoned holder of the ledger lock is ended and the lock released.
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("idle_in_transaction_session_timeout", "1s")
	u.RawQuery = q.Encode()
	short, err := pgPoolConfig(u.String())
	if err != nil {
		t.Fatal(err)
	}
	holderPool, err := pgxpool.NewWithConfig(ctx, short)
	if err != nil {
		t.Fatal(err)
	}
	defer holderPool.Close()
	holder, err := holderPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	const lock = "SELECT pg_advisory_xact_lock(hashtext('events:prj_abandoned'))"
	if _, err := holder.Exec(ctx, lock); err != nil {
		t.Fatal(err)
	}
	// The holder now says nothing, like a process whose node was lost mid-transaction.
	next, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = next.Close(context.Background()) }()
	if _, err := next.Exec(ctx, "SET lock_timeout = '15s'"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	tx, err := next.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, lock); err != nil {
		t.Fatalf("the next writer did not get the lock of the abandoned transaction: %v", err)
	}
	_ = tx.Rollback(ctx)
	if waited := time.Since(start); waited > 10*time.Second {
		t.Errorf("the lock was released after %s, want about the 1 s timeout", waited)
	}
	// The abandoned transaction is gone: its next statement fails.
	if _, err := holder.Exec(ctx, "SELECT 1"); err == nil {
		t.Error("the abandoned transaction is still open")
	} else if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("unexpected error: %v", err)
	}
}
