package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testIssuer is a local OpenID provider: discovery document and JWKS over httptest, with an
// RSA key the test signs ID tokens with. Nothing leaves the process.
type testIssuer struct {
	srv *httptest.Server
	key *rsa.PrivateKey
	kid string
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ti := &testIssuer{key: key, kid: "test-key-1"}
	mux := http.NewServeMux()
	ti.srv = httptest.NewServer(mux)
	t.Cleanup(ti.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": ti.srv.URL, "jwks_uri": ti.srv.URL + "/jwks", "authorization_endpoint": ti.srv.URL + "/auth",
			"token_endpoint": ti.srv.URL + "/token", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		b64 := base64.RawURLEncoding.EncodeToString
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": ti.kid,
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	return ti
}

// sign builds an RS256 JWT with the given claims (iss defaults to the issuer).
func (ti *testIssuer) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	if _, ok := claims["iss"]; !ok {
		claims["iss"] = ti.srv.URL
	}
	enc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	head := enc(map[string]string{"alg": "RS256", "typ": "JWT", "kid": ti.kid}) + "." + enc(claims)
	sum := sha256.Sum256([]byte(head))
	sig, err := rsa.SignPKCS1v15(rand.Reader, ti.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return head + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (ti *testIssuer) host() string { return strings.TrimPrefix(ti.srv.URL, "http://") }

// SF-FR-39 / SF-FR-01: OIDC sign-in is verified against a real (local) issuer: signature,
// issuer, audience and expiry; subjects are namespaced by issuer; the principal carries the
// token expiry, so anything minted from it is short-lived.
func TestOIDCVerifiesIssuerAudienceExpiryAndNamespacesSubjects(t *testing.T) {
	ti := newTestIssuer(t)
	ctx := context.Background()
	v, err := NewOIDC(ctx, OIDCConfig{Issuer: ti.srv.URL, ClientID: "sf-web"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	exp := now.Add(time.Hour).Unix()
	p, err := v.Verify(ctx, ti.sign(t, map[string]any{"sub": "u-42", "aud": "sf-web", "iat": now.Unix(), "exp": exp}))
	if err != nil {
		t.Fatalf("valid token refused: %v", err)
	}
	if p.Subject != "oidc:"+ti.host()+":u-42" || p.Kind != "user" || p.Admin || p.Via != ViaOIDC {
		t.Fatalf("principal = %+v", p)
	}
	if p.ExpiresAt.Unix() != exp {
		t.Fatalf("principal must carry the token expiry: %v", p.ExpiresAt)
	}
	cases := map[string]map[string]any{
		"expired":           {"sub": "u-42", "aud": "sf-web", "iat": now.Add(-2 * time.Hour).Unix(), "exp": now.Add(-time.Hour).Unix()},
		"wrong audience":    {"sub": "u-42", "aud": "another-client", "iat": now.Unix(), "exp": exp},
		"wrong issuer":      {"sub": "u-42", "aud": "sf-web", "iat": now.Unix(), "exp": exp, "iss": "https://evil.example.test"},
		"too long-lived":    {"sub": "u-42", "aud": "sf-web", "iat": now.Unix(), "exp": now.Add(30 * 24 * time.Hour).Unix()},
		"no subject":        {"aud": "sf-web", "iat": now.Unix(), "exp": exp},
		"subject has slash": {"sub": "a/b", "aud": "sf-web", "iat": now.Unix(), "exp": exp},
	}
	for name, c := range cases {
		if _, err := v.Verify(ctx, ti.sign(t, c)); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("%s: err = %v, want unauthenticated", name, err)
		}
	}
	// A token signed by another key (forged) is refused.
	other := newTestIssuer(t)
	forged := other.sign(t, map[string]any{"sub": "u-42", "aud": "sf-web", "iat": now.Unix(), "exp": exp, "iss": ti.srv.URL})
	if _, err := v.Verify(ctx, forged); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("forged signature accepted: %v", err)
	}
	if _, err := v.Verify(ctx, "sf_not_a_jwt"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("garbage accepted")
	}
}

// SF-FR-39: with the e-mail claim, only verified addresses sign in, and the namespaced subject
// can never collide with an sf_ token subject such as the bootstrap "admin".
func TestOIDCEmailClaimRequiresVerifiedEmail(t *testing.T) {
	ti := newTestIssuer(t)
	ctx := context.Background()
	v, err := NewOIDC(ctx, OIDCConfig{Issuer: ti.srv.URL, ClientID: "sf-web", SubjectClaim: "email"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	base := func(extra map[string]any) map[string]any {
		c := map[string]any{"sub": "u-1", "aud": "sf-web", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "email": "alice@example.test"}
		for k, x := range extra {
			c[k] = x
		}
		return c
	}
	for name, extra := range map[string]map[string]any{"missing": {}, "false": {"email_verified": false}, "string false": {"email_verified": "false"}} {
		if _, err := v.Verify(ctx, ti.sign(t, base(extra))); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("email_verified %s accepted: %v", name, err)
		}
	}
	p, err := v.Verify(ctx, ti.sign(t, base(map[string]any{"email_verified": true})))
	if err != nil {
		t.Fatal(err)
	}
	if p.Subject != "oidc:"+ti.host()+":alice@example.test" {
		t.Fatalf("subject = %q", p.Subject)
	}
	// "admin" as an e-mail-less claim value still lands in the OIDC namespace.
	v2, _ := NewOIDC(ctx, OIDCConfig{Issuer: ti.srv.URL, ClientID: "sf-web", SubjectClaim: "preferred_username"})
	p, err = v2.Verify(ctx, ti.sign(t, base(map[string]any{"preferred_username": "admin"})))
	if err != nil {
		t.Fatal(err)
	}
	if p.Subject == "admin" || !strings.HasPrefix(p.Subject, OIDCSubjectPrefix) {
		t.Fatalf("OIDC subject shares the token namespace: %q", p.Subject)
	}
}
