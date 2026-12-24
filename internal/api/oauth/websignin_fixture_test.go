package oauth_test

import (
	"context"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

// webSignInContext is ctx as the JWT middleware leaves it for a person signed
// in to the web app whose credential is cred.
func webSignInContext(ctx context.Context, cred credstore.Credential) context.Context {
	ctx = jwtmw.WithClaimsForTest(ctx, &jwt.AtlasClaims{WebSignIn: true})
	return authctx.WithCredential(ctx, cred)
}
