package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	sfauth "github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/service"
)

// HTTPHandler serves MCP over Streamable HTTP (§17.2). Every request must carry a
// StateForensics bearer token: it is verified against the API (/v1/whoami) on each request,
// each session is bound to the token that opened it (the SDK rejects another token on the
// same session id), and the session's tools and resources call the API with that token, so
// project scopes are the caller's own and never widened. newClient returns an API client for
// a caller token (remote API or the in-process handler).
func HTTPHandler(newClient func(token string) *client.Client) http.Handler {
	return HTTPHandlerWithOptions(newClient, Options{})
}

// HTTPHandlerWithOptions is HTTPHandler with server options (resources/list page size).
func HTTPHandlerWithOptions(newClient func(token string) *client.Client, o Options) http.Handler {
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
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		tok := bearerToken(r)
		if tok == "" {
			return nil
		}
		return NewWithOptions(newClient(tok), o)
	}, nil)
	// The API re-authenticates every call, so expiry is enforced there; whoami carries none.
	return mcpauth.RequireBearerToken(verify, &mcpauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(h)
}

func bearerToken(r *http.Request) string {
	f := strings.Fields(r.Header.Get("Authorization"))
	if len(f) == 2 && strings.EqualFold(f[0], "bearer") {
		return f[1]
	}
	return ""
}
