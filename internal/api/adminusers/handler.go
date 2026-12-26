// Package adminusers is the HTTP surface for /v1/admin/users (slice 062).
//
// Three routes:
//
//	GET   /v1/admin/users               -- paginated list with roles
//	GET   /v1/admin/users/{id}          -- single-user detail
//	PATCH /v1/admin/users/{id}/roles    -- replace role assignments
//
// All routes require an admin credential (cred.IsAdmin) -- the slice 035
// OPA RBAC middleware also gates the path; this handler is
// defense-in-depth.
//
// Anti-criteria honored (P0):
//
//   - Self-demotion guard: a caller cannot remove their own 'admin' role
//     without an explicit `confirm_self_demotion: true` field in the
//     PATCH body. This prevents the "I lost my own admin" footgun in
//     single-admin deployments.
//   - Role validation: every requested role must be in the canonical set
//     (admin, grc_engineer, control_owner, auditor, viewer) per
//     authz.IsCanonical. Unknown roles return 400 -- the DB CHECK
//     constraint on user_roles.role is a backstop, not the primary gate.
//
// Constitutional invariants honored:
//
//   - Invariant 6 (RLS): all DB access goes through the tenancy-applied
//     transaction; users + user_roles RLS policies fire.
//   - Slice 033 D1: no tenant_id in any request body. The handler reads
//     tenant from the credential, never from the wire.
//   - Slice 035 RBAC: role replacement validates against authz.IsCanonical
//     before writing.
package adminusers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/moduleaccess"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// defaultListLimit / maxListLimit cap GET /v1/admin/users pagination.
const (
	defaultListLimit = 50
	maxListLimit     = 200
)

// Handler owns the user admin routes.
//
//   - pool     : the RLS-bound atlas_app pool. Backs the within-tenant
//     List/Get/PatchRoles (slice 062) and the within-tenant assign/revoke
//     (slice 478).
//   - authPool : the BYPASSRLS atlas_migrate pool (slice 478). Backs the
//     cross-tenant super-admin list/assign/revoke (the target tenant != the
//     actor's session-tenant GUC, so atlas_app RLS would block the write).
//     MAY be nil — cross-tenant operations, and removing the membership of
//     a super_admin grant holder, then return 503; other within-tenant
//     operations continue to work.
type Handler struct {
	pool     *pgxpool.Pool
	authPool *pgxpool.Pool
	creds    CredentialRevoker
	// access is the member module access store (#2172). Nil leaves the
	// module-access routes answering 503 and module_access null.
	access *moduleaccess.Store

	// beforeRevokeCommit, when set, runs in Revoke after the last-admin
	// check passes and before the transaction commits. Nil in production;
	// tests set it (export_test.go) to hold a revoke there (#2261).
	beforeRevokeCommit func()
	// beforeRolesReplace, when set, runs in PatchRoles under the roster lock,
	// before the roles are deleted. Nil in production (#3311).
	beforeRolesReplace func()
}

// CredentialRevoker drops a user's API keys from the in-memory credstore.
// Revoke-membership revokes the keys durably in its transaction and calls
// this after commit (#1915). *credstore.Store satisfies it.
type CredentialRevoker interface {
	RevokeUserInMemory(tenantID, userID string) int
}

// SetCredentialRevoker wires the after-commit in-memory key revocation.
// Returns the handler so it composes with New(...).
func (h *Handler) SetCredentialRevoker(c CredentialRevoker) *Handler {
	h.creds = c
	return h
}

// New constructs a Handler. Backward-compatible with the slice-062 callers;
// wire the BYPASSRLS pool via SetAuthPool (slice 478) for the cross-tenant
// super-admin surface.
func New(pool *pgxpool.Pool) *Handler {
	return &Handler{pool: pool}
}

// --- response shapes ---

