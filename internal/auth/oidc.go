package auth

import (
	"context"
	"fmt"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
)

// OIDCVerifier validates team-profile bearer JWTs (§17.3: OIDC + TLS, short-lived sessions).
// Roles are not taken from token claims: project membership in the metadata store decides.
type OIDCVerifier struct {
	verifier *oidc.IDTokenVerifier
	claim    string
}

func NewOIDCVerifier(ctx context.Context, issuer, clientID, subjectClaim string) (*OIDCVerifier, error) {
	prov, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	if subjectClaim == "" {
		subjectClaim = "email"
	}
	return &OIDCVerifier{verifier: prov.Verifier(&oidc.Config{ClientID: clientID}), claim: subjectClaim}, nil
}

func (v *OIDCVerifier) Verify(ctx context.Context, raw string) (*Principal, error) {
	tok, err := v.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, ErrUnauthenticated
	}
	var claims map[string]any
	if err := tok.Claims(&claims); err != nil {
		return nil, ErrUnauthenticated
	}
	sub, _ := claims[v.claim].(string)
	if sub == "" {
		sub = tok.Subject
	}
	if strings.HasPrefix(sub, "svc:") {
		return nil, ErrUnauthenticated // service identities only via issued API tokens
	}
	return &Principal{Subject: sub, Kind: "user"}, nil
}
