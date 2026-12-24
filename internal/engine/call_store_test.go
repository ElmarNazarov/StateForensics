package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// storeFakeEngine writes a POSIX shell script that stands in for sf-engine.
func storeFakeEngine(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake engine is a POSIX shell script")
	}
	p := filepath.Join(t.TempDir(), "fake-engine")
	if err := os.WriteFile(p, []byte("#!/bin/sh\ncat >/dev/null\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The engine boundary maps every way the process can misbehave to a typed error (ADR-0001):
// timeouts and oversized output are resource limits, crashes and malformed output are internal
// errors, and an engine error envelope is returned as is.
func TestStoreEngineCallFailures(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, script string
		timeout      time.Duration
		maxOut       int
		code, msg    string
	}{
		{"timeout", "exec sleep 5", 200 * time.Millisecond, 1 << 20, "RESOURCE_LIMIT", "timeout"},
		{"too large", `echo '{"ok":{"a":"0123456789"}}'`, time.Minute, 8, "RESOURCE_LIMIT", "too large"},
		{"crash", "echo boom >&2; exit 3", time.Minute, 1 << 20, "INTERNAL_ERROR", "boom"},
		{"invalid json", "echo not-json", time.Minute, 1 << 20, "INTERNAL_ERROR", "invalid JSON"},
		{"engine error", `echo '{"error":{"code":"INVALID_INPUT","message":"bad rules"}}'`, time.Minute, 1 << 20, "INVALID_INPUT", "bad rules"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := &Client{Bin: storeFakeEngine(t, c.script), Timeout: c.timeout, MaxOutput: c.maxOut}
			err := cl.Call(ctx, "reconcile", map[string]any{"x": 1}, nil)
			e, ok := err.(*Error)
			if !ok || e.Code != c.code || !strings.Contains(e.Error(), c.msg) {
				t.Fatalf("want %s containing %q, got %v", c.code, c.msg, err)
			}
		})
	}
	ok := &Client{Bin: storeFakeEngine(t, `echo '{"ok":{"version":"9.9.9"}}'`), Timeout: time.Minute, MaxOutput: 1 << 20}
	if err := ok.Call(ctx, "version", nil, nil); err != nil {
		t.Fatalf("a nil output target discards the payload: %v", err)
	}
	if v, err := ok.Version(ctx); err != nil || v != "9.9.9" {
		t.Fatalf("version: %q %v", v, err)
	}
	if err := ok.Call(ctx, "x", map[string]any{"c": make(chan int)}, nil); err == nil {
		t.Fatal("an unencodable request must fail")
	}
	if err := ok.Call(ctx, "x", []int{1}, nil); err == nil || !strings.Contains(err.Error(), "must be an object") {
		t.Fatalf("a non-object request: %v", err)
	}
	if got := truncate(strings.Repeat("e", 600), 500); len(got) != 500 {
		t.Fatalf("truncate: %d", len(got))
	}
}

// Without SF_ENGINE_BIN the client runs sf-engine from PATH.
func TestStoreEngineDefaultBinary(t *testing.T) {
	t.Setenv("SF_ENGINE_BIN", "")
	if c := New(); c.Bin != "sf-engine" || c.Timeout <= 0 || c.MaxOutput <= 0 {
		t.Fatalf("defaults: %+v", c)
	}
}