// UserResponse is the per-user JSON shape returned by list + get.
type UserResponse struct {
	ID          string     `json:"id"`
	Email       string     `json:"email"`
	DisplayName string     `json:"display_name"`
	Status      string     `json:"status"`
	Roles       []string   `json:"roles"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
	// ModuleAccess is the member's module access (#2172): null for all
	// modules, else the optional-module keys they may work in. It does not
	// apply to admins or auditors.
	ModuleAccess []string `json:"module_access"`
	// HasLocalPassword says a password reset link can be issued (#3226).
	HasLocalPassword bool `json:"has_local_password"`
}

// ListResponse is the GET /v1/admin/users shape.
type ListResponse struct {
	Items      []UserResponse `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// PatchRolesRequest is the PATCH /v1/admin/users/{id}/roles body.
type PatchRolesRequest struct {
	Roles               []string `json:"roles"`
	ConfirmSelfDemotion bool     `json:"confirm_self_demotion,omitempty"`
}

// --- handlers ---

// List handles GET /v1/admin/users.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	cred, _ := authctx.CredentialFromContext(r.Context())
	tenantID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusInternalServerError, "invalid tenant in credential")
		return
	}

	limit := defaultListLimit
	if s := r.URL.Query().Get("limit"); s != "" {
		if n, perr := strconv.Atoi(s); perr == nil && n > 0 {
			if n > maxListLimit {
				n = maxListLimit
			}
			limit = n
		}
	}

	var cursorAfter pgtype.UUID
	if c := r.URL.Query().Get("cursor"); c != "" {
		raw, derr := base64.URLEncoding.DecodeString(c)
		if derr != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		parsed, perr := uuid.Parse(string(raw))
		if perr != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "invalid cursor payload")
			return
		}
		cursorAfter = pgtype.UUID{Bytes: parsed, Valid: true}
	}

	var rows []dbx.ListAdminUsersRow
	err = h.inTx(r.Context(), func(ctx context.Context, q *dbx.Queries) error {
		// Fetch limit+1 to determine whether a next page exists.
		got, qErr := q.ListAdminUsers(ctx, dbx.ListAdminUsersParams{
			TenantID:    pgtype.UUID{Bytes: tenantID, Valid: true},
			Limit:       int32(limit + 1),
			CursorAfter: cursorAfter,
		})
		rows = got
		return qErr
	})
	if err != nil {
		httperr.WriteInternal(w, r, "list users", err)
		return
	}

	items := make([]UserResponse, 0, len(rows))
	var nextCursor string
	if len(rows) > limit {
		last := rows[limit-1]
		nextCursor = base64.URLEncoding.EncodeToString([]byte(uuidFromPgtype(last.ID).String()))
		rows = rows[:limit]
	}
	for _, row := range rows {
		items = append(items, userResponseFromListRow(row))
	}
	if err := h.withModuleAccess(r.Context(), tenantID, items); err != nil {
		httperr.WriteInternal(w, r, "list module access", err)
		return
	}
	if err := h.withLocalPassword(r.Context(), tenantID, items); err != nil {
		httperr.WriteInternal(w, r, "list local passwords", err)
		return
	}

	httpresp.WriteJSON(w, http.StatusOK, ListResponse{Items: items, NextCursor: nextCursor})
}

// Get handles GET /v1/admin/users/{id}.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	cred, _ := authctx.CredentialFromContext(r.Context())
	tenantID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusInternalServerError, "invalid tenant in credential")
		return
	}
	userID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid user id")
		return
	}

	var row dbx.GetAdminUserRow
	err = h.inTx(r.Context(), func(ctx context.Context, q *dbx.Queries) error {
		got, qErr := q.GetAdminUser(ctx, dbx.GetAdminUserParams{
			TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
			ID:       pgtype.UUID{Bytes: userID, Valid: true},
		})
		row = got
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpresp.WriteError(w, http.StatusNotFound, "user not found")
			return
		}
		httperr.WriteInternal(w, r, "get user", err)
		return
	}

	out := []UserResponse{userResponseFromGetRow(row)}
	if err := h.withModuleAccess(r.Context(), tenantID, out); err != nil {
		httperr.WriteInternal(w, r, "get module access", err)
		return
	}
	if err := h.withLocalPassword(r.Context(), tenantID, out); err != nil {
		httperr.WriteInternal(w, r, "get local password", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out[0])
}

