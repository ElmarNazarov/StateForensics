// Package e2e drives the stateforensics CLI binary end to end against a running team
// deployment (API over HTTP, four-eyes review) on the synthetic examples/erp-demo data.
package e2e_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/tests/internal/harness"
)

// buildCLI compiles cmd/cli into a temporary directory (the binary users run).
func buildCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "stateforensics")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/cli")
	cmd.Dir = harness.RepoRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/cli: %v\n%s", err, out)
	}
	return bin
}

type cli struct {
	t       *testing.T
	bin     string
	dataDir string
	server  string
	project string
}

// run executes the CLI as the holder of token (empty server: offline) and returns its exit
// code and combined output.
func (c *cli) run(token string, args ...string) (int, string) {
	c.t.Helper()
	full := append([]string{"--data-dir", c.dataDir}, args...)
	if c.project != "" {
		full = append([]string{"--project", c.project}, full...)
	}
	cmd := exec.Command(c.bin, full...)
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SF_SERVER=") && !strings.HasPrefix(kv, "SF_TOKEN=") && !strings.HasPrefix(kv, "SF_PROJECT=") {
			env = append(env, kv)
		}
	}
	if token != "" {
		env = append(env, "SF_SERVER="+c.server, "SF_TOKEN="+token)
	}
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, out.String()
	case errors.As(err, &ee):
		return ee.ExitCode(), out.String()
	default:
		c.t.Fatalf("run %v: %v", args, err)
		return -1, ""
	}
}

func (c *cli) want(code int, token string, args ...string) string {
	c.t.Helper()
	got, out := c.run(token, args...)
	if got != code {
		c.t.Fatalf("stateforensics %s: exit %d, want %d\n%s", strings.Join(args, " "), got, code, out)
	}
	return out
}

// SF-FR-38/SF-T-33 context, §9 CLI, §17.1 exit codes: the CLI binary, as three different
// people against one server, takes examples/erp-demo from an empty deployment to a verified
// bundle: init creates the project; the owner registers and validates both sources but
// cannot approve them (four eyes), a second admin does; snapshots are pulled; a rule set is
// applied by the owner and approved by a reviewer; the reconciliation reports the known
// confirmed mismatch through the gate (exit 3); a recovery plan is synthesized, the owner's
// own export approval is refused and the reviewer's accepted; the signed bundle is exported
// and replayed offline (no server): untrusted without the deployment's public key (exit 4),
// verified and reproduced with it, and a tampered copy fails replay.
func TestCLIFromInitToReplayWithFourEyes(t *testing.T) {
	w := harness.New(t)
	ex := harness.ExampleDir(t)
	alice, bob, carol := w.Token(t, "alice"), w.Token(t, "bob"), w.Token(t, "carol")
	c := &cli{t: t, bin: buildCLI(t), dataDir: t.TempDir(), server: w.URL}

	var prj map[string]any
	if err := json.Unmarshal([]byte(c.want(0, alice, "-o", "json", "init", "--name", "erp-demo")), &prj); err != nil || prj["id"] == "" {
		t.Fatalf("init: %v %v", prj, err)
	}
	c.project = prj["id"].(string)
	c.want(0, alice, "project", "add-member", "bob", "reviewer")
	c.want(0, alice, "project", "add-member", "carol", "admin")

	for _, f := range []string{"erp.source.yaml", "warehouse.source.yaml"} {
		c.want(0, alice, "source", "validate", "--spec", filepath.Join(ex, f))
	}
	for _, s := range []string{"erp", "warehouse"} {
		if code, out := c.run(alice, "source", "approve", s); code == 0 {
			t.Fatalf("the author approved its own source %s:\n%s", s, out)
		}
		c.want(0, carol, "source", "approve", s)
		c.want(0, alice, "snapshot", "pull", "--source", s)
	}

	rs := strings.TrimSpace(c.want(0, alice, "-o", "id", "rules", "apply", "--spec", filepath.Join(ex, "rules.json")))
	if code, _ := c.run(alice, "rules", "approve", rs); code == 0 {
		t.Fatal("the author approved its own rule set")
	}
	c.want(0, bob, "rules", "approve", rs)
	out := c.want(3, alice, "reconcile", "run", "--ruleset", rs, "--cutoff", harness.Cutoff)
	if !strings.Contains(out, "CONFIRMED_MISMATCH") {
		t.Fatalf("reconcile output: %s", out)
	}
	finding := strings.TrimSpace(c.want(0, alice, "findings", "--status", "confirmed", "-o", "id"))
	if finding == "" || strings.Contains(finding, "\n") {
		t.Fatalf("want exactly one confirmed finding, got %q", finding)
	}
	c.want(0, alice, "explain", finding)
	plan := strings.TrimSpace(c.want(0, alice, "-o", "id", "plan", finding))
	if code, out := c.run(alice, "approve", plan, "--scope", "export"); code == 0 {
		t.Fatalf("the plan author approved its own export:\n%s", out)
	}
	c.want(0, bob, "approve", plan, "--scope", "export", "--comment", "reviewed")
	bundle := filepath.Join(t.TempDir(), "case.zip")
	c.want(0, alice, "export", plan, "--out", bundle)

	// Offline, the signer is trusted only with the deployment's public key, which the
	// operator distributes out of band (§17.1: an untrusted signer is exit 4).
	if code, out := c.run("", "replay", bundle); code != 4 || !strings.Contains(out, "not trusted") {
		t.Fatalf("replay without the deployment key: exit %d\n%s", code, out)
	}
	var key struct {
		PublicKey string `json:"public_key"`
	}
	if raw, err := os.ReadFile(filepath.Join(w.Dir, "keys", "bundle-signing.json")); err != nil || json.Unmarshal(raw, &key) != nil || key.PublicKey == "" {
		t.Fatalf("deployment public key: %v", err)
	}
	replay := c.want(0, "", "-o", "json", "replay", bundle, "--trusted-key", key.PublicKey)
	var res map[string]any
	if err := json.Unmarshal([]byte(replay), &res); err != nil {
		t.Fatalf("replay output: %v\n%s", err, replay)
	}
	if res["valid"] != true || res["finding_reproduced"] != true || res["reproduced_category"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("offline replay: %v", res)
	}

	raw, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Replace(raw, []byte("CONFIRMED_MISMATCH"), []byte("CONFIRMED_MISMATCX"), 1)
	if bytes.Equal(tampered, raw) {
		tampered = append([]byte{}, raw...)
		tampered[len(tampered)/2] ^= 0xff
	}
	bad := filepath.Join(t.TempDir(), "tampered.zip")
	if err := os.WriteFile(bad, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := c.run("", "replay", bad, "--trusted-key", key.PublicKey); code == 0 {
		t.Fatalf("a tampered bundle replayed:\n%s", out)
	}
	c.want(0, alice, "audit")
}
