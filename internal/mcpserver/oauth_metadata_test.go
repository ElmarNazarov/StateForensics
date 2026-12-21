package mcpserver_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/mcpserver"
)

func initialize(t *testing.T, url, tok string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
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
	return resp
}

func getMetadata(t *testing.T, url string) oauthex.ProtectedResourceMetadata {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("metadata %s: %d %s", url, resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var md oauthex.ProtectedResourceMetadata
	if err := json.NewDecoder(resp.Body).Decode(&md); err != nil {
		t.Fatal(err)
	}
	return md
}

// resourceMetadataParam extracts resource_metadata from a WWW-Authenticate Bearer challenge.
func resourceMetadataParam(t *testing.T, h http.Header) string {
	t.Helper()
	ch := h.Get("WWW-Authenticate")
	if !strings.HasPrefix(ch, "Bearer ") {
		t.Fatalf("no Bearer challenge: %q", ch)
	}
	for _, p := range strings.Split(strings.TrimPrefix(ch, "Bearer "), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && k == "resource_metadata" {
			return strings.Trim(v, `"`)
		}
	}
	t.Fatalf("challenge lacks resource_metadata: %q", ch)
	return ""
}

// SF-FR-34 / §17.2: the Streamable HTTP endpoint is an OAuth 2.0 protected resource. A 401
// (missing or invalid token) carries a Bearer challenge whose resource_metadata names the
// Protected Resource Metadata document (RFC 9728 §5.1); the document is public, names the
// endpoint as its resource and lists the authorization server and scopes.
func TestStreamableHTTPServesProtectedResourceMetadata(t *testing.T) {
	e := newEnv(t)
	newClient := func(tok string) *client.Client { return client.InProcess(e.h, tok) }

	t.Run("configured public URL and issuer", func(t *testing.T) {
		opts := mcpserver.HTTPOptions{ResourceURL: "https://mcp.example.test/mcp", AuthorizationServers: []string{"https://idp.example.test"}}
		srv := httptest.NewServer(mcpserver.HTTPHandler(newClient, opts))
		t.Cleanup(srv.Close)
		for _, tok := range []string{"", "sf_not_a_real_token"} {
			resp := initialize(t, srv.URL+"/mcp", tok)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("token %q: %d", tok, resp.StatusCode)
			}
			if got := resourceMetadataParam(t, resp.Header); got != "https://mcp.example.test/.well-known/oauth-protected-resource/mcp" {
				t.Fatalf("token %q: resource_metadata = %q", tok, got)
			}
		}
		md := getMetadata(t, srv.URL+mcpserver.ProtectedResourceMetadataPath+"/mcp")
		if md.Resource != opts.ResourceURL || len(md.AuthorizationServers) != 1 || md.AuthorizationServers[0] != "https://idp.example.test" {
			t.Fatalf("metadata: %+v", md)
		}
		if strings.Join(md.ScopesSupported, " ") != strings.Join(mcpserver.ResourceScopes, " ") || len(md.BearerMethodsSupported) != 1 || md.BearerMethodsSupported[0] != "header" {
			t.Fatalf("metadata scopes/methods: %+v", md)
		}
		// The metadata is public discovery data: no token needed, CORS allowed, GET only.
		req, _ := http.NewRequest(http.MethodPost, srv.URL+mcpserver.ProtectedResourceMetadataPath, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("POST metadata: %d", resp.StatusCode)
		}
	})

	t.Run("derived from the request", func(t *testing.T) {
		srv := httptest.NewServer(mcpserver.HTTPHandler(newClient, mcpserver.HTTPOptions{}))
		t.Cleanup(srv.Close)
		resp := initialize(t, srv.URL+"/mcp", "")
		mdURL := resourceMetadataParam(t, resp.Header)
		if mdURL != srv.URL+mcpserver.ProtectedResourceMetadataPath+"/mcp" {
			t.Fatalf("resource_metadata = %q", mdURL)
		}
		if md := getMetadata(t, mdURL); md.Resource != srv.URL+"/mcp" || len(md.AuthorizationServers) != 0 {
			t.Fatalf("derived metadata: %+v", md)
		}
		// An endpoint at the root has its metadata at the bare well-known path.
		resp = initialize(t, srv.URL, "")
		if got := resourceMetadataParam(t, resp.Header); got != srv.URL+mcpserver.ProtectedResourceMetadataPath {
			t.Fatalf("root resource_metadata = %q", got)
		}
		if md := getMetadata(t, srv.URL+mcpserver.ProtectedResourceMetadataPath); md.Resource != srv.URL {
			t.Fatalf("root metadata: %+v", md)
		}
		// A valid token passes the bearer check.
		if resp := initialize(t, srv.URL, e.owner); resp.StatusCode == http.StatusUnauthorized {
			t.Fatalf("authenticated initialize: %d", resp.StatusCode)
		}
	})
}

func TestMetadataURLInsertsTheWellKnownPath(t *testing.T) {
	for in, want := range map[string]string{
		"https://mcp.example.test":          "https://mcp.example.test/.well-known/oauth-protected-resource",
		"https://mcp.example.test/":         "https://mcp.example.test/.well-known/oauth-protected-resource",
		"https://mcp.example.test/v1/mcp":   "https://mcp.example.test/.well-known/oauth-protected-resource/v1/mcp",
		"https://mcp.example.test:8443/mcp": "https://mcp.example.test:8443/.well-known/oauth-protected-resource/mcp",
		"not a url":                         "",
	} {
		if got := mcpserver.MetadataURL(in); got != want {
			t.Errorf("MetadataURL(%q) = %q, want %q", in, got, want)
		}
	}
}
