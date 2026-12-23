package adminusers

// #3226: POST /v1/admin/users/{id}/password-reset issues a one-time link with
// which the person chooses a new password. Tenant admin only, in the caller's
// own tenant.

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
)

// PasswordResetHandler serves the reset-link route.
type PasswordResetHandler struct {
	store *localpassword.Store
}

// NewPasswordResetHandler serves reset links from store.
func NewPasswordResetHandler(store *localpassword.Store) *PasswordResetHandler {
	return &PasswordResetHandler{store: store}
}

// issuedReset is the response. Token is shown this once.
type issuedReset struct {
	Reset localpassword.Link `json:"reset"`
	Token string             `json:"token"`
}

// Issue handles POST /v1/admin/users/{id}/password-reset.
func (h *PasswordResetHandler) Issue(w http.ResponseWriter, r *http.Request) {
	tenantID, actor, ok := adminScope(w, r)
	if !ok {
		return
	}
	target, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	link, token, err := h.store.Issue(r.Context(), tenantID,
		localpassword.Actor{UserID: actor.UserID, Principal: actor.Principal}, target)
	switch {
	case errors.Is(err, localpassword.ErrNotAdmin), errors.Is(err, localpassword.ErrSuperAdmin):
		httpresp.WriteError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, localpassword.ErrSelf):
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, localpassword.ErrNotFound):
		httpresp.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, localpassword.ErrNoLocalPassword):
		httpresp.WriteError(w, http.StatusConflict,
			"this person has no local password to reset. They sign in through single sign-on, or their account is not active")
	case errors.Is(err, superadmin.ErrNoPool):
		httpresp.WriteError(w, http.StatusServiceUnavailable, localpassword.NoCheckerReason)
	case errors.Is(err, localpassword.ErrConflict):
		httpresp.WriteError(w, http.StatusConflict, err.Error())
	case err != nil:
		httperr.WriteInternal(w, r, "issue password reset", err)
	default:
		w.Header().Set("Cache-Control", "no-store")
		httpresp.WriteJSON(w, http.StatusCreated, issuedReset{Reset: link, Token: token})
	}
}
