// Slice 108: GET /v1/me + PATCH /v1/me. Profile read/mutate over the slice-034 users
// table. The handler resolves cred.UserID to a real users row when possible; falls
// back to a credential-derived synthetic profile when the credential is a
// bootstrap-admin / API-key holder with no users row backing it (P0-A1: no fabrication
// beyond what tables hold).
package me

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ProfileHandler bundles the GET/PATCH /v1/me routes.
//
// Slice 130: `roles` is a new field on the GET response — the caller's
// canonical user_roles list, sourced via the shared `authz.DBRolesResolver`
// (same path the slice-035 OPA middleware reads). The resolver may be nil
// for unit-test harnesses that bypass authz; the handler then returns an
// empty roles array (fail-closed: the BFF + frontend treat empty-roles as
// "no role beyond what `is_admin` carries").
type ProfileHandler struct {
	users *users.Store
	pool  *pgxpool.Pool
	roles *authz.DBRolesResolver
}

// NewProfile constructs a ProfileHandler.
//
// Slice 130: `rolesResolver` is the shared `authz.DBRolesResolver` whose
// `RolesFor(ctx, tenantID, userID)` returns the caller's `user_roles`
// rows under `tenancy.ApplyTenant`. Pass nil to disable role enumeration
// (test harnesses that don't need it); the handler will then return an
// empty roles array on the wire.
func NewProfile(usersStore *users.Store, pool *pgxpool.Pool, rolesResolver *authz.DBRolesResolver) *ProfileHandler {
	return &ProfileHandler{users: usersStore, pool: pool, roles: rolesResolver}
}

// ----- wire shapes -----

// profileWire is the canonical JSON shape returned by GET /v1/me and PATCH /v1/me.
// Fields are tagged so omitted nullable fields render as null (RFC 8259-compliant).
//
// Slice 130: `roles` carries the caller's canonical `user_roles` list
// (admin / grc_engineer / control_owner / auditor / viewer). The field is
// always present — empty array, not omitted — so the BFF + frontend can
// rely on it without a nil-vs-missing branch. The set is additive to the
// existing `is_admin` / `owner_roles` fields; consumers that only read
// `is_admin` continue to work unchanged.
type profileWire struct {
	UserID      string   `json:"user_id"`
	TenantID    string   `json:"tenant_id"`
	DisplayName string   `json:"display_name"`
	Email       string   `json:"email"`
	IdpSubject  string   `json:"idp_subject"`
	TenantRole  string   `json:"tenant_role"`
	TimeZone    *string  `json:"time_zone"`
	Theme       *string  `json:"theme"`
	IsAdmin     bool     `json:"is_admin"`
	OwnerRoles  []string `json:"owner_roles"`
	Roles       []string `json:"roles"`
	// IsTenantAdmin and IsApprover are authz.IsTenantAdmin and
	// authz.IsTenantApprover (#2428): the flags, or the live tenant admin
	// (and, for approver, grc_engineer) role. The web shows an approve
	// button on whichever matches the role set OPA admits on that resource
	// (action-plan Verify: is_tenant_admin). is_admin stays the super-admin
	// bit that gates /admin (#2216 D2).
	IsTenantAdmin bool `json:"is_tenant_admin"`
	IsApprover    bool `json:"is_approver"`
	// HasTenantRole is authz.HasTenantRole over the live roles in Roles
	// (#2494): false for a signed-in user with no role in this tenant who
	// is not a super-admin. The web shell shows a "no role" page on false.
	HasTenantRole bool `json:"has_tenant_role"`
	// HasLocalPassword is true when the caller holds a local password and so
	// can change it (#3226). False for an SSO-only account and a credential.
	HasLocalPassword bool `json:"has_local_password"`
}

// patchProfileRequest is the wire shape of PATCH /v1/me. Pointer fields encode the
// "field absent from JSON" vs "field set to empty string" distinction so the merge
// semantic is honest: a missing field = leave unchanged, a present empty field = clear.
type patchProfileRequest struct {
	DisplayName *string `json:"display_name,omitempty"`
	TimeZone    *string `json:"time_zone,omitempty"`
	Theme       *string `json:"theme,omitempty"`
}

