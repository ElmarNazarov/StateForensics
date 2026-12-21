package auth

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
)

// OIDCSubjectPrefix starts every subject that an OIDC identity provider vouches for. Such
// subjects are namespaced by issuer ("oidc:<issuer-host>:<claim value>"), so they never share
// a namespace with sf_ token subjects such as the bootstrap "admin", and no API token can be
// issued for them by anyone else.
const OIDCSubjectPrefix = "oidc:"

// OIDCConfig configures team-profile OIDC sign-in.
type OIDCConfig struct {
	Issuer   string
	ClientID string
	// SubjectClaim is the claim that names the user ("sub" by default). With "email" the token
	// must also carry email_verified=true.
	SubjectClaim string
	// Namespace overrides the subject namespace (default "oidc:<issuer host>").
	Namespace string
	// MaxTokenLifetime refuses tokens that stay valid for longer than this from now (short-lived
	// session credentials, §17.3). Default 24h.
	MaxTokenLifetime time.Duration
	// Now is the clock (tests); defaults to time.Now.
	Now func() time.Time
}

// OIDCVerifier validates team-profile bearer JWTs (§17.3: OIDC + TLS, short-lived sessions).
// Roles are not taken from token claims: project membership in the metadata store decides.
type OIDCVerifier struct {
	verifier *oidc.IDTokenVerifier
	claim    string
	ns       string
	maxLife  time.Duration
	now      func() time.Time
}

// NewOIDCVerifier discovers the issuer and returns a verifier for ID tokens issued to clientID.
func NewOIDCVerifier(ctx context.Context, issuer, clientID, subjectClaim string) (*OIDCVerifier, error) {
	return NewOIDC(ctx, OIDCConfig{Issuer: issuer, ClientID: clientID, SubjectClaim: subjectClaim})
}

// NewOIDC discovers the issuer (OpenID discovery and JWKS) and returns a verifier.
func NewOIDC(ctx context.Context, c OIDCConfig) (*OIDCVerifier, error) {
	if c.ClientID == "" {
		return nil, fmt.Errorf("oidc: a client id (audience) is required")
	}
	u, err := url.Parse(c.Issuer)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("oidc: invalid issuer %q", c.Issuer)
	}
	prov, err := oidc.NewProvider(ctx, c.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	if c.SubjectClaim == "" {
		c.SubjectClaim = "sub"
	}
	if c.Namespace == "" {
		c.Namespace = OIDCSubjectPrefix + u.Host
	}
	if !strings.HasPrefix(c.Namespace, OIDCSubjectPrefix) {
		c.Namespace = OIDCSubjectPrefix + c.Namespace
	}
	if c.MaxTokenLifetime <= 0 {
		c.MaxTokenLifetime = 24 * time.Hour
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	v := prov.Verifier(&oidc.Config{ClientID: c.ClientID, Now: c.Now})
	return &OIDCVerifier{verifier: v, claim: c.SubjectClaim, ns: c.Namespace, maxLife: c.MaxTokenLifetime, now: c.Now}, nil
}

// Namespace is the prefix of every subject this verifier produces.
func (v *OIDCVerifier) Namespace() string { return v.ns }

// Verify checks signature, issuer, audience and expiry, then maps the configured claim to a
// namespaced user subject. Tokens for unverified e-mail addresses, without the claim, or that
// stay valid for longer than the maximum lifetime are refused.
func (v *OIDCVerifier) Verify(ctx context.Context, raw string) (*Principal, error) {
	tok, err := v.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, ErrUnauthenticated
	}
	if tok.Expiry.IsZero() || tok.Expiry.After(v.now().Add(v.maxLife)) {
		return nil, ErrUnauthenticated
	}
	var claims map[string]any
	if err := tok.Claims(&claims); err != nil {
		return nil, ErrUnauthenticated
	}
	val, _ := claims[v.claim].(string)
	if v.claim == "sub" {
		val = tok.Subject
	}
	if v.claim == "email" && !verifiedEmail(claims["email_verified"]) {
		return nil, ErrUnauthenticated
	}
	if !validClaimValue(val) {
		return nil, ErrUnauthenticated
	}
	return &Principal{Subject: v.ns + ":" + val, Kind: "user", ExpiresAt: tok.Expiry.UTC(), Via: ViaOIDC}, nil
}

func verifiedEmail(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true"
	}
	return false
}

func validClaimValue(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '/' {
			return false
		}
	}
	return true
}
