package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cliAPIEnv points run() at a fresh data directory with no optional integrations.
func cliAPIEnv(t *testing.T) string {
	t.Helper()
	dd := t.TempDir()
	for k, v := range map[string]string{"SF_DATA_DIR": dd, "SF_DATABASE_URL": "", "SF_LISTEN": "127.0.0.1:0", "SF_TLS_CERT": "", "SF_TLS_KEY": "",
		"SF_TLS_TERMINATED_UPSTREAM": "", "SF_LISTEN_PUBLISHED_LOOPBACK_ONLY": "", "SF_METRICS_STATE": "0", "SF_OTEL_EXPORTER": "", "SF_BOOTSTRAP_ADMIN": "",
		"SF_OIDC_ISSUER": "", "SF_OIDC_CLIENT_ID": "", "SF_METRICS_TOKEN": "", "SF_METRICS_TOKEN_FILE": "", "SF_EMBEDDED_WORKER": "0", "SF_LAB_PROFILES": "", "SF_WORKER_POOLS": ""} {
		t.Setenv(k, v)
	}
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	return dd
}

// SF-NFR-13: a plaintext non-loopback listener is refused before any worker starts or a
// bootstrap admin token is written.
func TestCLIAPIRunRefusesPlaintextBeforeBootstrap(t *testing.T) {
	dd := cliAPIEnv(t)
	t.Setenv("SF_LISTEN", "0.0.0.0:8080")
	t.Setenv("SF_BOOTSTRAP_ADMIN", "ops-admin")
	err := run()
	if err == nil || !strings.Contains(err.Error(), "SF_TLS_TERMINATED_UPSTREAM") {
		t.Fatalf("run: %v, want the plaintext refusal", err)
	}
	if _, err := os.Stat(filepath.Join(dd, "bootstrap-admin.token")); !os.IsNotExist(err) {
		t.Fatalf("bootstrap token written before the listener check: %v", err)
	}
	t.Setenv("SF_LISTEN", "no-port")
	if err := run(); err == nil || !strings.Contains(err.Error(), "SF_LISTEN") {
		t.Fatalf("run with a malformed SF_LISTEN: %v", err)
	}
}

// The bootstrap admin token is issued on first start; an OIDC issuer without a client id
// (audience) is refused at startup instead of accepting tokens for any audience.
func TestCLIAPIRunBootstrapsThenRefusesOIDCWithoutAudience(t *testing.T) {
	dd := cliAPIEnv(t)
	t.Setenv("SF_BOOTSTRAP_ADMIN", "ops-admin")
	t.Setenv("SF_OIDC_ISSUER", "https://idp.test")
	err := run()
	if err == nil || !strings.Contains(err.Error(), "client id") {
		t.Fatalf("run: %v, want the OIDC audience refusal", err)
	}
	b, err := os.ReadFile(filepath.Join(dd, "bootstrap-admin.token"))
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		t.Fatalf("bootstrap admin token not written: %v", err)
	}
	// A broken metrics token file is refused too.
	t.Setenv("SF_OIDC_ISSUER", "")
	t.Setenv("SF_METRICS_TOKEN_FILE", filepath.Join(dd, "missing-token"))
	if err := run(); err == nil {
		t.Fatal("run accepted an unreadable SF_METRICS_TOKEN_FILE")
	}
}
