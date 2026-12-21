package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

// SF-FR-34: the engine subprocess runs inside the caller's trace: it receives TRACEPARENT and
// nothing else from the caller's environment (no secrets), and the call is a child span.
func TestEngineSubprocessReceivesTraceparentOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake engine")
	}
	exp := telemetrytest.Install(t)
	bin := filepath.Join(t.TempDir(), "fake-engine")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '{\"ok\":{\"version\":\"%s|%s\"}}' \"$TRACEPARENT\" \"$SF_SECRET_CANARY\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SF_SECRET_CANARY", "leaked")
	c := &Client{Bin: bin, Timeout: 10e9, MaxOutput: 1 << 20}
	ctx, span := telemetry.Start(context.Background(), "reconcile job")
	v, err := c.Version(ctx)
	span.End()
	if err != nil {
		t.Fatal(err)
	}
	tp, secret, _ := strings.Cut(v, "|")
	if !strings.HasPrefix(tp, "00-"+telemetry.TraceID(ctx)+"-") {
		t.Fatalf("engine saw TRACEPARENT %q, want trace %s", tp, telemetry.TraceID(ctx))
	}
	if secret != "" {
		t.Fatal("engine inherited a secret from the caller's environment")
	}
	var engineSpan bool
	for _, s := range exp.GetSpans() {
		if s.Name == "engine version" {
			engineSpan = s.Parent.SpanID() == span.SpanContext().SpanID()
		}
	}
	if !engineSpan {
		t.Fatal("engine call is not a child span of the caller")
	}
	// The traceparent the engine received names the engine span, not the caller's.
	if strings.Contains(tp, span.SpanContext().SpanID().String()) {
		t.Fatal("engine should be given its own span as parent")
	}
}
