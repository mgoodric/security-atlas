package adminusers

// #3225: invite a person with a link and a local password.
//
//	GET  /v1/admin/users/invites                -- open invites + settings
//	POST /v1/admin/users/invites                -- create
//	POST /v1/admin/users/invites/{id}/reissue   -- new link, old one stops
//	POST /v1/admin/users/invites/{id}/cancel
//	PUT  /v1/admin/users/invites/settings       -- turn invites on or off
//
// Tenant admin only (requireAdmin, the gate role assignment uses), and only
// in the caller's own tenant: no request names one.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/textproto"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/notify/email"
)

// InvitePath is the web page a link opens. The token goes in the URL
// fragment, which browsers do not send, so no server or proxy logs it.
const InvitePath = "/login/invite#"

// InviteHandler serves the admin invite routes.
type InviteHandler struct {
	store *invites.Store
	// mail and baseURL are both set when the invite can also be emailed.
	mail    email.Provider
	baseURL string
}

// NewInviteHandler serves invites from store, with no email.
func NewInviteHandler(store *invites.Store) *InviteHandler {
	return &InviteHandler{store: store}
}

// WithEmail lets an invite be emailed. cfg without an SMTP host, sender or
// public base URL leaves email off: a relative link in an email is useless,
// and the request's Host header is not trusted to build one.
func (h *InviteHandler) WithEmail(cfg email.Config, p email.Provider) *InviteHandler {
	if cfg.Enabled() && cfg.BaseURL != "" && p != nil {
		h.mail, h.baseURL = p, strings.TrimRight(cfg.BaseURL, "/")
	}
	return h
}

type inviteRequest struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	SendEmail   bool   `json:"send_email"`
}

// issuedInvite is the create and reissue response. Token is shown this once.
type issuedInvite struct {
	Invite    invites.Invite `json:"invite"`
	Token     string         `json:"token"`
	EmailSent bool           `json:"email_sent"`
}

type inviteList struct {
	Items          []invites.Invite `json:"items"`
	Enabled        bool             `json:"enabled"`
	EmailAvailable bool             `json:"email_available"`
}

// adminScope gates the caller and returns their tenant and audit identity.
func adminScope(w http.ResponseWriter, r *http.Request) (uuid.UUID, invites.Actor, bool) {
	if !requireAdmin(w, r) {
		return uuid.Nil, invites.Actor{}, false
	}
	cred, _ := authctx.CredentialFromContext(r.Context())
	tenantID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusInternalServerError, "invalid tenant in credential")
		return uuid.Nil, invites.Actor{}, false
	}
	userID, isUser := credstore.CallerUserID(cred)
	// A person's own sign-in: not an API key, a token exchanged from one or a
	// machine token.
	claims := jwtmw.FromContext(r.Context())
	signedIn := isUser && claims != nil && claims.APIKey == nil && strings.HasPrefix(cred.ID, "jwt:")
	return tenantID, invites.Actor{UserID: userID, Principal: credstore.PrincipalOf(cred), SignedIn: signedIn}, true
}

func decodeInviteBody(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, maxAssignBody)).Decode(into); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeInviteError(w http.ResponseWriter, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, invites.ErrInvalidInput):
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, invites.ErrDisabled), errors.Is(err, invites.ErrNotAdmin), errors.Is(err, invites.ErrNotMember):
		httpresp.WriteError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, invites.ErrAccountExists), errors.Is(err, invites.ErrPending):
		httpresp.WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, invites.ErrNotFound):
		httpresp.WriteError(w, http.StatusNotFound, err.Error())
	default:
		httperr.WriteInternal(w, r, op, err)
	}
}

// List handles GET /v1/admin/users/invites.
func (h *InviteHandler) List(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := adminScope(w, r)
	if !ok {
		return
	}
	items, err := h.store.List(r.Context(), tenantID)
	if err != nil {
		writeInviteError(w, r, "list invites", err)
		return
	}
	on, err := h.store.Enabled(r.Context(), tenantID)
	if err != nil {
		writeInviteError(w, r, "read invite setting", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, inviteList{
		Items: items, Enabled: on, EmailAvailable: h.mail != nil,
	})
}

// Create handles POST /v1/admin/users/invites.
func (h *InviteHandler) Create(w http.ResponseWriter, r *http.Request) {
	tenantID, actor, ok := adminScope(w, r)
	if !ok {
		return
	}
	var req inviteRequest
	if !decodeInviteBody(w, r, &req) {
		return
	}
	inv, token, err := h.store.Create(r.Context(), tenantID, actor,
		invites.NewInput{Email: req.Email, DisplayName: req.DisplayName, Role: req.Role})
	if err != nil {
		writeInviteError(w, r, "create invite", err)
		return
	}
	h.writeIssued(w, r, http.StatusCreated, inv, token, req.SendEmail)
}

// Reissue handles POST /v1/admin/users/invites/{id}/reissue.
func (h *InviteHandler) Reissue(w http.ResponseWriter, r *http.Request) {
	tenantID, actor, ok := adminScope(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invite id must be a UUID")
		return
	}
	var req struct {
		SendEmail bool `json:"send_email"`
	}
	if !decodeInviteBody(w, r, &req) {
		return
	}
	inv, token, err := h.store.Reissue(r.Context(), tenantID, actor, id)
	if err != nil {
		writeInviteError(w, r, "reissue invite", err)
		return
	}
	h.writeIssued(w, r, http.StatusOK, inv, token, req.SendEmail)
}

// writeIssued answers with the one-time token, emailing the link first when
// asked and configured. A failed send still returns the link to copy.
func (h *InviteHandler) writeIssued(w http.ResponseWriter, r *http.Request, status int, inv invites.Invite, token string, send bool) {
	sent := false
	if send && h.mail != nil {
		if err := h.sendInvite(r.Context(), inv.Email, token); err != nil {
			slog.ErrorContext(r.Context(), "send invite email", append([]any{"invite_id", inv.ID}, sendFailure(err)...)...)
		} else {
			sent = true
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	httpresp.WriteJSON(w, status, issuedInvite{Invite: inv, Token: token, EmailSent: sent})
}

// sendFailure says why a send failed without any text the mail server wrote:
// a relay may quote the message it refused, and the message holds the link. A
// network error names only addresses; a refusal is reported by its SMTP code.
func sendFailure(err error) []any {
	var network net.Error
	if errors.As(err, &network) {
		return []any{"err", network.Error()}
	}
	var reply *textproto.Error
	if errors.As(err, &reply) {
		return []any{"smtp_code", reply.Code}
	}
	return []any{"err", "smtp exchange failed"}
}

func (h *InviteHandler) sendInvite(ctx context.Context, to, token string) error {
	msg, err := email.BuildInvite(to, h.baseURL+InvitePath+token)
	if err != nil {
		return err
	}
	return h.mail.Send(ctx, msg)
}

// Cancel handles POST /v1/admin/users/invites/{id}/cancel.
func (h *InviteHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	tenantID, actor, ok := adminScope(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invite id must be a UUID")
		return
	}
	if err := h.store.Cancel(r.Context(), tenantID, actor, id); err != nil {
		writeInviteError(w, r, "cancel invite", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PutSettings handles PUT /v1/admin/users/invites/settings.
func (h *InviteHandler) PutSettings(w http.ResponseWriter, r *http.Request) {
	tenantID, actor, ok := adminScope(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		httpresp.WriteError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	if err := h.store.SetEnabled(r.Context(), tenantID, actor, *req.Enabled); err != nil {
		writeInviteError(w, r, "write invite setting", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]bool{"enabled": *req.Enabled})
}
