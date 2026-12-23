package api

import (
	"context"
	"errors"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
)

// authenticateBearer resolves an API-key bearer for the gRPC interceptor and
// for httpAuthMiddlewareWithExemptions, which only tests mount: the HTTP
// server takes JWTs (ADR 0003). The in-memory credstore answers first; a token it
// does not know falls back to the DB-backed apikeystore, which holds the keys
// issued or rotated through /v1/admin/credentials since boot (#3211). apikeys
// may be nil.
//
// An unknown, revoked, expired or disowned key is credstore.ErrUnknownKey,
// whichever store said so. Any other error means the lookup itself failed:
// the caller must refuse the request without calling the key invalid.
func authenticateBearer(ctx context.Context, store *credstore.Store, apikeys *apikeystore.Store, token string) (credstore.Credential, error) {
	cred, err := store.Authenticate(token)
	if apikeys == nil || !errors.Is(err, credstore.ErrUnknownKey) {
		return cred, err
	}
	cred, err = apikeys.Authenticate(ctx, token)
	if errors.Is(err, apikeystore.ErrUnknownKey) {
		return credstore.Credential{}, credstore.ErrUnknownKey
	}
	return cred, err
}
