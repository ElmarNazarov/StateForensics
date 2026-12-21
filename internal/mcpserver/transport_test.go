package mcpserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/mcpserver"
)

func readJSON(t *testing.T, r *mcp.ReadResourceResult) map[string]any {
	t.Helper()
	if len(r.Contents) != 1 {
		t.Fatalf("contents = %d", len(r.Contents))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(r.Contents[0].Text), &out); err != nil {
		t.Fatalf("resource is not JSON: %v\n%s", err, r.Contents[0].Text)
	}
	return out
}

func TestSummaryResourcesAreScopedAndRejectUnsafeIDs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cs := inMemory(t, client.InProcess(e.h, e.owner))
	tpl, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var uris []string
	for _, x := range tpl.ResourceTemplates {
		uris = append(uris, x.URITemplate)
	}
	for _, want := range []string{mcpserver.ProjectSummaryTemplate, mcpserver.CaseSummaryTemplate} {
		if !strings.Contains(strings.Join(uris, " "), want) {
			t.Fatalf("templates %v lack %s", uris, want)
		}
	}
	r, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "stateforensics://projects/" + e.prj + "/summary"})
	if err != nil {
		t.Fatal(err)
	}
	out := readJSON(t, r)
	if out["untrusted_note"] != mcpserver.UntrustedNote {
		t.Fatalf("summary not marked untrusted: %v", out)
	}
	if !strings.Contains(r.Contents[0].Text, e.prj) {
		t.Fatalf("summary lacks project: %s", r.Contents[0].Text)
	}
	// Another principal cannot read the project through the resource (server-side scope).
	other, _, err := auth.IssueToken(ctx, e.st, "mallory", []string{"read"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cs2 := inMemory(t, client.InProcess(e.h, other))
	if _, err := cs2.ReadResource(ctx, &mcp.ReadResourceParams{URI: "stateforensics://projects/" + e.prj + "/summary"}); err == nil {
		t.Fatal("non-member read another project's summary")
	}
	for _, bad := range []string{
		"stateforensics://projects/..%2F..%2Fv1%2Fwhoami/summary",
		"stateforensics://projects/" + e.prj + "/findings/..",
		"stateforensics://projects/%00/summary",
	} {
		if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: bad}); err == nil {
			t.Errorf("unsafe resource URI accepted: %s", bad)
		}
	}
	if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "stateforensics://projects/" + e.prj + "/findings/fnd_missing"}); err == nil {
		t.Fatal("unknown finding returned a case summary")
	}
}

type bearer struct {
	tok string
	rt  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.tok != "" {
		r.Header.Set("Authorization", "Bearer "+b.tok)
	}
	return b.rt.RoundTrip(r)
}

func TestStreamableHTTPRequiresAValidTokenAndActsAsThatPrincipal(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	srv := httptest.NewServer(mcpserver.HTTPHandler(func(tok string) *client.Client { return client.InProcess(e.h, tok) }, mcpserver.HTTPOptions{}))
	// Registered first so it runs last: client sessions (and their SSE streams) close before the server.
	t.Cleanup(srv.Close)

	for _, tok := range []string{"", "sf_not_a_real_token"} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("token %q: status %d, want 401", tok, resp.StatusCode)
		}
	}

	connect := func(tok string) *mcp.ClientSession {
		tr := &mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer{tok, http.DefaultTransport}}}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "http-test"}, nil).Connect(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		return cs
	}
	cs := connect(e.owner)
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != len(mcpserver.ToolNames()) {
		t.Fatalf("tools over HTTP: %v %v", err, tools)
	}
	isErr, _, text := call(t, cs, "list_sources", map[string]any{"project": e.prj})
	if isErr || !strings.HasPrefix(text, mcpserver.UntrustedNote) {
		t.Fatalf("owner list_sources over HTTP: %s", text)
	}
	other, _, err := auth.IssueToken(ctx, e.st, "mallory", []string{"read"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if isErr, out, _ := call(t, connect(other), "list_sources", map[string]any{"project": e.prj}); !isErr || out["error"] != "NOT_FOUND" {
		t.Fatalf("other principal reached the project over HTTP: %v", out)
	}
}

// SF-NFR-15 / SF-T-01: revoking an agent's token takes effect on the MCP Streamable HTTP
// transport at once: an open session's next call fails and a new session is refused.
func TestStreamableHTTPRefusesARevokedToken(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	srv := httptest.NewServer(mcpserver.HTTPHandler(func(tok string) *client.Client { return client.InProcess(e.h, tok) }, mcpserver.HTTPOptions{}))
	t.Cleanup(srv.Close)
	tok, rec, err := auth.IssueToken(ctx, e.st, "alice", []string{"read"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tr := &mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer{tok, http.DefaultTransport}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "revoke-test"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	if isErr, _, text := call(t, cs, "list_sources", map[string]any{"project": e.prj}); isErr {
		t.Fatalf("before revocation: %s", text)
	}
	if _, err := auth.Revoke(ctx, e.st, rec.ID, "alice", time.Now()); err != nil {
		t.Fatal(err)
	}
	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_sources", Arguments: map[string]any{"project": e.prj}})
	if err == nil && !r.IsError {
		t.Fatal("open MCP session still acts with a revoked token")
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("new session with a revoked token: %d", resp.StatusCode)
	}
}
