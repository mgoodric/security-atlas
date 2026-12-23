package auth

// #3226: POST /auth/local/reset uses a password reset link. It is
// unauthenticated; the link's token is the credential.

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/mgoodric/security-atlas/internal/api/ratekey"
	"github.com/mgoodric/security-atlas/internal/api/ratelimit"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/password"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
)

// AttachPasswordReset enables ResetPassword, with its own per-IP rate limit.
func (h *Handler) AttachPasswordReset(s *localpassword.Store) {
	h.resets = s
	h.resetLimit = ratelimit.PerMinute(inviteAttemptsPerMinute, nil)
}

// ResetPassword sets the password the link holder chose and answers 204. It
// signs nobody in: the reset ends every session, and the person signs in with
// the new password. Every unusable link gets the same 400 and message. The
// token is never logged.
func (h *Handler) ResetPassword(w http.ResponseWriter, r *http.Request) {
	if ok, wait := h.resetLimit.Allow(ratekey.IP(clientIP(r))); !ok {
		ratelimit.SetRetryAfter(w, ratelimit.RetryAfterSeconds(wait))
		writeAuthError(w, http.StatusTooManyRequests, "too many attempts. Wait a minute and try again")
		return
	}
	var req acceptInviteRequest // the same {token, password} body
	if err := json.NewDecoder(io.LimitReader(r.Body, maxInviteBody)).Decode(&req); err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	err := h.resets.Redeem(r.Context(), req.Token, req.Password)
	switch {
	case errors.Is(err, localpassword.ErrInvalidLink):
		writeAuthError(w, http.StatusBadRequest, localpassword.ErrInvalidLink.Error())
	case errors.Is(err, password.ErrPolicy):
		writeAuthError(w, http.StatusUnprocessableEntity, password.PolicyText)
	case errors.Is(err, superadmin.ErrNoPool):
		slog.ErrorContext(r.Context(), "reset password", "err", err)
		writeAuthError(w, http.StatusServiceUnavailable, localpassword.NoCheckerReason)
	case err != nil:
		slog.ErrorContext(r.Context(), "reset password", "err", err)
		writeAuthError(w, http.StatusInternalServerError, "could not reset the password")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
