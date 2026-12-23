// apikeys.go — a person issues, lists and revokes their own API keys
// (#3223, #3224): GET and POST /v1/me/api-keys and
// DELETE /v1/me/api-keys/{id}.
//
// The key can only be exchanged at POST /oauth/token. Its owner and tenant
// come from the signed-in session, never from the request.

package me

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/authz"
)

const (
	// MaxAPIKeyTTL is the longest a personal key may live.
	MaxAPIKeyTTL = 90 * 24 * time.Hour
	// MaxAPIKeysPerUser is how many live personal keys a person may hold.
	MaxAPIKeysPerUser = 10

	maxAPIKeyLabel = 100
)

// leastRole orders the roles from the least access to the most. A key issued
// with no roles named gets the first one its owner holds.
var leastRole = []authz.Role{
	authz.RoleViewer, authz.RoleAuditor, authz.RoleControlOwner,
	authz.RoleGRCEngineer, authz.RoleAdmin,
}

// APIKeyHandler serves the caller's own API keys.
type APIKeyHandler struct {
	store *apikeystore.Store
	roles *authz.DBRolesResolver
}

// NewAPIKeyHandler builds the handler. A nil store answers 503.
func NewAPIKeyHandler(store *apikeystore.Store, roles *authz.DBRolesResolver) *APIKeyHandler {
	return &APIKeyHandler{store: store, roles: roles}
}

type issueAPIKeyRequest struct {
	Label      string   `json:"label"`
	Roles      []string `json:"roles"`
	TTLSeconds int64    `json:"ttl_seconds"`
}

type issueAPIKeyResponse struct {
	ID          string   `json:"id"`
	BearerToken string   `json:"bearer_token"`
	Last4       string   `json:"last4"`
	Label       string   `json:"label,omitempty"`
	Roles       []string `json:"roles"`
	ExpiresAt   string   `json:"expires_at"`
}

// session returns the caller when it is a signed-in person. An API key, a
// token exchanged from one and a machine token are refused.
func (h *APIKeyHandler) session(w http.ResponseWriter, r *http.Request) (credstore.Credential, uuid.UUID, bool) {
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "credential missing")
		return cred, uuid.Nil, false
	}
	user, isUser := credstore.CallerUserID(cred)
	claims := jwtmw.FromContext(r.Context())
	if claims == nil || claims.APIKey != nil || !isUser || !strings.HasPrefix(cred.ID, "jwt:") {
		httpresp.WriteError(w, http.StatusForbidden, "sign in to manage your API keys")
		return cred, uuid.Nil, false
	}
	if h.store == nil || h.roles == nil {
		httpresp.WriteError(w, http.StatusServiceUnavailable, "API keys are not configured")
		return cred, uuid.Nil, false
	}
	return cred, user, true
}