// PatchRoles handles PATCH /v1/admin/users/{id}/roles.
//
// Anti-criterion P0: rejects self-demotion from admin without
// confirm_self_demotion: true. The caller's user-id is taken from the
// credential context; the path-param id is the target. When they match
// and 'admin' is being removed, we require explicit confirmation.
func (h *Handler) PatchRoles(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	cred, _ := authctx.CredentialFromContext(r.Context())
	tenantID, err := uuid.Parse(cred.TenantID)
	if err != nil {
		httpresp.WriteError(w, http.StatusInternalServerError, "invalid tenant in credential")
		return
	}
	targetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid user id")
		return
	}

	var req PatchRolesRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// Validate every requested role against authz.IsCanonical.
	seen := make(map[string]struct{}, len(req.Roles))
	for _, role := range req.Roles {
		role = strings.TrimSpace(role)
		if !authz.IsCanonical(authz.Role(role)) {
			httpresp.WriteError(w, http.StatusBadRequest, "unknown role: "+role)
			return
		}
		seen[role] = struct{}{}
	}
	hasAdmin := false
	for r := range seen {
		if r == string(authz.RoleAdmin) {
			hasAdmin = true
		}
	}

	// Self-demotion guard. When the target is the caller and admin is
	// being dropped, require explicit confirmation. The caller resolves
	// through credstore.CallerUserID: a local-login JWT carries
	// "user:<uuid>", which never string-equals the bare target id (#2183).
	if self, isUser := credstore.CallerUserID(cred); isUser && self == targetID && !hasAdmin && !req.ConfirmSelfDemotion {
		httpresp.WriteError(w, http.StatusBadRequest, "self-demotion from admin requires confirm_self_demotion=true")
		return
	}

	actorID := actorFromContext(r.Context())
	var rolesNow []string // held after the save
	changed := false

	// Apply the replacement in one transaction so the user is never
	// briefly role-less mid-edit (RLS-safe: the tx runs under the
	// caller's tenant GUC; user_roles RLS policies fire on every
	// statement).
	err = h.inTx(r.Context(), func(ctx context.Context, q *dbx.Queries) error {
		// #2503: the target must be a member of the caller's tenant. An id
		// from another tenant is a 404, and no orphan user_roles row is
		// written for it.
		held, mErr := q.GetAdminUser(ctx, dbx.GetAdminUserParams{
			TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
			ID:       pgtype.UUID{Bytes: targetID, Valid: true},
		})
		if mErr != nil {
			if errors.Is(mErr, pgx.ErrNoRows) {
				return errTargetNotMember
			}
			return fmt.Errorf("lookup target: %w", mErr)
		}
		// The requested roles a group gave the user when the save began.
		// Read before the roster lock: a group removal can commit while
		// this waits for it.
		fromGroup := make(map[string]bool)
		for _, role := range held.Roles {
			if _, kept := seen[role]; !kept {
				continue
			}
			manual, hErr := q.HasManualRole(ctx, dbx.HasManualRoleParams{
				TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
				UserID:   targetID.String(),
				Role:     role,
			})
			if hErr != nil {
				return fmt.Errorf("check role origin: %w", hErr)
			}
			fromGroup[role] = !manual
		}
		// A replacement that drops admin can strand the tenant; lock the
		// roster first and recount after (#2261).
		guard, gErr := users.LockAdmins(ctx, q, tenantID)
		if gErr != nil {
			return gErr
		}
		if h.beforeRolesReplace != nil {
			h.beforeRolesReplace()
		}
		// Only the difference is written. A role the request keeps stays
		// as it is: a group-derived one is still revoked when the user
		// leaves the group.
		// Non-nil when empty: a NULL Keep would delete nothing.
		keep := slices.AppendSeq(make([]string, 0, len(seen)), maps.Keys(seen))
		slices.Sort(keep)
		removed, dErr := q.DeleteUserRoles(ctx, dbx.DeleteUserRolesParams{
			TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
			UserID:   targetID.String(),
			Keep:     keep,
		})
		if dErr != nil {
			return fmt.Errorf("delete: %w", dErr)
		}
		var added []string
		// Sorted, as the group-role resolver inserts (#3400). The roster
		// lock is what makes the two take turns (#3512).
		for _, role := range keep {
			// Kept rows are left alone. One a group removal has since
			// deleted stays deleted rather than returning as manual.
			if fromGroup[role] {
				continue
			}
			grantedBy := cred.UserID
			if grantedBy == "" {
				grantedBy = cred.ID
			}
			n, iErr := q.InsertUserRole(ctx, dbx.InsertUserRoleParams{
				TenantID:  pgtype.UUID{Bytes: tenantID, Valid: true},
				UserID:    targetID.String(),
				Role:      role,
				GrantedBy: grantedBy,
			})
			if iErr != nil {
				return fmt.Errorf("insert role %s: %w", role, iErr)
			}
			if n > 0 {
				added = append(added, role)
			}
		}
		if cErr := guard.Check(ctx, q); cErr != nil {
			return cErr
		}
		row, aErr := q.GetAdminUser(ctx, dbx.GetAdminUserParams{
			TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
			ID:       pgtype.UUID{Bytes: targetID, Valid: true},
		})
		if aErr != nil {
			return fmt.Errorf("read roles after: %w", aErr)
		}
		after := row.Roles
		slices.Sort(after)
		rolesNow = after
		if len(removed) == 0 && len(added) == 0 {
			return nil
		}
		// before is what is held now, less what this call added, plus what
		// it removed, so a role granted without the roster lock since this
		// transaction began is not reported as this change (#3311).
		before := slices.DeleteFunc(slices.Clone(after), func(role string) bool {
			return slices.Contains(added, role)
		})
		before = append(before, removed...)
		slices.Sort(before)
		changed = true
		return writeRolesReplacedAudit(ctx, q, cred, actorID, tenantID, targetID, before, after)
	})
	if errors.Is(err, errTargetNotMember) {
		httpresp.WriteError(w, http.StatusNotFound, "user not found")
		return
	}
	if errors.Is(err, users.ErrLastAdmin) {
		httpresp.WriteError(w, http.StatusConflict, lastAdminReason)
		return
	}
	if err != nil {
		httperr.WriteInternal(w, r, "patch roles", err)
		return
	}

	if changed {
		h.emitAssignSink(r.Context(), auditActionRolesReplace, assignParams{
			actorID:       actorID,
			sessionTenant: tenantID,
			destTenant:    tenantID,
			roles:         rolesNow,
		}, targetID, "")
	}

	// Return the updated user so the caller doesn't need a follow-up GET.
	var row dbx.GetAdminUserRow
	err = h.inTx(r.Context(), func(ctx context.Context, q *dbx.Queries) error {
		got, qErr := q.GetAdminUser(ctx, dbx.GetAdminUserParams{
			TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
			ID:       pgtype.UUID{Bytes: targetID, Valid: true},
		})
		row = got
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpresp.WriteError(w, http.StatusNotFound, "user not found after role update")
			return
		}
		httperr.WriteInternal(w, r, "refetch user", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, userResponseFromGetRow(row))
}

