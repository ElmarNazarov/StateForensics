// Command stateforensics-mcp is the MCP server. By default it speaks stdio; with -http (or
// SF_MCP_HTTP) it serves Streamable HTTP, where every caller authenticates with its own
// StateForensics bearer token and acts with that token's project scopes. With
// SF_SERVER/SF_TOKEN it is a thin client of a running API; otherwise it serves the local
// data directory in-process, opening the embedded store only per request so the CLI can use
// the same directory between calls. It never approves plans or executes anything outside the lab.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/mcpserver"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fail(err)
	}
}

// run parses the flags and serves MCP until ctx ends.
func run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("stateforensics-mcp", flag.ExitOnError)
	httpAddr := fs.String("http", os.Getenv("SF_MCP_HTTP"), "serve Streamable HTTP on this address (loopback unless -tls-cert/-tls-key are set); default stdio")
	certFile := fs.String("tls-cert", os.Getenv("SF_MCP_TLS_CERT"), "TLS certificate for -http")
	keyFile := fs.String("tls-key", os.Getenv("SF_MCP_TLS_KEY"), "TLS key for -http")
	publicURL := fs.String("public-url", os.Getenv("SF_MCP_PUBLIC_URL"), "public URL of the -http endpoint, its OAuth resource identifier (RFC 9728); default: derived from each request")
	_ = fs.Parse(args)
	// SF_MCP_PAGE_SIZE: resources per resources/list page (default 100, capped at 1000).
	var mopts mcpserver.Options
	if v := os.Getenv("SF_MCP_PAGE_SIZE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return errors.New("SF_MCP_PAGE_SIZE must be a positive integer")
		}
		mopts.PageSize = n
	}
	// stdout carries the stdio protocol: logs go to stderr only.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))

	// newClient returns an API client acting with the given token.
	var newClient func(tok string) *client.Client
	if srv := os.Getenv("SF_SERVER"); srv != "" {
		newClient = func(tok string) *client.Client { return client.New(srv, tok) }
	} else {
		opts := sfrt.Options{InlineJobs: true, Local: false}
		var h http.Handler
		var issue func(subject string, scopes []string) (string, error)
		if os.Getenv("SF_DATABASE_URL") == "" {
			// Embedded file store: open it per request so the CLI can share the directory.
			lh := newLocalHandler(opts, 30*time.Second)
			h = lh
			issue = func(subject string, scopes []string) (string, error) { return lh.issueToken(ctx, subject, scopes) }
		} else {
			rt, err := sfrt.Open(ctx, opts)
			if err != nil {
				return err
			}
			defer rt.Close()
			h = api.New(rt.Svc).Handler()
			issue = func(subject string, scopes []string) (string, error) {
				tok, _, err := auth.IssueToken(ctx, rt.Svc.Store, subject, scopes, nil, 12*time.Hour)
				return tok, err
			}
		}
		newClient = func(tok string) *client.Client { return client.InProcess(h, tok) }
		if *httpAddr == "" {
			// Local stdio mode: the agent gets a non-admin token limited to the scopes an
			// investigation needs (no approvals exist as tools anyway).
			subject := os.Getenv("SF_MCP_SUBJECT")
			if subject == "" {
				subject = "svc:mcp-agent"
			}
			tok, err := issue(subject, []string{"read", "reconcile", "lab", "export"})
			if err != nil {
				return err
			}
			slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := mcpserver.NewWithOptions(newClient(tok), mopts).Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
				return err
			}
			return nil
		}
	}
	if *httpAddr == "" {
		if err := mcpserver.NewWithOptions(newClient(os.Getenv("SF_TOKEN")), mopts).Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
			return err
		}
		return nil
	}
	hopts := httpOptions(*publicURL, os.Getenv("SF_OIDC_ISSUER"))
	hopts.Server = mopts
	return serveHTTP(ctx, *httpAddr, *certFile, *keyFile, mcpserver.HTTPHandler(newClient, hopts))
}

// serveHTTP refuses to expose the endpoint beyond loopback without TLS.
func serveHTTP(ctx context.Context, addr, cert, key string, h http.Handler) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	tls := cert != "" && key != ""
	if ip := net.ParseIP(host); !tls && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("-http on a non-loopback address requires -tls-cert and -tls-key")
	}
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if tls {
		err = srv.ListenAndServeTLS(cert, key)
	} else {
		err = srv.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// httpOptions is the OAuth discovery configuration of the HTTP endpoint: its public URL and
// the OpenID issuer the API accepts tokens from (the same SF_OIDC_ISSUER as the API).
func httpOptions(publicURL, issuer string) mcpserver.HTTPOptions {
	o := mcpserver.HTTPOptions{ResourceURL: publicURL}
	if issuer != "" {
		o.AuthorizationServers = []string{issuer}
	}
	return o
}

func fail(err error) {
	os.Stderr.WriteString("stateforensics-mcp: " + err.Error() + "\n")
	os.Exit(1)
}