// keyRoles is the cap for a new key: the requested roles, each of which the
// caller must hold (a live admin may name any), or the least role they hold.
func keyRoles(requested []string, live []authz.Role) ([]string, string) {
	if len(requested) == 0 {
		admin := slices.Contains(live, authz.RoleAdmin)
		for _, r := range leastRole {
			if slices.Contains(live, r) || (admin && r == authz.RoleViewer) {
				return []string{string(r)}, ""
			}
		}
		return nil, "you hold no role to give a key"
	}
	var out []string
	for _, l := range requested {
		role := authz.Role(l)
		if !authz.IsCanonical(role) {
			return nil, "unknown role: " + l
		}
		if !slices.Contains(live, role) && !slices.Contains(live, authz.RoleAdmin) {
			return nil, "you do not hold the role " + l
		}
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out, ""
}

// grantableRoles is every role the caller may cap a new key at, least access
// first: the ones they hold, or all of them for an admin. The first is what
// keyRoles picks when none is named.
func grantableRoles(live []authz.Role) []string {
	admin := slices.Contains(live, authz.RoleAdmin)
	out := []string{}
	for _, r := range leastRole {
		if admin || slices.Contains(live, r) {
			out = append(out, string(r))
		}
	}
	return out
}

type apiKeyView struct {
	ID         string   `json:"id"`
	Label      string   `json:"label,omitempty"`
	Last4      string   `json:"last4"`
	Roles      []string `json:"roles"`
	CreatedAt  string   `json:"created_at"`
	ExpiresAt  string   `json:"expires_at"`
	LastUsedAt string   `json:"last_used_at,omitempty"`
}

type listAPIKeysResponse struct {
	Items          []apiKeyView `json:"items"`
	GrantableRoles []string     `json:"grantable_roles"`
}

// ownedKeys is the caller's personal keys among a tenant's unrevoked keys.
// Expired ones stay listed, so their owner can see why one stopped working.
func ownedKeys(all []credstore.Credential, user uuid.UUID) []apiKeyView {
	out := []apiKeyView{}
	for _, c := range all {
		if c.Purpose != credstore.PurposeAPIAccess || c.UserID != user.String() {
			continue
		}
		v := apiKeyView{
			ID:        c.ID,
			Label:     c.Label,
			Last4:     c.Last4,
			Roles:     c.OwnerRoles,
			CreatedAt: c.IssuedAt.UTC().Format(time.RFC3339),
			ExpiresAt: c.ExpiresAt().UTC().Format(time.RFC3339),
		}
		if !c.LastUsedAt.IsZero() {
			v.LastUsedAt = c.LastUsedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, v)
	}
	return out
}

// List handles GET /v1/me/api-keys. It never returns a key.
func (h *APIKeyHandler) List(w http.ResponseWriter, r *http.Request) {
	cred, user, ok := h.session(w, r)
	if !ok {
		return
	}
	live, err := h.roles.RolesFor(r.Context(), cred.TenantID, user.String())
	if err != nil {
		httperr.WriteInternal(w, r, "read roles", err)
		return
	}
	all, err := h.store.List(r.Context(), cred.TenantID)
	if err != nil {
		httperr.WriteInternal(w, r, "list failed", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, listAPIKeysResponse{
		Items:          ownedKeys(all, user),
		GrantableRoles: grantableRoles(live),
	})
}

// Issue handles POST /v1/me/api-keys.
func (h *APIKeyHandler) Issue(w http.ResponseWriter, r *http.Request) {
	cred, user, ok := h.session(w, r)
	if !ok {
		return
	}
	// A command-line (device flow) sign-in is what a tool holds; it may
	// revoke a key but not create one. The token endpoint stamps it, and a
	// tenant switch carries the stamp forward.
	if jwtmw.FromContext(r.Context()).IDPIssuer == oauth.MachineIDPIssuer {
		httpresp.WriteError(w, http.StatusForbidden, "sign in to the web app to create an API key")
		return
	}
	var req issueAPIKeyRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	// Range-check the seconds before converting (#1914).
	if req.TTLSeconds <= 0 || req.TTLSeconds > int64(MaxAPIKeyTTL/time.Second) {
		httpresp.WriteError(w, http.StatusBadRequest, "ttl_seconds is required, between 1 and 7776000 (90 days)")
		return
	}
	label := strings.TrimSpace(req.Label)
	if utf8.RuneCountInString(label) > maxAPIKeyLabel {
		httpresp.WriteError(w, http.StatusBadRequest, "label must be at most 100 characters")
		return
	}
	live, err := h.roles.RolesFor(r.Context(), cred.TenantID, user.String())
	if err != nil {
		httperr.WriteInternal(w, r, "read roles", err)
		return
	}
	roles, msg := keyRoles(req.Roles, live)
	if msg != "" {
		httpresp.WriteError(w, http.StatusForbidden, msg)
		return
	}
	issued, plain, err := h.store.Issue(r.Context(), cred.TenantID, apikeystore.IssueInput{
		ScopePredicate: "{}",
		TTL:            time.Duration(req.TTLSeconds) * time.Second,
		OwnerRoles:     roles,
		IssuedBy:       &user,
		MintedBy:       &user,
		Label:          label,
		Purpose:        credstore.PurposeAPIAccess,
		MaxOwnedLive:   MaxAPIKeysPerUser,
	}, apikeystore.ActorOf(cred))
	if errors.Is(err, apikeystore.ErrTooManyKeys) {
		httpresp.WriteError(w, http.StatusConflict, "you already hold 10 live API keys; revoke one first")
		return
	}
	if err != nil {
		httperr.WriteInternal(w, r, "issue failed", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, issueAPIKeyResponse{
		ID:          issued.ID,
		BearerToken: plain,
		Last4:       issued.Last4,
		Label:       issued.Label,
		Roles:       issued.OwnerRoles,
		ExpiresAt:   issued.IssuedAt.Add(issued.TTL).UTC().Format(time.RFC3339),
	})
}

// Revoke handles DELETE /v1/me/api-keys/{id}. It also ends the access tokens
// issued from the key. Another person's key is a 404.
func (h *APIKeyHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	cred, user, ok := h.session(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(strings.TrimPrefix(chi.URLParam(r, "id"), "key_"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid key id")
		return
	}
	err = h.store.RevokeOwned(r.Context(), cred.TenantID, id, user, apikeystore.ActorOf(cred))
	if errors.Is(err, apikeystore.ErrUnknownKey) {
		httpresp.WriteError(w, http.StatusNotFound, "unknown key id")
		return
	}
	if err != nil {
		httperr.WriteInternal(w, r, "revoke failed", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