// validThemes is what PATCH /v1/me accepts for theme (#2142). It mirrors the
// users_theme_check constraint in migrations/sql/20261117000000_users_theme.sql,
// whose extra empty-string value means "never chosen" and cannot be written back.
var validThemes = map[string]bool{"system": true, "light": true, "dark": true}

// ----- handlers -----

// GetMe handles GET /v1/me. Returns the caller's profile derived from cred + users
// row. When the credential is not backed by a real users row (bootstrap admin /
// API-key with NULL issued_by), returns a synthetic profile carrying only what the
// credential knows. No IdP roundtrip (P0-A3).
//
// Slice 130: the response additionally carries the caller's `roles` list — the
// canonical user_roles rows under the tenant's RLS context. Fetched via the
// shared `authz.DBRolesResolver` (the same path the slice-035 OPA middleware
// uses). Bootstrap-admin / API-key callers with no users row get an empty
// `roles` array; their authorization continues to ride on `is_admin` +
// `owner_roles`.
func (h *ProfileHandler) GetMe(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	wire, err := h.buildProfile(ctx, cred)
	if err != nil {
		httperr.WriteInternal(w, r, "get profile", err)
		return
	}
	roles, rerr := h.resolveRoles(ctx, cred)
	if rerr != nil {
		httperr.WriteInternal(w, r, "resolve roles", rerr)
		return
	}
	if userID, isUser := credstore.CallerUserID(cred); isUser && h.pool != nil {
		if tenantID, perr := uuid.Parse(cred.TenantID); perr == nil {
			has, herr := localpassword.NewStore(h.pool, nil, nil).Has(ctx, tenantID, []uuid.UUID{userID})
			if herr != nil {
				httperr.WriteInternal(w, r, "read local password", herr)
				return
			}
			wire.HasLocalPassword = has[userID]
		}
	}
	wire.Roles = roles
	wire.HasTenantRole = authz.HasTenantRole(cred, roles)
	httpresp.WriteJSON(w, http.StatusOK, wire)
}

// PatchMe handles PATCH /v1/me. Accepts display_name, time_zone and theme (all optional);
// other fields are read-only and rejected silently (not echoed back). Writes a
// me_audit_log entry when the diff is non-empty.
func (h *ProfileHandler) PatchMe(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	userUUID, ok := credstore.CallerUserID(cred)
	if !ok {
		// API-key / bootstrap credentials with no users row cannot PATCH a
		// profile they don't have. Honest 404.
		httpresp.WriteError(w, http.StatusNotFound, "no profile for this credential")
		return
	}
	tenantUUID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context invalid")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8*1024))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body too large or unreadable")
		return
	}
	var req patchProfileRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if req.TimeZone != nil && *req.TimeZone != "" {
		if _, err := time.LoadLocation(*req.TimeZone); err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "time_zone must be a valid IANA timezone (e.g. America/Los_Angeles)")
			return
		}
	}
	if req.Theme != nil && !validThemes[*req.Theme] {
		httpresp.WriteError(w, http.StatusBadRequest, "theme must be one of system, light, dark")
		return
	}
	// Load current profile to compute diff.
	current, err := h.users.GetByID(ctx, tenantUUID, userUUID)
	if err != nil {
		if errors.Is(err, users.ErrNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "user not found")
			return
		}
		httperr.WriteInternal(w, r, "load profile", err)
		return
	}
	newDisplay := current.DisplayName
	if req.DisplayName != nil {
		newDisplay = *req.DisplayName
	}
	newTZ := current.TimeZone
	if req.TimeZone != nil {
		newTZ = *req.TimeZone
	}
	newTheme := current.Theme
	if req.Theme != nil {
		newTheme = *req.Theme
	}
	// Empty-diff path: skip the UPDATE + skip the audit-log INSERT (ISC-A5).
	if newDisplay == current.DisplayName && newTZ == current.TimeZone && newTheme == current.Theme {
		wire := profileWireFrom(current, cred)
		roles, rerr := h.resolveRoles(ctx, cred)
		if rerr != nil {
			httperr.WriteInternal(w, r, "resolve roles", rerr)
			return
		}
		wire.Roles = roles
		wire.HasTenantRole = authz.HasTenantRole(cred, roles)
		httpresp.WriteJSON(w, http.StatusOK, wire)
		return
	}
	updated, err := h.users.UpdateProfile(ctx, users.UpdateProfileInput{
		TenantID:    tenantUUID,
		ID:          userUUID,
		DisplayName: newDisplay,
		TimeZone:    newTZ,
		Theme:       newTheme,
	})
	if err != nil {
		httperr.WriteInternal(w, r, "update profile", err)
		return
	}
	// Audit-log entry. Failure here is logged but NOT fatal to the PATCH — the
	// user's PATCH already succeeded; a missing audit row is recoverable via
	// later observation of the data state. We deliberately do not roll back the
	// UPDATE on audit-log failure (would create a worse failure mode where the
	// user thinks the PATCH failed when in fact only the audit row failed).
	before := map[string]any{"display_name": current.DisplayName, "time_zone": current.TimeZone, "theme": current.Theme}
	after := map[string]any{"display_name": updated.DisplayName, "time_zone": updated.TimeZone, "theme": updated.Theme}
	_ = h.writeAuditLog(ctx, tenantUUID, userUUID, "profile.update", before, after)
	wire := profileWireFrom(updated, cred)
	roles, rerr := h.resolveRoles(ctx, cred)
	if rerr != nil {
		httperr.WriteInternal(w, r, "resolve roles", rerr)
		return
	}
	wire.Roles = roles
	wire.HasTenantRole = authz.HasTenantRole(cred, roles)
	httpresp.WriteJSON(w, http.StatusOK, wire)
}

