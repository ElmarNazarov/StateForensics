// Command stateforensics-mcp is the MCP server (stdio). With SF_SERVER/SF_TOKEN it is a thin
// client of a running API; otherwise it serves the local data directory in-process. It never
// approves plans or executes anything outside the lab.
package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/mcpserver"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
)

func main() {
	// stdout carries the protocol: logs go to stderr only.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var c *client.Client
	if srv := os.Getenv("SF_SERVER"); srv != "" {
		c = client.New(srv, os.Getenv("SF_TOKEN"))
	} else {
		// Local mode: same API in-process; the agent gets a non-admin token limited to the
		// scopes an investigation needs (no approvals exist as tools anyway).
		rt, err := sfrt.Open(ctx, sfrt.Options{InlineJobs: true, Local: false})
		if err != nil {
			fail(err)
		}
		defer rt.Close()
		subject := os.Getenv("SF_MCP_SUBJECT")
		if subject == "" {
			subject = "svc:mcp-agent"
		}
		tok, _, err := auth.IssueToken(ctx, rt.Svc.Store, subject, []string{"read", "reconcile", "lab", "export"}, nil, 12*time.Hour)
		if err != nil {
			fail(err)
		}
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
		c = client.InProcess(api.New(rt.Svc).Handler(), tok)
	}
	if err := mcpserver.New(c).Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		fail(err)
	}
}

func fail(err error) {
	os.Stderr.WriteString("stateforensics-mcp: " + err.Error() + "\n")
	os.Exit(1)
}
