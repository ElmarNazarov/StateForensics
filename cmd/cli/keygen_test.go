package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// keygen produces the SF_BUNDLE_SIGNING_KEY / SF_BUNDLE_PUBLIC_KEY pair the Helm chart and
// servers expect: a base64 Ed25519 seed and its matching base64 public key.
func TestKeygenWritesMatchingBundleKeyPair(t *testing.T) {
	out := filepath.Join(t.TempDir(), "bundle-signing.env")
	root := newRoot()
	var stdout bytes.Buffer
	root.SetOut(&stdout)
	root.SetArgs([]string{"keygen", "--out", out})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(out); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v, want 0600", fi.Mode().Perm())
	}
	env := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			t.Fatalf("not an env file line: %q", l)
		}
		env[k] = v
	}
	seed, err := base64.StdEncoding.DecodeString(env["SF_BUNDLE_SIGNING_KEY"])
	if err != nil || len(seed) != ed25519.SeedSize {
		t.Fatalf("signing key must be a base64 32-byte seed: %v", err)
	}
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	if env["SF_BUNDLE_PUBLIC_KEY"] != base64.StdEncoding.EncodeToString(pub) {
		t.Fatal("public key does not match the signing key")
	}
	if strings.Contains(stdout.String(), env["SF_BUNDLE_SIGNING_KEY"]) {
		t.Fatal("the signing key must not be echoed when written to a file")
	}
	if !strings.Contains(stdout.String(), env["SF_BUNDLE_PUBLIC_KEY"]) {
		t.Fatal("the public key should be printed for verification")
	}
	// Never overwrite an existing key: replacing it silently breaks trust in older bundles.
	root = newRoot()
	root.SetOut(&stdout)
	root.SetArgs([]string{"keygen", "--out", out})
	if err := root.Execute(); err == nil {
		t.Fatal("keygen must refuse to overwrite an existing key file")
	}
}
