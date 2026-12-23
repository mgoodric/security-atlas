package auth

// #3225: POST /auth/local/invite accepts a local invite. It is
// unauthenticated; the link's token is the credential.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/mgoodric/security-atlas/internal/api/ratekey"
	"github.com/mgoodric/security-atlas/internal/api/ratelimit"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/password"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// inviteAttemptsPerMinute bounds link attempts from one source IP.
const inviteAttemptsPerMinute = 10

// maxInviteBody bounds the accept body: a token and a password.
const maxInviteBody = 4 << 10

// AttachInvites enables AcceptInvite, with its own per-IP rate limit.
func (h *Handler) AttachInvites(s *invites.Store) {
	h.invites = s
	h.inviteLimit = ratelimit.PerMinute(inviteAttemptsPerMinute, nil)
}

type acceptInviteRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

// AcceptInvite creates the invited user with the chosen password and signs
// them in, answering as LocalLogin does. Every unusable link gets the same
// 400 and message. The token is never logged.
func (h *Handler) AcceptInvite(w http.ResponseWriter, r *http.Request) {
	if ok, wait := h.inviteLimit.Allow(ratekey.IP(clientIP(r))); !ok {
		ratelimit.SetRetryAfter(w, ratelimit.RetryAfterSeconds(wait))
		writeAuthError(w, http.StatusTooManyRequests, "too many attempts. Wait a minute and try again")
		return
	}
	var req acceptInviteRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxInviteBody)).Decode(&req); err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	accepted, err := h.invites.Accept(r.Context(), req.Token, req.Password)
	switch {
	case errors.Is(err, invites.ErrInvalidLink):
		writeAuthError(w, http.StatusBadRequest, invites.ErrInvalidLink.Error())
		return
	case errors.Is(err, password.ErrPolicy):
		writeAuthError(w, http.StatusUnprocessableEntity, password.PolicyText)
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "accept invite", "err", err)
		writeAuthError(w, http.StatusInternalServerError, "could not accept the invite")
		return
	}
	ctx, err := tenancy.WithTenant(context.WithoutCancel(r.Context()), accepted.TenantID.String())
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "account created; sign in to continue")
		return
	}
	usr, err := h.users.GetByID(ctx, accepted.TenantID, accepted.UserID)
	if err != nil {
		slog.ErrorContext(ctx, "accept invite: read new user", "err", err)
		writeAuthError(w, http.StatusInternalServerError, "account created; sign in to continue")
		return
	}
	h.startLocalSession(ctx, w, r, usr)
}
