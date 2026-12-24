package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func cliMCPEnv(t *testing.T) string {
	t.Helper()
	dd := t.TempDir()
	for k, v := range map[string]string{"SF_DATA_DIR": dd, "SF_DATABASE_URL": "", "SF_SERVER": "", "SF_TOKEN": "", "SF_MCP_HTTP": "", "SF_MCP_TLS_CERT": "", "SF_MCP_TLS_KEY": "",
		"SF_MCP_PUBLIC_URL": "", "SF_MCP_PAGE_SIZE": "", "SF_MCP_SUBJECT": "", "SF_OIDC_ISSUER": "", "SF_LAB_PROFILES": "", "SF_WORKER_POOLS": ""} {
		t.Setenv(k, v)
	}
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	return dd
}

func cliCancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// Startup configuration of the MCP server: the page size must be positive, HTTP beyond
// loopback needs TLS, and every mode (local or remote, stdio or HTTP) stops with its context.
func TestCLIMCPRunModes(t *testing.T) {
	cliMCPEnv(t)
	t.Setenv("SF_MCP_PAGE_SIZE", "0")
	if err := run(cliCancelled(), nil); err == nil || !strings.Contains(err.Error(), "SF_MCP_PAGE_SIZE") {
		t.Fatalf("page size 0: %v", err)
	}
	t.Setenv("SF_MCP_PAGE_SIZE", "50")
	if err := run(cliCancelled(), []string{"-http", "0.0.0.0:0"}); err == nil || !strings.Contains(err.Error(), "requires -tls-cert") {
		t.Fatalf("non-loopback HTTP without TLS: %v", err)
	}
	t.Setenv("SF_OIDC_ISSUER", "https://idp.test")
	if err := run(cliCancelled(), []string{"-http", "127.0.0.1:0", "-public-url", "https://mcp.test/mcp"}); err != nil {
		t.Fatalf("local HTTP: %v", err)
	}
	t.Setenv("SF_SERVER", "http://127.0.0.1:1")
	if err := run(cliCancelled(), []string{"-http", "127.0.0.1:0"}); err != nil {
		t.Fatalf("remote HTTP: %v", err)
	}
	t.Setenv("SF_TOKEN", "synthetic")
	if err := run(cliCancelled(), nil); err != nil {
		t.Fatalf("remote stdio: %v", err)
	}
	t.Setenv("SF_SERVER", "")
	t.Setenv("SF_DATABASE_URL", "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err := run(cliCancelled(), []string{"-http", "127.0.0.1:0"}); err == nil {
		t.Fatal("started without its database")
	}
}

// Local stdio mode issues the agent its own non-admin token (investigation scopes only) for
// SF_MCP_SUBJECT, and releases the data directory when it stops.
func TestCLIMCPLocalStdioIssuesAgentToken(t *testing.T) {
	dd := cliMCPEnv(t)
	t.Setenv("SF_MCP_SUBJECT", "svc:test-agent")
	if err := run(cliCancelled(), nil); err != nil {
		t.Fatalf("local stdio: %v", err)
	}
	rt, err := sfrt.Open(context.Background(), sfrt.Options{DataDir: dd})
	if err != nil {
		t.Fatalf("data directory still held: %v", err)
	}
	defer rt.Close()
	var toks []domain.APIToken
	if _, err := rt.Svc.Store.List(context.Background(), storage.KToken, storage.GlobalProject, storage.ListQuery{Limit: 100}, &toks); err != nil {
		t.Fatal(err)
	}
	if len(toks) != 1 || toks[0].Subject != "svc:test-agent" {
		t.Fatalf("tokens = %+v", toks)
	}
	for _, s := range toks[0].Scopes {
		if s == "admin" {
			t.Fatalf("agent token has admin scope: %v", toks[0].Scopes)
		}
	}
}