// writeRolesReplacedAudit records a role replacement in the form assign and
// revoke use, in the transaction that makes it (#3311).
func writeRolesReplacedAudit(ctx context.Context, q *dbx.Queries, cred credstore.Credential, actorID, tenantID, targetID uuid.UUID, before, after []string) error {
	principal := credstore.PrincipalOf(cred)
	if err := q.InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		UserID:   pgtype.UUID{Bytes: actorID, Valid: true},
		Action:   auditActionRolesReplace,
		Before:   mustMarshalJSON(rolesBefore(targetID, before)),
		After: mustMarshalJSON(map[string]any{
			"target_user_id": targetID.String(),
			"dest_tenant_id": tenantID.String(),
			"roles":          nonNil(after),
			"cross_tenant":   false,
		}),
		ActorPrincipal: &principal,
	}); err != nil {
		return fmt.Errorf("insert me_audit_log: %w", err)
	}
	return nil
}

// rolesBefore is the "before" of a role change audit row.
func rolesBefore(targetID uuid.UUID, roles []string) map[string]any {
	return map[string]any{"target_user_id": targetID.String(), "roles": nonNil(roles)}
}

// nonNil records an empty role set as [] rather than null.
func nonNil(roles []string) []string {
	if roles == nil {
		return []string{}
	}
	return roles
}

// --- helpers ---

func (h *Handler) withLocalPassword(ctx context.Context, tenantID uuid.UUID, items []UserResponse) error {
	ids := make([]uuid.UUID, 0, len(items))
	for _, it := range items {
		id, err := uuid.Parse(it.ID)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	has, err := localpassword.NewStore(h.pool, nil, nil).Has(ctx, tenantID, ids)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].HasLocalPassword = has[ids[i]]
	}
	return nil
}

func (h *Handler) inTx(ctx context.Context, fn func(context.Context, *dbx.Queries) error) error {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	q := dbx.New(tx)
	if err := fn(ctx, q); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func userResponseFromListRow(row dbx.ListAdminUsersRow) UserResponse {
	out := UserResponse{
		ID:          uuidFromPgtype(row.ID).String(),
		Email:       row.Email,
		DisplayName: row.DisplayName,
		Status:      row.Status,
		Roles:       row.Roles,
		CreatedAt:   row.CreatedAt.Time,
		UpdatedAt:   row.UpdatedAt.Time,
	}
	if row.LastLoginAt.Valid {
		t := row.LastLoginAt.Time
		out.LastLoginAt = &t
	}
	if out.Roles == nil {
		out.Roles = []string{}
	}
	return out
}

func userResponseFromGetRow(row dbx.GetAdminUserRow) UserResponse {
	out := UserResponse{
		ID:          uuidFromPgtype(row.ID).String(),
		Email:       row.Email,
		DisplayName: row.DisplayName,
		Status:      row.Status,
		Roles:       row.Roles,
		CreatedAt:   row.CreatedAt.Time,
		UpdatedAt:   row.UpdatedAt.Time,
	}
	if row.LastLoginAt.Valid {
		t := row.LastLoginAt.Time
		out.LastLoginAt = &t
	}
	if out.Roles == nil {
		out.Roles = []string{}
	}
	return out
}

func uuidFromPgtype(u pgtype.UUID) uuid.UUID {
	if !u.Valid {
		return uuid.Nil
	}
	return uuid.UUID(u.Bytes)
}

func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "missing credential")
		return false
	}
	// #2503: a tenant admin by its live roles manages its own tenant's
	// users. Every query runs under the caller's tenant RLS, and the
	// cross-tenant assign/revoke paths gate on super_admin before this.
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin credential required")
		return false
	}
	return true
}
