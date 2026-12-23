package me

// #3226: POST /v1/me/password changes the caller's own local password.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/api/ratelimit"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/password"
)

// passwordAttemptsPerMinute bounds current-password guesses per user. It is
// its own bucket: the sign-in throttle is separate.
const passwordAttemptsPerMinute = 5

// PasswordHandler serves the change-password route.
type PasswordHandler struct {
	store *localpassword.Store
	limit *ratelimit.Limiter
}

// NewPassword constructs a PasswordHandler.
func NewPassword(store *localpassword.Store) *PasswordHandler {
	return &PasswordHandler{store: store, limit: ratelimit.PerMinute(passwordAttemptsPerMinute, nil)}
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// Change handles POST /v1/me/password. It answers 204, or 403 for a wrong
// current password, 422 for a new password that fails the policy, 409 for an
// account with no local password and 429 when throttled. A wrong password is
// 403, not 401, so the web does not read it as a signed-out session.
func (h *PasswordHandler) Change(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	// Only a person's own signed-in session: an API key must not be able to
	// guess or replace its owner's password.
	claims := jwtmw.FromContext(r.Context())
	userID, isUser := credstore.CallerUserID(cred)
	if claims == nil || !isUser {
		httpresp.WriteError(w, http.StatusForbidden, "sign in to change your password")
		return
	}
	tenantID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context invalid")
		return
	}
	if ok, wait := h.limit.Allow(userID.String()); !ok {
		ratelimit.SetRetryAfter(w, ratelimit.RetryAfterSeconds(wait))
		httpresp.WriteError(w, http.StatusTooManyRequests, "too many attempts. Wait a minute and try again")
		return
	}
	var req changePasswordRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	err = h.store.Change(ctx, localpassword.ChangeInput{
		TenantID:  tenantID,
		UserID:    userID,
		JTI:       claims.ID,
		SessionID: currentSessionIDFromRequest(r),
		Current:   req.CurrentPassword,
		New:       req.NewPassword,
	})
	switch {
	case errors.Is(err, localpassword.ErrWrongPassword):
		httpresp.WriteError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, localpassword.ErrNoLocalPassword):
		httpresp.WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, password.ErrPolicy):
		httpresp.WriteError(w, http.StatusUnprocessableEntity, password.PolicyText)
	case err != nil:
		httperr.WriteInternal(w, r, "change password", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