// resolveRoles fetches the caller's canonical user_roles list via the shared
// `authz.DBRolesResolver`. Returns an empty non-nil slice when:
//
//   - the handler was constructed without a resolver (unit-test bypass), or
//   - the credential carries no UserID (rare misconfig), or
//   - the resolver returns zero rows (the common case for bootstrap-admin /
//     API-key credentials with no matching users row).
//
// The non-nil empty slice is load-bearing — the JSON wire shape promises
// `"roles": []` (never `null`) so the BFF + frontend can rely on it without
// a nil-check. P0-A3: fail-closed posture; never infer roles from
// `cred.IsAdmin` or `cred.OwnerRoles`.
func (h *ProfileHandler) resolveRoles(ctx context.Context, cred credstore.Credential) ([]string, error) {
	out := []string{}
	if h.roles == nil || cred.UserID == "" || cred.TenantID == "" {
		return out, nil
	}
	rows, err := h.roles.RolesFor(ctx, cred.TenantID, rolesKey(cred))
	if err != nil {
		return nil, err
	}
	for _, r := range authz.CapRoles(cred, rows) {
		out = append(out, string(r))
	}
	return out, nil
}

// rolesKey is the user_roles.user_id to look the caller up under. A JWT
// session (password or OIDC sign-in, PKCE, device grant) carries the subject
// "user:<uuid>" while user_roles stores the bare uuid, so a user caller is
// keyed by credstore.CallerUserID (#2216). A principal that names no user
// (API key, bootstrap admin, machine token) keeps its raw UserID, which is
// what the lookup used before.
func rolesKey(cred credstore.Credential) string {
	if u, ok := credstore.CallerUserID(cred); ok {
		return u.String()
	}
	return cred.UserID
}

