// token_apikey.go — exchange a personal API key for a short-lived access
// token (#3223): the RFC 8693 token-exchange grant with
// subject_token_type = SubjectTokenTypeAPIKey.
//
// The token acts as the key's owner. It carries atlas:api_key (the key's id
// and role cap), which jwtmw turns into the shape of a user-bound key, so
// roles come from the owner's live user_roles, capped, on every request. It
// never carries super_admin, lists only the key's tenant, and lives at most
// AccessTokenLifetime and never past the key.
package oauth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/ratekey"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/scope"
)

const (
	// SubjectTokenTypeAPIKey marks the subject_token as a personal API key.
	SubjectTokenTypeAPIKey = "urn:security-atlas:oauth:token-type:api-key"

	// APIKeyIDPIssuer is the atlas:idp_issuer claim of an exchanged token.
	APIKeyIDPIssuer = "atlas-api-key"

	// APIKeyExchangeRatePerMin is the per-source-IP limit on key
	// exchanges, counted whether or not they succeed. A working client
	// exchanges a few times an hour.
	APIKeyExchangeRatePerMin = 30
)

// APIKeyExchanger is the key store the exchange reads and records in.
// *apikeystore.Store satisfies it.
type APIKeyExchanger interface {
	Authenticate(ctx context.Context, token string) (credstore.Credential, error)
	RecordExchange(ctx context.Context, key credstore.Credential, jti string, expiresAt time.Time) error
}

// AttachAPIKeyExchanger lets POST /oauth/token exchange personal API keys.
// It is a no-op without a token endpoint.
func (h *Handler) AttachAPIKeyExchanger(x APIKeyExchanger) {
	if h.tokenEP != nil {
		h.tokenEP.apiKeys = x
	}
}

// exchangeable reports whether key may be exchanged. It must be a person's
// key with no restriction a token could not carry: a kind list, a scope
// predicate, or the admin and approver flags would be dropped, widening it.
// Calendar-feed keys (a kind list) and policy-sync and recovery keys (a
// purpose) fall out here.
func exchangeable(key credstore.Credential) bool {
	if _, bound := credstore.CallerUserID(key); !bound {
		return false
	}
	if key.Purpose != "" && !key.ExchangeOnly() {
		return false
	}
	return len(key.Kinds) == 0 && !key.IsAdmin && !key.IsApprover &&
		scope.IsUnrestrictedPredicate(key.ScopePredicate)
}

func (t *TokenEndpoint) handleAPIKeyExchange(w http.ResponseWriter, r *http.Request) {
	// Limit before the key lookup, so guesses are bounded.
	if !t.keyLimiter.Allow(ratekey.IP(t.clientIP(r))) {
		writeRateLimited(w, t.keyLimiter.WindowSeconds())
		return
	}
	if t.apiKeys == nil {
		writeOAuthError(w, http.StatusServiceUnavailable, "server_error",
			"API key exchange is not configured")
		return
	}
	// The body only: a key in the query string would be logged.
	raw := strings.TrimSpace(r.PostFormValue("subject_token"))
	if raw == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "subject_token is required")
		return
	}

	ctx := r.Context()
	key, err := t.apiKeys.Authenticate(ctx, raw)
	if errors.Is(err, apikeystore.ErrUnknownKey) || (err == nil && !exchangeable(key)) {
		refuseKey(w)
		return
	}
	if err != nil {
		t.keyExchangeFailed(ctx, w, "look up key", err)
		return
	}
	owner, _ := credstore.CallerUserID(key)
	tenant, err := uuid.Parse(key.TenantID)
	if err != nil {
		t.keyExchangeFailed(ctx, w, "parse tenant", err)
		return
	}
	// A key belongs to one tenant; there is nothing to switch to.
	if target := r.PostFormValue("atlas:target_tenant_id"); target != "" && target != tenant.String() {
		writeOAuthError(w, http.StatusForbidden, "invalid_target",
			"an API key can be exchanged only for its own tenant")
		return
	}

	now := t.now()
	expires := now.Add(t.keyLifetime)
	for _, end := range []time.Time{key.ExpiresAt(), key.RetiresAt} {
		if !end.IsZero() && end.Before(expires) {
			expires = end
		}
	}
	if expires.Unix() <= now.Unix() {
		refuseKey(w)
		return
	}
	// A password change or reset leaves API keys alone (ADR-0030), so the
	// token takes the owner's current version: it works until the next one.
	var sessionVersion int64
	if t.revoked != nil {
		if sessionVersion, err = t.revoked.SessionVersion(ctx, owner); err != nil {
			t.keyExchangeFailed(ctx, w, "read session version", err)
			return
		}
	}
	claims := jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    t.issuer,
			Subject:   "user:" + owner.String(),
			Audience:  []string{t.issuer},
			ExpiresAt: expires.Unix(),
			IssuedAt:  now.Unix(),
			NotBefore: now.Unix(),
			ID:        uuid.NewString(),
		},
		IDPIssuer:        APIKeyIDPIssuer,
		CurrentTenantID:  tenant,
		AvailableTenants: []uuid.UUID{tenant},
		Roles:            map[uuid.UUID][]string{},
		APIKey:           &jwt.APIKeyClaim{ID: key.ID, Roles: key.OwnerRoles},
		SessionVersion:   sessionVersion,
	}
	tok, err := t.signer.Sign(ctx, claims)
	if err != nil {
		t.keyExchangeFailed(ctx, w, "sign token", err)
		return
	}
	// Not best-effort, unlike the JWT exchange: without this row a revoke
	// of the key could not reach the token.
	err = t.apiKeys.RecordExchange(ctx, key, claims.ID, time.Unix(claims.ExpiresAt, 0))
	if errors.Is(err, apikeystore.ErrUnknownKey) {
		refuseKey(w)
		return
	}
	if err != nil {
		t.keyExchangeFailed(ctx, w, "record exchange", err)
		return
	}
	writeTokenResponseFor(w, tok, int(claims.ExpiresAt-now.Unix()))
}

// refuseKey is the one answer for every key that cannot be exchanged, so the
// response does not say which refusal applied.
func refuseKey(w http.ResponseWriter) {
	writeOAuthError(w, http.StatusUnauthorized, "invalid_grant",
		"the API key is not valid for token exchange")
}

func (t *TokenEndpoint) keyExchangeFailed(ctx context.Context, w http.ResponseWriter, step string, err error) {
	slog.ErrorContext(ctx, "oauth: API key exchange", "step", step, "error", err)
	writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to exchange the API key")
}
