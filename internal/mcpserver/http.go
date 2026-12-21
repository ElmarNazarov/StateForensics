package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	sfauth "github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/service"
)

// ProtectedResourceMetadataPath is the well-known path of the OAuth 2.0 Protected Resource
// Metadata document (RFC 9728 §3). For a resource with a path component the path is
// appended to it (§3.1): https://host/mcp has its metadata at
// https://host/.well-known/oauth-protected-resource/mcp.
const ProtectedResourceMetadataPath = "/.well-known/oauth-protected-resource"

// ResourceScopes are the StateForensics scopes a token for this resource can carry; they are
// advertised in the metadata so a client knows which scopes to request.
var ResourceScopes = []string{"read", "write", "ingest", "reconcile", "lab", "export"}

// HTTPOptions configures the OAuth discovery data of the Streamable HTTP endpoint.
type HTTPOptions struct {
	// ResourceURL is the public URL of the MCP endpoint, its resource identifier (RFC 9728
	// §1.2), e.g. https://mcp.example.test/mcp. Empty: derived from each request's scheme,
	// Host header and path (set it when the server runs behind a proxy).
	ResourceURL string
	// AuthorizationServers are the issuer identifiers of the OAuth/OpenID authorization
	// servers whose tokens the API accepts (SF_OIDC_ISSUER). StateForensics API tokens
	// (sf_...) are accepted as well; they are issued by the API itself, not by these.
	AuthorizationServers []string
	// Server holds the MCP server options of every session (resources/list page size).
	Server Options
}

// HTTPHandler serves MCP over Streamable HTTP (§17.2). Every request must carry a
// StateForensics bearer token: it is verified against the API (/v1/whoami) on each request,
// each session is bound to the token that opened it (the SDK rejects another token on the
// same session id), and the session's tools and resources call the API with that token, so
// project scopes are the caller's own and never widened. newClient returns an API client for
// a caller token (remote API or the in-process handler).
//
// The handler is an OAuth 2.0 protected resource: it serves its Protected Resource Metadata
// (RFC 9728) at ProtectedResourceMetadataPath without authentication, and every 401 carries
// a WWW-Authenticate: Bearer challenge whose resource_metadata parameter names that document
// (RFC 9728 §5.1), as the MCP authorization specification requires.
func HTTPHandler(newClient func(token string) *client.Client, opts HTTPOptions) http.Handler {
	verify := func(ctx context.Context, tok string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		var p sfauth.Principal
		if err := newClient(tok).Get(ctx, "/v1/whoami", &p); err != nil {
			if e := service.AsError(err); e.Status == http.StatusUnauthorized || e.Code == "UNAUTHENTICATED" {
				return nil, fmt.Errorf("%w: %s", mcpauth.ErrInvalidToken, e.Message)
			}
			return nil, err
		}
		if p.Subject == "" {
			return nil, mcpauth.ErrInvalidToken
		}
		// UserID binds the session to this exact token, not just the subject.
		return &mcpauth.TokenInfo{UserID: sfauth.HashToken(tok), Scopes: p.Scopes}, nil
	}
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		tok := bearerToken(r)
		if tok == "" {
			return nil
		}
		return NewWithOptions(newClient(tok), opts.Server)
	}, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ProtectedResourceMetadataPath || strings.HasPrefix(r.URL.Path, ProtectedResourceMetadataPath+"/") {
			resource := opts.resource(r, strings.TrimPrefix(r.URL.Path, ProtectedResourceMetadataPath))
			mcpauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
				Resource:               resource,
				AuthorizationServers:   opts.AuthorizationServers,
				ScopesSupported:        ResourceScopes,
				BearerMethodsSupported: []string{"header"},
				ResourceName:           "StateForensics MCP",
			}).ServeHTTP(w, r)
			return
		}
		// The API re-authenticates every call, so expiry is enforced there; whoami carries none.
		mcpauth.RequireBearerToken(verify, &mcpauth.RequireBearerTokenOptions{
			AllowMissingExpiration: true,
			ResourceMetadataURL:    MetadataURL(opts.resource(r, r.URL.Path)),
		})(mcpHandler).ServeHTTP(w, r)
	})
}

// resource returns the resource identifier: the configured ResourceURL, or the request's
// origin plus path.
func (o HTTPOptions) resource(r *http.Request, path string) string {
	if o.ResourceURL != "" {
		return o.ResourceURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if path == "/" {
		path = ""
	}
	return (&url.URL{Scheme: scheme, Host: r.Host, Path: path}).String()
}

// MetadataURL returns where the Protected Resource Metadata of resource is published: the
// well-known path inserted between the host and the resource's path (RFC 9728 §3.1).
func MetadataURL(resource string) string {
	u, err := url.Parse(resource)
	if err != nil || u.Host == "" {
		return ""
	}
	path := strings.TrimSuffix(u.Path, "/")
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: ProtectedResourceMetadataPath + path}).String()
}

func bearerToken(r *http.Request) string {
	f := strings.Fields(r.Header.Get("Authorization"))
	if len(f) == 2 && strings.EqualFold(f[0], "bearer") {
		return f[1]
	}
	return ""
}
