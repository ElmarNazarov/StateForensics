package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeVault serves the KV v2 read API (GET /v1/<mount>/data/<path>) for synthetic secrets.
type fakeVault struct {
	mu      sync.Mutex
	token   string
	secrets map[string]map[string]any // full path under the mount -> data
	seen    []string                  // paths requested
	ns      []string                  // X-Vault-Namespace headers seen
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ns = append(f.ns, r.Header.Get("X-Vault-Namespace"))
	if r.Method != http.MethodGet {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Vault-Token") != f.token {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1/")
	f.seen = append(f.seen, path)
	d, ok := f.secrets[path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":[]}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": d, "metadata": map[string]any{"version": 3}}})
}

func newFakeVault(t *testing.T) (*fakeVault, *VaultKV, string) {
	t.Helper()
	fv := &fakeVault{token: "hvs.synthetic-test-token-1", secrets: map[string]map[string]any{
		"secret/data/stateforensics/prj_a/erp":      {"value": "dsn-for-a", "user": "reader-a"},
		"secret/data/stateforensics/prj_a/onec/api": {"value": "token-for-a"},
		"secret/data/stateforensics/prj_b/erp":      {"value": "dsn-for-b"},
		"secret/data/stateforensics/prj_a/numeric":  {"value": 42},
	}}
	srv := httptest.NewServer(fv)
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "vault-token")
	if err := os.WriteFile(tokenFile, []byte(fv.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := NewVaultKV(VaultConfig{Addr: srv.URL, TokenFile: tokenFile, Namespace: "team-a"})
	if err != nil {
		t.Fatal(err)
	}
	return fv, v, tokenFile
}

// SF-NFR-13: vault:// secret references resolve through the Vault KV v2 HTTP API with a token
// read from a file, under the project's own prefix, so one project never reads another's.
func TestVaultSecretsResolveUnderProjectPrefix(t *testing.T) {
	fv, v, _ := newFakeVault(t)
	a := EnvSecrets{Project: "prj_a", Scoped: true, Vault: v}
	b := EnvSecrets{Project: "prj_b", Scoped: true, Vault: v}
	for ref, want := range map[string]string{"vault://erp": "dsn-for-a", "vault://erp#user": "reader-a", "vault://onec/api": "token-for-a"} {
		got, err := a.Resolve(ref)
		if err != nil || got != want {
			t.Fatalf("%s = %q, %v; want %q", ref, got, err, want)
		}
	}
	if got, err := b.Resolve("vault://erp"); err != nil || got != "dsn-for-b" {
		t.Fatalf("project b: %q %v", got, err)
	}
	// Project b has no onec/api secret, and cannot name project a's.
	if _, err := b.Resolve("vault://onec/api"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing secret: %v", err)
	}
	for _, ref := range []string{"vault://../prj_a/erp", "vault:///secret/data/stateforensics/prj_a/erp", "vault://erp/../../prj_a/erp", "vault://", "vault://erp#", "vault://e rp", "vault://erp?x=1"} {
		if p := SecretRefProblemFor("prj_b", ref); p == "" {
			t.Errorf("%s accepted as a vault reference", ref)
		}
		if _, err := b.Resolve(ref); err == nil {
			t.Errorf("%s resolved", ref)
		}
	}
	for _, p := range fv.seen {
		if strings.Contains(p, "..") || !strings.HasPrefix(p, "secret/data/stateforensics/prj_") {
			t.Fatalf("request outside the project prefix: %s", p)
		}
	}
	for _, ns := range fv.ns {
		if ns != "team-a" {
			t.Fatalf("namespace header = %q", ns)
		}
	}
	if _, err := a.Resolve("vault://numeric"); err == nil || !strings.Contains(err.Error(), "not a string") {
		t.Fatalf("non-string value: %v", err)
	}
	if _, err := a.Resolve("vault://erp#password"); err == nil || !strings.Contains(err.Error(), `"password"`) {
		t.Fatalf("missing field: %v", err)
	}
}

// SF-NFR-13: the token file is re-read on every resolution (rotation by a Vault agent needs no
// restart), and neither the token nor a secret value appears in an error.
func TestVaultTokenFileRotationAndErrorsCarryNoSecrets(t *testing.T) {
	fv, v, tokenFile := newFakeVault(t)
	a := EnvSecrets{Project: "prj_a", Scoped: true, Vault: v}
	if _, err := a.Resolve("vault://erp"); err != nil {
		t.Fatal(err)
	}
	fv.mu.Lock()
	fv.token = "hvs.synthetic-test-token-2"
	fv.mu.Unlock()
	_, err := a.Resolve("vault://erp")
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("stale token: %v", err)
	}
	if strings.Contains(err.Error(), "hvs.") || strings.Contains(err.Error(), "dsn-for") {
		t.Fatalf("error leaks a credential: %v", err)
	}
	if err := os.WriteFile(tokenFile, []byte("hvs.synthetic-test-token-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := a.Resolve("vault://erp"); err != nil || got != "dsn-for-a" {
		t.Fatalf("rotated token not picked up: %q %v", got, err)
	}
	_ = os.WriteFile(tokenFile, []byte("  \n"), 0o600)
	if _, err := a.Resolve("vault://erp"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty token file: %v", err)
	}
}

func TestVaultConfigurationIsValidated(t *testing.T) {
	if _, err := (EnvSecrets{Project: "prj_a", Scoped: true}).Resolve("vault://erp"); err == nil || !strings.Contains(err.Error(), "SF_VAULT_ADDR") {
		t.Fatalf("unconfigured vault: %v", err)
	}
	tf := filepath.Join(t.TempDir(), "t")
	_ = os.WriteFile(tf, []byte("x"), 0o600)
	for name, c := range map[string]VaultConfig{
		"plaintext remote": {Addr: "http://vault.example.test:8200", TokenFile: tf},
		"no token file":    {Addr: "https://vault.example.test:8200"},
		"bad mount":        {Addr: "https://vault.example.test", TokenFile: tf, Mount: "../sys"},
		"bad prefix":       {Addr: "https://vault.example.test", TokenFile: tf, Prefix: "a/../b"},
		"path in addr":     {Addr: "https://vault.example.test/v1/secret", TokenFile: tf},
		"credentials":      {Addr: "https://u:p@vault.example.test", TokenFile: tf},
	} {
		if _, err := NewVaultKV(c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := NewVaultKV(VaultConfig{Addr: "http://vault.example.test:8200", TokenFile: tf, AllowPlaintext: true}); err != nil {
		t.Fatalf("explicit plaintext opt-in: %v", err)
	}
	if _, err := NewVaultKV(VaultConfig{Addr: "http://127.0.0.1:8200", TokenFile: tf}); err != nil {
		t.Fatalf("loopback plaintext: %v", err)
	}
	// An unscoped resolver never reads Vault: there is no project prefix to read under.
	_, v, _ := newFakeVault(t)
	if _, err := (EnvSecrets{Vault: v}).Resolve("vault://erp"); err == nil {
		t.Fatal("vault resolution without a project")
	}
	_ = context.Background()
}
