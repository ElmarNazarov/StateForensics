package runtime

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func TestCommandAIForwardsOnlyAllowlistedEnvAndParsesTypedOutput(t *testing.T) {
	t.Setenv("SF_AI_PROVIDER", "local")
	t.Setenv("SF_DATABASE_URL", "postgres://secret")
	ai := &CommandAI{Command: []string{"sh", "-c", `cat >/dev/null; if [ -n "$SF_DATABASE_URL" ]; then echo leak >&2; exit 9; fi; echo "{\"hypotheses\":[{\"id\":\"h1\",\"p\":\"$SF_AI_PROVIDER\"}]}"`}, Timeout: 5 * time.Second}
	needSh(t)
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

// The AI helper's own rejections (schema, limits) are passed on, not dropped.
func TestCommandAIPassesOnRejections(t *testing.T) {
	needSh(t)
	t.Setenv("SF_AI_PROVIDER", "local")
	ai := &CommandAI{Command: []string{"sh", "-c", `cat >/dev/null; echo '{"hypotheses":[{"id":"h1"}],"rejected":[{"id":"h2","reason":"invalid evidence reference"}]}'`}, Timeout: 5 * time.Second}
	hyps, rejected, err := ai.ProposeWithRejections(context.Background(), service.AIRequest{Provider: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hyps) != 1 || len(rejected) != 1 || !strings.Contains(string(rejected[0]), `"reason":"invalid evidence reference"`) {
		t.Fatalf("hypotheses %s rejected %s", hyps, rejected)
	}
}

// The project's provider is used, never the process-wide one, and a
// local project never receives external provider credentials.
func TestCommandAIUsesTheProjectProviderOnly(t *testing.T) {
	needSh(t)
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

// needSh skips tests whose helper command is a POSIX shell script.
func needSh(t *testing.T) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("helper command is a POSIX shell script")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
}

// Local personal mode (admin token, self-approval) never opens a team database.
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

// Worker pools and quotas come from the environment; a lab worker without a lab profile and
// malformed values refuse to start.
func TestWorkerPoolsAndQuotaFromEnvironment(t *testing.T) {
	t.Setenv("SF_DATABASE_URL", "")
	t.Setenv("SF_S3_ENDPOINT", "")
	t.Setenv("SF_LAB_PROFILES", "")
	t.Setenv("SF_LAB_INPROCESS", "")
	t.Setenv("SF_WORKER_POOLS", "core")
	t.Setenv("SF_QUOTA_PROJECT_RUNNING", "2")
	t.Setenv("SF_QUOTA_PROJECT_QUEUED", "50")
	t.Setenv("SF_QUOTA_POOL_RUNNING", "lab=1")
	rt, err := Open(context.Background(), Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	j := rt.Svc.Jobs
	if len(j.Pools) != 1 || j.Pools[0] != service.PoolCore || j.Quota.ProjectRunning != 2 || j.Quota.ProjectQueued != 50 || j.Quota.PoolRunning[service.PoolLab] != 1 {
		t.Fatalf("pools %v quota %+v", j.Pools, j.Quota)
	}
	rt.Close()
	t.Setenv("SF_WORKER_POOLS", "lab")
	if rt, err := Open(context.Background(), Options{DataDir: t.TempDir()}); err == nil {
		rt.Close()
		t.Fatal("a lab worker without a lab profile must refuse to start")
	}
	t.Setenv("SF_LAB_PROFILES", "compose-demo@1=http://lab:8099")
	rt, err = Open(context.Background(), Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("lab worker with a lab profile: %v", err)
	}
	rt.Close()
	t.Setenv("SF_WORKER_POOLS", "gpu")
	if rt, err := Open(context.Background(), Options{DataDir: t.TempDir()}); err == nil {
		rt.Close()
		t.Fatal("unknown pool must be refused")
	}
	t.Setenv("SF_WORKER_POOLS", "")
	t.Setenv("SF_QUOTA_POOL_RUNNING", "lab=many")
	if rt, err := Open(context.Background(), Options{DataDir: t.TempDir()}); err == nil {
		rt.Close()
		t.Fatal("malformed quota must be refused")
	}
}

// A start-up that fails after the metadata store is open must release it: the data-directory
// lock and its file handle (on Windows an open handle also keeps the directory from being
// deleted), so a retry in the same process, or another process, can open the store.
func TestFailedOpenReleasesTheStore(t *testing.T) {
	t.Setenv("SF_DATABASE_URL", "")
	t.Setenv("SF_S3_ENDPOINT", "")
	t.Setenv("SF_LAB_PROFILES", "")
	t.Setenv("SF_WORKER_POOLS", "gpu")
	dir := t.TempDir()
	if rt, err := Open(context.Background(), Options{DataDir: dir}); err == nil {
		rt.Close()
		t.Fatal("unknown pool must be refused")
	}
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		t.Fatalf("the store of a failed Open is still held: %v", err)
	}
	_ = st.Close()
	t.Setenv("SF_WORKER_POOLS", "")
	t.Setenv("SF_S3_ENDPOINT", "https://s3.example.test/with/path")
	if rt, err := Open(context.Background(), Options{DataDir: dir}); err == nil {
		rt.Close()
		t.Fatal("an S3 endpoint with a path must be refused")
	}
	st, err = storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		t.Fatalf("the store of a failed Open is still held: %v", err)
	}
	_ = st.Close()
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

// A configured signing key must come with its own public key: a mismatched pair would sign
// bundles that fail trust on replay, so startup refuses it.
func TestBundleSigningKeyPairMustMatch(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 7
	pub := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey))
	other := base64.StdEncoding.EncodeToString(make([]byte, ed25519.PublicKeySize))
	t.Setenv("SF_DATABASE_URL", "")
	t.Setenv("SF_S3_ENDPOINT", "")
	t.Setenv("SF_BUNDLE_SIGNING_KEY", base64.StdEncoding.EncodeToString(seed))
	for _, tc := range []struct {
		pub string
		ok  bool
	}{{pub, true}, {"", true}, {other, false}} {
		t.Setenv("SF_BUNDLE_PUBLIC_KEY", tc.pub)
		rt, err := Open(context.Background(), Options{DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		got, err := rt.Svc.PublicKey(context.Background())
		rt.Close()
		if tc.ok && (err != nil || got != pub) {
			t.Fatalf("public %q: got %q, %v; want the key derived from the seed", tc.pub, got, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "does not match")) {
			t.Fatalf("mismatched SF_BUNDLE_PUBLIC_KEY must be refused, got %q, %v", got, err)
		}
	}
	t.Setenv("SF_BUNDLE_SIGNING_KEY", "c2VlZA==")
	t.Setenv("SF_BUNDLE_PUBLIC_KEY", "")
	rt, err := Open(context.Background(), Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	if _, err := rt.Svc.PublicKey(context.Background()); err == nil || !strings.Contains(err.Error(), "stateforensics keygen") {
		t.Fatalf("a malformed seed must be refused with the keygen hint, got %v", err)
	}
}
