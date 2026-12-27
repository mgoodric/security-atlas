// Slice 108: GET /v1/me/sessions + DELETE /v1/me/sessions/{id} + DELETE /v1/me/sessions.
//
// Reads + revokes the caller's slice-034 sessions rows. The is_current row is the
// one the caller's token was minted from, else the atlas_session cookie's.
//
// Cross-user revoke is OUT OF SCOPE for this slice. The SQL WHERE clause's user_id
// guard ensures a cross-user id never touches another user's row; we return 404 (not
// 403) to avoid the existence oracle.
package me

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// SessionsHandler bundles the /v1/me/sessions routes.
type SessionsHandler struct {
	sessions *sessions.Store
	pool     *pgxpool.Pool
}

// NewSessions constructs a SessionsHandler.
func NewSessions(store *sessions.Store, pool *pgxpool.Pool) *SessionsHandler {
	return &SessionsHandler{sessions: store, pool: pool}
}

// ----- wire shapes -----

// sessionWire is the JSON shape returned on `/v1/me/sessions`.
//
// Slice 162: extended with `user_agent`, `ip_address`, `geo_country`, `geo_city`.
// All four are pointer-string + `omitempty` so a row that lacks them (pre-migration
// rows, sessions created by background flows with no http.Request in scope, or
// the not-yet-populated geo columns) renders as missing-field on the wire rather
// than `"": null`. The frontend (slice 162 session-line helper) treats missing
// and empty identically — honest empty, no fabricated placeholder text (P0-162-1).
type sessionWire struct {
	ID         string  `json:"id"`
	Last4      string  `json:"last4"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
	IsCurrent  bool    `json:"is_current"`
	UserAgent  string  `json:"user_agent,omitempty"`
	IPAddress  string  `json:"ip_address,omitempty"`
	GeoCountry string  `json:"geo_country,omitempty"`
	GeoCity    string  `json:"geo_city,omitempty"`
}

func sessionWireFrom(s sessions.Session, currentID string) sessionWire {
	handle := sessionHandle(s.ID)
	w := sessionWire{
		ID:         handle,
		Last4:      handle[len(handle)-4:],
		CreatedAt:  s.IssuedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
		IsCurrent:  s.ID == currentID && currentID != "",
		UserAgent:  s.UserAgent,
		IPAddress:  s.IPAddress,
		GeoCountry: s.GeoCountry,
		GeoCity:    s.GeoCity,
	}
	if !s.LastSeenAt.IsZero() {
		ts := s.LastSeenAt.UTC().Format("2006-01-02T15:04:05Z07:00")
		w.LastUsedAt = &ts
	}
	return w
}

// sessionHandle names a session on the wire and in the audit log. The session
// ID itself is the atlas_session cookie value: whoever reads it can replay it,
// and any token of the user can list their sessions. The ID is 32 random
// bytes, so the digest cannot be turned back into it.
func sessionHandle(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("atlas-session-handle\x00" + id))
	return hex.EncodeToString(sum[:16])
}

// ----- handlers -----

// ListSessions handles GET /v1/me/sessions. Returns the caller's currently-valid
// sessions; flags is_current=true on the row whose id matches the atlas_session
// cookie (when the cookie is present). AC-7.
func (h *SessionsHandler) ListSessions(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	userUUID, ok := credstore.CallerUserID(cred)
	if !ok {
		// No real users row → no sessions surface.
		httpresp.WriteJSON(w, http.StatusOK, map[string]any{"sessions": []sessionWire{}, "count": 0})
		return
	}
	tenantUUID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context invalid")
		return
	}
	ctx, tenantUUID, err = h.homeTenant(ctx, tenantUUID, userUUID)
	if err != nil {
		httperr.WriteInternal(w, r, "list sessions", err)
		return
	}
	rows, err := h.sessions.ListForUser(ctx, tenantUUID, userUUID)
	if err != nil {
		httperr.WriteInternal(w, r, "list sessions", err)
		return
	}
	currentID := currentSessionID(r, rows)
	out := make([]sessionWire, len(rows))
	for i, s := range rows {
		out[i] = sessionWireFrom(s, currentID)
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{
		"sessions": out,
		"count":    len(out),
	})

}

// RevokeSession handles DELETE /v1/me/sessions/{id}: the session ends, and so
// does every token minted from it. Returns 204 on success, 404 when the id is
// unknown OR belongs to another user (avoids existence oracle). Repeating it
// is a 204, so a revoke that failed part way can be retried. AC-8.
func (h *SessionsHandler) RevokeSession(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if refuseKeyToken(w, ctx) {
		return
	}
	handle := chi.URLParam(r, "id")
	if handle == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "session id required")
		return
	}
	userUUID, ok := credstore.CallerUserID(cred)
	if !ok {
		httpresp.WriteError(w, http.StatusNotFound, "session not found")
		return
	}
	tenantUUID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context invalid")
		return
	}
	ctx, tenantUUID, err = h.homeTenant(ctx, tenantUUID, userUUID)
	if err != nil {
		httperr.WriteInternal(w, r, "revoke session", err)
		return
	}
	ids, err := h.sessions.UnexpiredIDs(ctx, tenantUUID, userUUID)
	if err != nil {
		httperr.WriteInternal(w, r, "revoke session", err)
		return
	}
	var id string
	for _, candidate := range ids {
		if sessionHandle(candidate) == handle {
			id = candidate
			break
		}
	}
	if id == "" {
		httpresp.WriteError(w, http.StatusNotFound, "session not found")
		return
	}
	signIns, found, err := h.sessions.RevokeForUser(ctx, tenantUUID, userUUID, id)
	if err != nil {
		httperr.WriteInternal(w, r, "revoke session", err)
		return
	}
	if !found {
		httpresp.WriteError(w, http.StatusNotFound, "session not found")
		return
	}
	// The device's access tokens outlive the session row.
	if err := h.sessions.EndSignIns(ctx, signIns, oauth.AccessTokenLifetime, "user:"+userUUID.String(), authapi.ClientIP(r)); err != nil {
		httperr.WriteInternal(w, r, "revoke session", err)
		return
	}
	auditBefore := map[string]any{"session_id": handle, "revoked": false}
	auditAfter := map[string]any{"session_id": handle, "revoked": true}
	ah := &ProfileHandler{pool: h.pool}
	_ = ah.writeAuditLog(ctx, tenantUUID, userUUID, "session.revoke", auditBefore, auditAfter)
	w.WriteHeader(http.StatusNoContent)
}

// RevokeOtherSessions handles DELETE /v1/me/sessions. Ends every sign-in of
// the caller except the one the request is on: session rows and issued tokens,
// in one transaction. AC-9.
func (h *SessionsHandler) RevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if refuseKeyToken(w, ctx) {
		return
	}
	userUUID, ok := credstore.CallerUserID(cred)
	if !ok {
		httpresp.WriteError(w, http.StatusNotFound, "no sessions for this credential")
		return
	}
	tenantUUID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context invalid")
		return
	}
	ctx, tenantUUID, err = h.homeTenant(ctx, tenantUUID, userUUID)
	if err != nil {
		httperr.WriteInternal(w, r, "revoke other sessions", err)
		return
	}
	rows, err := h.sessions.ListForUser(ctx, tenantUUID, userUUID)
	if err != nil {
		httperr.WriteInternal(w, r, "revoke other sessions", err)
		return
	}
	currentID := currentSessionID(r, rows)
	var jti string
	if claims := jwtmw.FromContext(ctx); claims != nil {
		jti = claims.ID
	}
	n, err := localpassword.NewStore(h.pool, nil, nil).EndOtherSignIns(ctx, tenantUUID, userUUID, jti, currentID)
	if err != nil {
		httperr.WriteInternal(w, r, "revoke other sessions", err)
		return
	}
	// Recorded even when no session row ended: tokens did.
	keep := sessionHandle(currentID)
	auditBefore := map[string]any{"keep_session_id": keep, "revoked_count": 0}
	auditAfter := map[string]any{"keep_session_id": keep, "revoked_count": n}
	ah := &ProfileHandler{pool: h.pool}
	_ = ah.writeAuditLog(ctx, tenantUUID, userUUID, "session.revoke", auditBefore, auditAfter)
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"revoked_count": n})
}

// refuseKeyToken answers 403 to a token exchanged from an API key: a key is
// not a sign-in, and must not end its owner's. The web sign-in gate refuses it
// first; this holds if the gate's route list and the router drift.
func refuseKeyToken(w http.ResponseWriter, ctx context.Context) bool {
	if claims := jwtmw.FromContext(ctx); claims != nil && claims.APIKey != nil {
		httpresp.WriteError(w, http.StatusForbidden, "a token from an API key cannot end sessions")
		return true
	}
	return false
}

// homeTenant returns the tenant holding userID's row, and ctx for it. The
// sessions are there, whichever tenant the token has been switched to. It
// looks only at tenants the signed token lists, under row-level security, and
// keeps current when none of them has the row.
func (h *SessionsHandler) homeTenant(ctx context.Context, current, userID uuid.UUID) (context.Context, uuid.UUID, error) {
	claims := jwtmw.FromContext(ctx)
	if claims == nil {
		return ctx, current, nil
	}
	for _, t := range append([]uuid.UUID{current}, claims.AvailableTenants...) {
		tctx, err := tenancy.WithTenant(ctx, t.String())
		if err != nil {
			return ctx, current, err
		}
		found, err := h.hasUser(tctx, t, userID)
		if err != nil {
			return ctx, current, err
		}
		if found {
			return tctx, t, nil
		}
	}
	return ctx, current, nil
}

func (h *SessionsHandler) hasUser(ctx context.Context, tenantID, userID uuid.UUID) (bool, error) {
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return false, err
	}
	var found bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE tenant_id = $1 AND id = $2)`,
		tenantID, userID).Scan(&found)
	return found, err
}

// currentSessionID picks the row the request is on: the one the token was
// minted from, else the atlas_session cookie's. The token comes first: it
// names its own sign-in, while the cookie may be left from an earlier one.
func currentSessionID(r *http.Request, rows []sessions.Session) string {
	if claims := jwtmw.FromContext(r.Context()); claims != nil {
		for _, s := range rows {
			if slices.Contains(s.SignIns, claims.SignIn()) {
				return s.ID
			}
		}
	}
	return currentSessionIDFromRequest(r)
}

// currentSessionIDFromRequest reads the slice 034 atlas_session cookie if present.
// Returns "" when the cookie is absent (bearer-only request paths). The empty
// string is a sentinel: ListSessions flags no row as current; RevokeOtherSessions
// revokes ALL the user's sessions (no "keep" target).
func currentSessionIDFromRequest(r *http.Request) string {
	c, err := r.Cookie(sessions.CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}
