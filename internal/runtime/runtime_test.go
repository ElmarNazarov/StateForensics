package runtime

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
)

func TestCommandAIForwardsOnlyAllowlistedEnvAndParsesTypedOutput(t *testing.T) {
	t.Setenv("SF_AI_PROVIDER", "local")
	t.Setenv("SF_DATABASE_URL", "postgres://secret")
	ai := &CommandAI{Command: []string{"sh", "-c", `cat >/dev/null; if [ -n "$SF_DATABASE_URL" ]; then echo leak >&2; exit 9; fi; echo "{\"hypotheses\":[{\"id\":\"h1\",\"p\":\"$SF_AI_PROVIDER\"}]}"`}, Timeout: 5 * time.Second}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no sh")
	}
	out, err := ai.Propose(context.Background(), service.AIRequest{Finding: []byte(`{}`), Graph: []byte(`{}`), Redacted: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || !strings.Contains(string(out[0]), `"p":"local"`) {
		t.Fatalf("unexpected output %s", out)
	}
	bad := &CommandAI{Command: []string{"sh", "-c", "cat >/dev/null; echo not-json"}, Timeout: 5 * time.Second}
	if _, err := bad.Propose(context.Background(), service.AIRequest{}); err == nil {
		t.Fatal("untyped output must be rejected")
	}
}