// buildProfile resolves the caller's identity into the wire shape. When the
// credential's UserID parses as a UUID AND a users row exists, returns the real
// profile. Otherwise returns the credential-derived synthetic profile (P0-A1: no
// fabrication beyond what the credential carries).
func (h *ProfileHandler) buildProfile(ctx context.Context, cred credstore.Credential) (profileWire, error) {
	role := "user"
	if cred.IsAdmin {
		role = "admin"
	}
	if u, ok := credstore.CallerUserID(cred); ok {
		tenantUUID, terr := uuid.Parse(cred.TenantID)
		if terr == nil {
			usr, uerr := h.users.GetByID(ctx, tenantUUID, u)
			if uerr == nil {
				return profileWireFrom(usr, cred), nil
			}
			if !errors.Is(uerr, users.ErrNotFound) {
				return profileWire{}, uerr
			}
			// users row missing — fall through to synthetic.
		}
	}
	// Synthetic profile for bootstrap/API-key credentials with no users row.
	var tz *string // nil = null on wire
	return profileWire{
		UserID:        cred.UserID,
		TenantID:      cred.TenantID,
		DisplayName:   "API key " + cred.Last4,
		Email:         "",
		IdpSubject:    "",
		TenantRole:    role,
		TimeZone:      tz,
		Theme:         nil, // no users row: nowhere to store a choice
		IsAdmin:       cred.IsAdmin,
		IsTenantAdmin: authz.IsTenantAdmin(cred),
		IsApprover:    authz.IsTenantApprover(cred),
		OwnerRoles:    append([]string(nil), cred.OwnerRoles...),
	}, nil
}

func profileWireFrom(u users.User, cred credstore.Credential) profileWire {
	role := "user"
	if cred.IsAdmin {
		role = "admin"
	}
	var tz *string
	if u.TimeZone != "" {
		v := u.TimeZone
		tz = &v
	}
	return profileWire{
		UserID:        u.ID.String(),
		TenantID:      u.TenantID.String(),
		DisplayName:   u.DisplayName,
		Email:         u.Email,
		IdpSubject:    u.IdpSubject,
		TenantRole:    role,
		TimeZone:      tz,
		Theme:         storedTheme(u.Theme),
		IsAdmin:       cred.IsAdmin,
		IsTenantAdmin: authz.IsTenantAdmin(cred),
		IsApprover:    authz.IsTenantApprover(cred),
		OwnerRoles:    append([]string(nil), cred.OwnerRoles...),
	}
}

// storedTheme maps the users.theme column to the wire: nil when the user has
// never chosen (the empty string), so the browser keeps its cached choice rather than having
// one invented for it (P0-A1).
func storedTheme(t string) *string {
	if !validThemes[t] {
		return nil
	}
	return &t
}

// writeAuditLog is the shared me_audit_log INSERT primitive used by every PATCH +
// DELETE handler in this package. before / after are JSON-encoded; nil maps are
// stored as {}.
func (h *ProfileHandler) writeAuditLog(ctx context.Context, tenantID, userID uuid.UUID, action string, before, after map[string]any) error {
	if before == nil {
		before = map[string]any{}
	}
	if after == nil {
		after = map[string]any{}
	}
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		return fmt.Errorf("marshal before: %w", err)
	}
	afterJSON, err := json.Marshal(after)
	if err != nil {
		return fmt.Errorf("marshal after: %w", err)
	}
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	q := dbx.New(tx)
	if err := q.InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		UserID:   pgtype.UUID{Bytes: userID, Valid: true},
		Action:   action,
		Before:   beforeJSON,
		After:    afterJSON,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	// Slice 126: fan out to the external sink. Sink RowID is a fresh
	// UUID — the in-app row id is gen_random_uuid() at the DB layer and
	// not surfaced from the InsertMeAuditLog :exec query.
	sinkPayload, _ := json.Marshal(map[string]any{
		"before": json.RawMessage(beforeJSON),
		"after":  json.RawMessage(afterJSON),
	})
	sink.EmitDefault(ctx, unifiedlog.Entry{
		OccurredAt:    time.Now().UTC(),
		ActorID:       userID.String(),
		TenantID:      tenantID,
		Kind:          unifiedlog.KindMe,
		TargetType:    "user",
		TargetID:      userID.String(),
		Action:        action,
		RowID:         uuid.New(),
		SubjectModule: unifiedlog.SubjectModuleCore,
		PayloadJSON:   sinkPayload,
	})
	return nil
}

// Note on package-shared helpers (authnContext, writeError, writeJSON,
// writeServerErr): live in audit_period.go. Adding a third handler file means we
// could refactor them into a shared helpers.go, but a third caller of an
// already-duplicated helper is the canonical "rule of three" boundary — defer
// the extract until the fourth handler lands.
var _ = authctx.WithCredential
