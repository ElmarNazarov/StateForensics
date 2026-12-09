package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/client"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// the in-process MCP server opens the local data directory only for the length
// of each request, so the CLI (for example an approval) can use the same directory between
// MCP calls. A request that finds the directory held waits briefly, then fails clearly.
func TestLocalMCPCoexistsWithCLI(t *testing.T) {
	t.Setenv("SF_DATABASE_URL", "")
	dir := t.TempDir()
	h := newLocalHandler(sfrt.Options{DataDir: dir, InlineJobs: true}, 200*time.Millisecond)
	ctx := context.Background()
	tok, err := h.issueToken(ctx, "svc:mcp-agent", []string{"read", "reconcile", "lab", "export"})
	if err != nil {
		t.Fatal(err)
	}
	c := client.InProcess(h, tok)
	var out any
	if err := c.Do(ctx, "GET", "/v1/projects", nil, &out, nil); err != nil {
		t.Fatalf("MCP request: %v", err)
	}
	// Between MCP calls the CLI can open the data directory.
	cli, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		t.Fatalf("CLI must open the data directory while the MCP server is idle: %v", err)
	}
	// While the CLI holds it, an MCP call fails with a clear message instead of hanging.
	err = c.Do(ctx, "GET", "/v1/projects", nil, &out, nil)
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("MCP call during CLI use: %v", err)
	}
	_ = cli.Close()
	if err := c.Do(ctx, "GET", "/v1/projects", nil, &out, nil); err != nil {
		t.Fatalf("MCP request after CLI finished: %v", err)
	}
}
