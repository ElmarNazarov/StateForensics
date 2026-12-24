package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// §17.1: the process exit code and stderr of a CLI invocation.
func TestCLIExecuteExitCodesAndStderr(t *testing.T) {
	cliEnv(t)
	t.Setenv("SF_OTEL_EXPORTER", "")
	const P = "/v1/projects/prj_t"
	f := cliNewFake(t, map[string]any{
		"POST " + P + "/recovery-plans/plan_1/verify-current-state": map[string]any{"status": "UNKNOWN", "reason": "STILL_MISMATCHED"},
	})
	base := []string{"--server", f.srv.URL, "--token", "t", "-p", "prj_t", "--data-dir", t.TempDir()}
	exec := func(ctx context.Context, args ...string) (int, string, string) {
		t.Helper()
		root := newRoot()
		var out, errb bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(args)
		code := execute(ctx, root, &errb)
		return code, out.String(), errb.String()
	}
	if code, out, _ := exec(context.Background(), "--version"); code != 0 || !strings.Contains(out, "version") {
		t.Fatalf("--version: %d %q", code, out)
	}
	// An exit error prints its message and keeps its code (3: still mismatched).
	code, _, stderr := exec(context.Background(), append(base, "verify-current-state", "plan_1")...)
	if code != 3 || !strings.Contains(stderr, "mismatch still present") {
		t.Fatalf("verify-current-state: %d %q", code, stderr)
	}
	// A server error prints code, message, fields and the request id to quote.
	code, _, stderr = exec(context.Background(), append(base, "project", "policy")...)
	for _, want := range []string{"error: CONFLICT: synthetic conflict", "source: erp", "request_id: req-synthetic"} {
		if code != 2 || !strings.Contains(stderr, want) {
			t.Fatalf("server error: %d, stderr lacks %q: %q", code, want, stderr)
		}
	}
	// An interrupted command exits 130 whatever it returned.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code, _, stderr := exec(ctx, append(base, "project", "policy")...); code != 130 || !strings.Contains(stderr, "interrupted") {
		t.Fatalf("interrupted: %d %q", code, stderr)
	}
	// A bad telemetry setting is refused before any command runs.
	t.Setenv("SF_OTEL_EXPORTER", "carrier-pigeon")
	f.reset()
	if code, _, stderr := exec(context.Background(), append(base, "project", "policy")...); code != 2 || !strings.Contains(stderr, "SF_OTEL_EXPORTER") || len(f.requests()) != 0 {
		t.Fatalf("bad exporter: %d %q %v", code, stderr, f.requests())
	}
}
