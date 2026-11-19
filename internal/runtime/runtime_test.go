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
	out, err := ai.Propose(context.Background(), service.AIRequest{Finding: []byte(`{}`), Graph: []byte(`{}`), Redacted: true, Provider: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || !strings.Contains(string(out[0]), `"p":"local"`) {
		t.Fatalf("unexpected output %s", out)
	}
	bad := &CommandAI{Command: []string{"sh", "-c", "cat >/dev/null; echo not-json"}, Timeout: 5 * time.Second}
	if _, err := bad.Propose(context.Background(), service.AIRequest{Provider: "local"}); err == nil {
		t.Fatal("untyped output must be rejected")
	}
}

// the project's provider is used, never the process-wide one, and a
// local project never receives external provider credentials.
func TestCommandAIUsesTheProjectProviderOnly(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no sh")
	}
	t.Setenv("SF_AI_PROVIDER", "openai")
	t.Setenv("OPENAI_API_KEY", "synthetic-test-key")
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-test-key-2")
	ai := &CommandAI{Command: []string{"sh", "-c", `cat >/dev/null; echo "{\"hypotheses\":[{\"p\":\"$SF_AI_PROVIDER\",\"k\":\"$OPENAI_API_KEY$ANTHROPIC_API_KEY\"}]}"`}, Timeout: 5 * time.Second}
	out, err := ai.Propose(context.Background(), service.AIRequest{Provider: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || string(out[0]) != `{"p":"local","k":""}` {
		t.Fatalf("local project must run the local provider without keys, got %s", out)
	}
	out, err = ai.Propose(context.Background(), service.AIRequest{Provider: "openai"})
	if err != nil || string(out[0]) != `{"p":"openai","k":"synthetic-test-key"}` {
		t.Fatalf("configured external provider: %s %v", out, err)
	}
	for _, p := range []string{"", "off", "anthropic", "other"} {
		if _, err := ai.Propose(context.Background(), service.AIRequest{Provider: p}); err == nil {
			t.Fatalf("provider %q must be refused", p)
		}
	}
	if !ai.Supports("local") || !ai.Supports("openai") || ai.Supports("anthropic") || ai.Supports("off") {
		t.Fatal("Supports must reflect the operator configuration")
	}
}

// local personal mode (admin token, self-approval) never opens a team database.
func TestLocalModeRefusesTeamDatabase(t *testing.T) {
	t.Setenv("SF_DATABASE_URL", "postgres://sf@db.invalid:5432/sf")
	rt, err := Open(context.Background(), Options{DataDir: t.TempDir(), Local: true})
	if err == nil {
		rt.Close()
		t.Fatal("local mode must refuse SF_DATABASE_URL")
	}
	if service.AsError(err).Code != service.CodePolicyDenied {
		t.Fatalf("want POLICY_DENIED, got %v", err)
	}
}

// TestBundleSigningKeyFromEnvironment: replicas must sign with one key from a Secret instead
// of each generating its own under an ephemeral data directory.
func TestBundleSigningKeyFromEnvironment(t *testing.T) {
	t.Setenv("SF_DATABASE_URL", "")
	t.Setenv("SF_S3_ENDPOINT", "")
	t.Setenv("SF_BUNDLE_SIGNING_KEY", "c2VlZA==")
	rt, err := Open(context.Background(), Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	if rt.Svc.Cfg.SigningKey != "c2VlZA==" {
		t.Fatalf("SF_BUNDLE_SIGNING_KEY not wired into the service config: %q", rt.Svc.Cfg.SigningKey)
	}
}
