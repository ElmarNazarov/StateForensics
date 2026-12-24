package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func cliConnectorEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{"SF_DATA_DIR": t.TempDir(), "SF_DATABASE_URL": "", "SF_METRICS_STATE": "0", "SF_OTEL_EXPORTER": "", "SF_METRICS_LISTEN": "",
		"SF_METRICS_TOKEN": "", "SF_METRICS_TOKEN_FILE": "", "SF_LAB_PROFILES": "", "SF_WORKER_POOLS": "", "SF_STREAM_INTERVAL_SECONDS": "1"} {
		t.Setenv(k, v)
	}
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
}

// The connector polls until its context ends and then returns cleanly.
func TestCLIConnectorRunStopsOnCancel(t *testing.T) {
	cliConnectorEnv(t)
	t.Setenv("SF_METRICS_LISTEN", "127.0.0.1:0")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("connector did not stop after cancellation")
	}
}

// Startup refusals: an unusable metrics address and an unknown span exporter.
func TestCLIConnectorRunRefusesBadConfig(t *testing.T) {
	cliConnectorEnv(t)
	t.Setenv("SF_METRICS_LISTEN", "not-an-address")
	if err := run(context.Background()); err == nil {
		t.Fatal("run accepted an unusable SF_METRICS_LISTEN")
	}
	t.Setenv("SF_METRICS_LISTEN", "")
	t.Setenv("SF_OTEL_EXPORTER", "carrier-pigeon")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "SF_OTEL_EXPORTER") {
		t.Fatalf("bad exporter: %v", err)
	}
	t.Setenv("SF_OTEL_EXPORTER", "")
	t.Setenv("SF_DATABASE_URL", "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err := run(context.Background()); err == nil {
		t.Fatal("run started without its database")
	}
}
