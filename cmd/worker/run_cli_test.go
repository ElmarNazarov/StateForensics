package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func cliWorkerEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{"SF_DATA_DIR": t.TempDir(), "SF_DATABASE_URL": "", "SF_METRICS_STATE": "0", "SF_OTEL_EXPORTER": "", "SF_METRICS_LISTEN": "",
		"SF_METRICS_TOKEN": "", "SF_METRICS_TOKEN_FILE": "", "SF_HEALTH_LISTEN": "", "SF_LAB_PROFILES": "", "SF_WORKER_POOLS": "", "SF_CLICKHOUSE_URL": ""} {
		t.Setenv(k, v)
	}
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
}

// The worker serves until its context ends, then drains and returns cleanly; metrics are
// served on SF_METRICS_LISTEN while it runs.
func TestCLIWorkerRunDrainsOnCancel(t *testing.T) {
	cliWorkerEnv(t)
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
		t.Fatal("worker did not drain after cancellation")
	}
}

// Startup refusals: a lab pool without a lab profile, and an unusable metrics address.
func TestCLIWorkerRunRefusesBadConfig(t *testing.T) {
	cliWorkerEnv(t)
	t.Setenv("SF_WORKER_POOLS", "lab")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "SF_LAB_PROFILES") {
		t.Fatalf("lab pool without a profile: %v", err)
	}
	t.Setenv("SF_WORKER_POOLS", "")
	t.Setenv("SF_METRICS_LISTEN", "not-an-address")
	if err := run(context.Background()); err == nil {
		t.Fatal("run accepted an unusable SF_METRICS_LISTEN")
	}
	t.Setenv("SF_METRICS_LISTEN", "")
	t.Setenv("SF_OTEL_EXPORTER", "carrier-pigeon")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "SF_OTEL_EXPORTER") {
		t.Fatalf("bad exporter: %v", err)
	}
}
