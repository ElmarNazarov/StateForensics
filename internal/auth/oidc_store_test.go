package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The OIDC verifier refuses to start without an audience, with an issuer that is not a URL,
// or when discovery at the issuer fails (SF-NFR-13).
func TestStoreOIDCConfigurationRefusals(t *testing.T) {
	ctx := context.Background()
	if _, err := NewOIDC(ctx, OIDCConfig{Issuer: "https://idp.example"}); err == nil || !strings.Contains(err.Error(), "client id") {
		t.Fatalf("missing client id: %v", err)
	}
	if _, err := NewOIDC(ctx, OIDCConfig{Issuer: "not a url", ClientID: "sf"}); err == nil || !strings.Contains(err.Error(), "invalid issuer") {
		t.Fatalf("invalid issuer: %v", err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := NewOIDCVerifier(ctx, srv.URL, "sf", ""); err == nil || !strings.Contains(err.Error(), "discovery") {
		t.Fatalf("failed discovery: %v", err)
	}
}
