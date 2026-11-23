package auth

import (
	"context"
	"fmt"

	"github.com/coreos/go-oidc/v3/oidc"
)

// GoOIDC verifies ID tokens against an issuer's discovery document and JWKS (team profile).
type GoOIDC struct {
	verifier *oidc.IDTokenVerifier
}

// NewOIDC configures verification for issuer/clientID. Network access is limited to the
// configured issuer (discovery + JWKS) and happens only when OIDC is enabled.
func NewOIDC(ctx context.Context, issuer, clientID string) (*GoOIDC, error) {
	if issuer == "" || clientID == "" {
		return nil, fmt.Errorf("oidc issuer and client id are required")
	}
	p, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, err
	}
	return &GoOIDC{verifier: p.Verifier(&oidc.Config{ClientID: clientID})}, nil
}

func (g *GoOIDC) Verify(ctx context.Context, raw string) (string, string, error) {
	tok, err := g.verifier.Verify(ctx, raw)
	if err != nil {
		return "", "", err
	}
	var claims struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	_ = tok.Claims(&claims)
	name := claims.Name
	if name == "" {
		name = claims.Email
	}
	return tok.Subject, name, nil
}
