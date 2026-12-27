// Package adminsuperadmins serves the slice-142 super_admin management
// HTTP surface.
//
// Three routes:
//
//	GET    /v1/admin/super-admins              -- list every super_admin row and recently ended grants
//	POST   /v1/admin/super-admins              -- grant super_admin (super_admin-gated)
//	DELETE /v1/admin/super-admins/{user_id}    -- demote super_admin (super_admin-gated)
//
// Authority gate: super_admin only (slice 142 P0). The handler reads
// `jwtmw.FromContext().SuperAdmin` as the load-bearing check; the
// slice-035 OPA middleware via internal/authz/rego_bundle/super_admin.rego is the
// second leg.
//
// LOAD-BEARING DESIGN: last-super_admin safety rail. The DELETE handler
// wraps the demote in a single transaction that:
//
//  1. Acquires the advisorylock.SuperAdminDemote transaction lock
//     (superadmin.Lock), which serialises it against every other change to
//     which accounts hold a usable grant. Advisory locks were chosen over
//     `SELECT ... FOR UPDATE` because atlas_app lacks the Postgres UPDATE
//     privilege required for row-level locking on super_admins (the table is
//     functionally append+delete only). See decisions log D1.
//  2. Returns 409 Conflict unless a grant other than the target's sits on an
//     account that can sign in (superadmin.OtherUsable).
//  3. DELETEs the target row.
//  4. INSERTs a super_admin_audit_log row.
//  5. INSERTs a me_audit_log row tagged with the actor's session tenant.
//  6. Commits — the advisory lock is auto-released.
//
// Anti-criteria honored (P0-SA-*):
//
//   - P0-SA-1: last-super_admin safety rail (above).
//   - P0-SA-2: grant + demote each write super_admin_audit_log AND
//     me_audit_log SAME-TRANSACTION; no out-of-band writes.
//   - P0-SA-3: NO super_admin self-add to user_tenants. The grant
//     handler does NOT touch user_tenants; the granted identity must
//     already have a user_roles row in some tenant via the standard
//     /v1/admin/users surface (slice 062) to acquire tenant-write
//     authority. Super_admin alone does NOT confer tenant write.
//   - P0-SA-4: NO `expires_at` parameter on POST. v1 is permanent
//     grants only.
//   - P0-SA-5: NO vendor-prefixed test fixture tokens.
package adminsuperadmins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const (
	// auditActionGrant is the me_audit_log.action + the
	// super_admin_audit_log.action value written on a successful grant.
	// CHECK constraints on both tables admit this value (migration
	// 20260521030000_super_admins_full.sql).
	auditActionGrant = "super_admin_grant"

	// auditActionRevoke is the me_audit_log.action +
	// super_admin_audit_log.action value written on a successful demote.
	auditActionRevoke = "super_admin_revoke"

	// grantViaManual is the super_admins.granted_via value for runtime
	// grants. Slice 142 migration extends the CHECK constraint to admit
	// this value (alongside slice 198's 'bootstrap_first_install').
	grantViaManual = "manual_grant"

	// pgUniqueViolation is the SQLSTATE for unique_violation. Returned
	// when a grant targets an already-super_admin (already in the
	// table).
	pgUniqueViolation = "23505"

	// The `cause` values a super_admin_revoke row can carry. Demote writes
	// causeDemoted; the other two are written where a membership is removed
	// (adminusers) and where SCIM reactivates an account (scim).
	causeDemoted            = "demoted"
	causeMembershipRemoved  = "membership_removed"
	causeAccountReactivated = "account_reactivated"

	// endedLimit caps the ended grants List returns, newest first.
	endedLimit = 50
)

// Handler bundles the slice-142 routes.
type Handler struct {
	pool *pgxpool.Pool
	// authPool is the BYPASSRLS `atlas_migrate` pool (optional, #2385).
	// List reads super admins' names from it: a super admin's users row
	// lives in their own tenant, which the session tenant's RLS hides.
	authPool *pgxpool.Pool
}

// New constructs a Handler over a *pgxpool.Pool. The handler uses the
// RLS-bound `atlas_app` pool — super_admins itself is NOT under RLS
// (slice 198 D3), but the parallel me_audit_log write needs the tenant
// GUC. Single pool keeps the transaction surface simple.
func New(pool *pgxpool.Pool) *Handler {
	return &Handler{pool: pool}
}

// SetAuthPool wires the BYPASSRLS pool List uses to name super admins
// outside the session tenant (#2385), and Grant and Demote check accounts
// there. Nil keeps the session-tenant-only names and answers 503 to both
// writes. Returns the handler so it composes with New(...).
func (h *Handler) SetAuthPool(p *pgxpool.Pool) *Handler {
	h.authPool = p
	return h
}

// --- wire types ---

// superAdminWire is the JSON shape of one super_admin row.
type superAdminWire struct {
	UserID      string    `json:"user_id"`
	GrantedAt   time.Time `json:"granted_at"`
	GrantedVia  string    `json:"granted_via"`
	DisplayName *string   `json:"display_name,omitempty"`
	Email       *string   `json:"email,omitempty"`
	// CanSignIn is set by List when there is an auth pool to read it with.
	CanSignIn *bool `json:"can_sign_in,omitempty"`
}

// endedWire is one ended grant, read from super_admin_audit_log. It names the
// person whose grant ended. Who ended it, their organisation and any email are
// left out because the list does not need them.
type endedWire struct {
	ID          string    `json:"id"`
	UserID      string    `json:"user_id"`
	EndedAt     time.Time `json:"ended_at"`
	DisplayName string    `json:"display_name,omitempty"`
	// Cause is absent when the row records none.
	Cause string `json:"cause,omitempty"`
}

// listResponse is GET /v1/admin/super-admins.
type listResponse struct {
	Items []superAdminWire `json:"items"`
	// Ended is null when the ended grants could not be read.
	Ended []endedWire `json:"ended"`
}

// grantRequest is POST /v1/admin/super-admins.
type grantRequest struct {
	UserID string `json:"user_id"`
}

// --- handlers ---

// List handles GET /v1/admin/super-admins.
//
// Returns every super_admin row, joined LEFT to users (under the
// caller's session tenant) so the display_name + email render on the
// management page. A row whose users row is in another tenant is named
// from that tenant through the BYPASSRLS authPool when it is wired
// (#2385), by display_name only (#2684: its email is never sent);
// without it the display fields are `null`.
//
// `ended` holds the last endedLimit ended grants (#3530). Failing to read them
// is logged and does not fail the request: the holders, and Demote on them,
// matter more.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	if !requireSuperAdmin(w, r) {
		return
	}

	type row struct {
		UserID      uuid.UUID
		GrantedAt   time.Time
		GrantedVia  string
		DisplayName *string
		Email       *string
	}

	var rows []row
	err := h.inTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		// LEFT JOIN against users under the session tenant's RLS — the
		// users.* columns are NULL when no users row matches under
		// that tenant's RLS policy. That's the expected case for a
		// super_admin whose primary tenant ≠ the session tenant.
		// ORDER BY granted_at ASC mirrors the slice-198 bootstrap
		// expectation that the first-installer appears first.
		queryRows, qErr := tx.Query(ctx, `
			SELECT sa.user_id, sa.granted_at, sa.granted_via,
			       u.display_name, u.email
			FROM super_admins sa
			LEFT JOIN users u ON u.id = sa.user_id
			ORDER BY sa.granted_at ASC, sa.user_id ASC
		`)
		if qErr != nil {
			return fmt.Errorf("query super_admins: %w", qErr)
		}
		defer queryRows.Close()
		for queryRows.Next() {
			var rr row
			if scanErr := queryRows.Scan(&rr.UserID, &rr.GrantedAt, &rr.GrantedVia, &rr.DisplayName, &rr.Email); scanErr != nil {
				return fmt.Errorf("scan super_admin row: %w", scanErr)
			}
			rows = append(rows, rr)
		}
		return queryRows.Err()
	})
	if err != nil {
		httperr.WriteInternal(w, r, "list super_admins", err)
		return
	}

	// #2385: a row the session tenant cannot name is named from the
	// super admin's own tenant. The read is bounded to the super_admins
	// user IDs. #2684: only a name crosses the tenant boundary, never the
	// email; a blank display name falls back to the email's local part
	// here, on the server, so the address is not on the wire.
	if h.authPool != nil {
		var unnamed []uuid.UUID
		for _, rr := range rows {
			if rr.DisplayName == nil && rr.Email == nil {
				unnamed = append(unnamed, rr.UserID)
			}
		}
		if len(unnamed) > 0 {
			names, nErr := h.crossTenantNames(r.Context(), unnamed)
			if nErr != nil {
				httperr.WriteInternal(w, r, "name super_admins", nErr)
				return
			}
			for i := range rows {
				if n, ok := names[rows[i].UserID]; ok {
					if name := crossTenantDisplayName(n); name != "" {
						rows[i].DisplayName = &name
					}
				}
			}
		}
	}

	// Which holders can sign in, in whatever tenant: the page offers Demote
	// by the rule Demote applies.
	var usable map[uuid.UUID]bool
	if h.authPool != nil {
		ids := make([]uuid.UUID, 0, len(rows))
		for _, rr := range rows {
			ids = append(ids, rr.UserID)
		}
		if usable, err = h.usableAccounts(r.Context(), ids); err != nil {
			httperr.WriteInternal(w, r, "read super_admin accounts", err)
			return
		}
	}

	items := make([]superAdminWire, 0, len(rows))
	for _, rr := range rows {
		items = append(items, superAdminWire{
			UserID:      rr.UserID.String(),
			GrantedAt:   rr.GrantedAt,
			GrantedVia:  rr.GrantedVia,
			DisplayName: rr.DisplayName,
			Email:       rr.Email,
		})
		if usable != nil {
			can := usable[rr.UserID]
			items[len(items)-1].CanSignIn = &can
		}
	}
	ended, err := h.endedGrants(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "adminsuperadmins: list ended grants", "error", err)
		ended = nil
	}
	httpresp.WriteJSON(w, http.StatusOK, listResponse{Items: items, Ended: ended})
}

// endedGrants reads the newest ended grants. Each is named as List names a
// super_admin from another tenant, by display name only; one whose account is
// gone, or cannot be read, has no name.
func (h *Handler) endedGrants(ctx context.Context) ([]endedWire, error) {
	ended := []endedWire{}
	names := map[uuid.UUID]userName{}
	var unnamed []uuid.UUID
	err := h.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT l.audit_id, l.target_user_id, l.occurred_at,
			       COALESCE(l.payload_json->>'cause', ''),
			       u.display_name, u.email
			FROM super_admin_audit_log l
			LEFT JOIN users u ON u.id = l.target_user_id
			WHERE l.action = $1
			ORDER BY l.occurred_at DESC, l.audit_id DESC
			LIMIT $2
		`, auditActionRevoke, endedLimit)
		if err != nil {
			return fmt.Errorf("query super_admin_audit_log: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, target uuid.UUID
			var at time.Time
			var cause string
			var displayName, email *string
			if err := rows.Scan(&id, &target, &at, &cause, &displayName, &email); err != nil {
				return fmt.Errorf("scan ended grant: %w", err)
			}
			switch cause {
			case causeDemoted, causeMembershipRemoved, causeAccountReactivated:
			default:
				cause = ""
			}
			if displayName != nil && email != nil {
				names[target] = userName{displayName: *displayName, email: *email}
			} else {
				unnamed = append(unnamed, target)
			}
			ended = append(ended, endedWire{ID: id.String(), UserID: target.String(), EndedAt: at, Cause: cause})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if h.authPool != nil && len(unnamed) > 0 {
		others, err := h.crossTenantNames(ctx, unnamed)
		if err != nil {
			return nil, fmt.Errorf("name ended grants: %w", err)
		}
		for id, n := range others {
			names[id] = n
		}
	}
	for i := range ended {
		if n, ok := names[uuid.MustParse(ended[i].UserID)]; ok {
			ended[i].DisplayName = crossTenantDisplayName(n)
		}
	}
	return ended, nil
}

// Grant handles POST /v1/admin/super-admins.
//
// Body: {"user_id": "<uuid>"}. Idempotent — re-granting an already-
// super_admin returns 200 with the existing row (no duplicate audit-
// log write).
//
// A new grant is refused with 409 while localpassword.SetByLink holds for the
// person (#3377).
func (h *Handler) Grant(w http.ResponseWriter, r *http.Request) {
	if !requireSuperAdmin(w, r) {
		return
	}

	var req grantRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	targetID, err := uuid.Parse(strings.TrimSpace(req.UserID))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "user_id must be a UUID")
		return
	}

	actorID := actorFromContext(r.Context())
	if actorID == uuid.Nil {
		// The super_admin gate guarantees a JWT context with a real
		// subject — falling through here indicates a programmer error
		// (missing test-mode subject, broken middleware chain).
		httpresp.WriteError(w, http.StatusInternalServerError, "actor user_id not on context")
		return
	}
	actorTenantID, terr := actorTenantFromContext(r.Context())
	if terr != nil {
		httperr.WriteInternal(w, r, "adminsuperadmins", terr)
		return
	}

	var (
		grantedRow superAdminWire
		idempotent bool
	)
	// The target's row may be in any tenant; take the connection that can
	// see it before locking anything.
	conn, ok := h.acquireAuthConn(w, r)
	if !ok {
		return
	}
	defer conn.Release()

	var refused error
	err = h.inTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		// Before superadmin.Lock: a link's redemption takes only this one.
		if lErr := localpassword.LockAgainstGrants(ctx, tx); lErr != nil {
			return lErr
		}
		// The lock a demote or a deactivation takes, so the account cannot
		// stop being usable between the check and the insert.
		if lErr := superadmin.Lock(ctx, tx); lErr != nil {
			return lErr
		}
		var status string
		var active bool
		switch qErr := conn.QueryRow(ctx,
			`SELECT status, active FROM users WHERE id = $1`, targetID,
		).Scan(&status, &active); {
		case errors.Is(qErr, pgx.ErrNoRows):
			refused = errNoSuchAccount
			return nil
		case qErr != nil:
			return fmt.Errorf("read target account: %w", qErr)
		case !users.SignInAllowed(status, active):
			refused = errAccountUnusable
			return nil
		}

		// A grant already held stays the no-op it was.
		var held bool
		if qErr := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM super_admins WHERE user_id = $1)`, targetID,
		).Scan(&held); qErr != nil {
			return fmt.Errorf("check super_admin exists: %w", qErr)
		}
		if !held {
			own, other, qErr := localpassword.SetByLink(ctx, conn, targetID)
			if qErr != nil {
				return qErr
			}
			switch {
			case own:
				refused = errOwnPasswordSetByLink
				return nil
			case other:
				refused = errOtherPasswordSetByLink
				return nil
			}
		}

		// INSERT with ON CONFLICT DO NOTHING — idempotent re-grant.
		// We then RETURNING the row if inserted; on conflict the row
		// is unchanged + RETURNING is empty, so we re-SELECT.
		var grantedAt time.Time
		var grantedVia string
		insErr := tx.QueryRow(ctx,
			`INSERT INTO super_admins (user_id, granted_via)
			 VALUES ($1, $2)
			 ON CONFLICT (user_id) DO NOTHING
			 RETURNING granted_at, granted_via`,
			targetID, grantViaManual,
		).Scan(&grantedAt, &grantedVia)

		switch {
		case errors.Is(insErr, pgx.ErrNoRows):
			// Conflict path — already a super_admin. Read the existing
			// row + mark idempotent so we skip the audit-log writes.
			idempotent = true
			selErr := tx.QueryRow(ctx,
				`SELECT granted_at, granted_via FROM super_admins WHERE user_id = $1`,
				targetID,
			).Scan(&grantedAt, &grantedVia)
			if selErr != nil {
				return fmt.Errorf("select existing super_admin: %w", selErr)
			}
		case insErr != nil:
			var pgErr *pgconn.PgError
			if errors.As(insErr, &pgErr) && pgErr.Code == pgUniqueViolation {
				idempotent = true
				selErr := tx.QueryRow(ctx,
					`SELECT granted_at, granted_via FROM super_admins WHERE user_id = $1`,
					targetID,
				).Scan(&grantedAt, &grantedVia)
				if selErr != nil {
					return fmt.Errorf("select existing super_admin: %w", selErr)
				}
			} else {
				return fmt.Errorf("insert super_admin: %w", insErr)
			}
		}

		grantedRow = superAdminWire{
			UserID:     targetID.String(),
			GrantedAt:  grantedAt,
			GrantedVia: grantedVia,
		}

		// Skip audit-log writes on the idempotent re-grant — the
		// original grant already wrote them. P0-SA-2 still holds: the
		// non-idempotent path always writes both rows.
		if idempotent {
			return nil
		}

		// 1. super_admin_audit_log (platform-global forensic record).
		payload := mustMarshal(map[string]any{
			"granted_via": grantViaManual,
		})
		if _, err := tx.Exec(ctx,
			`INSERT INTO super_admin_audit_log
			 (action, target_user_id, actor_user_id, actor_tenant_id, payload_json)
			 VALUES ($1, $2, $3, $4, $5)`,
			auditActionGrant, targetID, actorID, actorTenantID, payload,
		); err != nil {
			return fmt.Errorf("insert super_admin_audit_log: %w", err)
		}

		// 2. me_audit_log (tenant-scoped; flows through slice-124
		//    unified aggregator via the existing kind='me' branch).
		beforeBlob := mustMarshal(map[string]any{})
		afterBlob := mustMarshal(map[string]any{
			"target_user_id": targetID.String(),
			"granted_via":    grantViaManual,
		})
		if err := dbx.New(tx).InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
			TenantID: pgtype.UUID{Bytes: actorTenantID, Valid: true},
			UserID:   pgtype.UUID{Bytes: actorID, Valid: true},
			Action:   auditActionGrant,
			Before:   beforeBlob,
			After:    afterBlob,
		}); err != nil {
			return fmt.Errorf("insert me_audit_log: %w", err)
		}
		return nil
	})
	if err != nil {
		httperr.WriteInternal(w, r, "grant super_admin", err)
		return
	}
	if errors.Is(refused, errNoSuchAccount) {
		httpresp.WriteError(w, http.StatusNotFound, refused.Error())
		return
	}
	if refused != nil {
		httpresp.WriteError(w, http.StatusConflict, refused.Error())
		return
	}

	// External audit sink fanout (slice 126). Skipped on idempotent
	// re-grant — that path produces no new event.
	if !idempotent {
		sinkPayload := mustMarshal(map[string]any{
			"target_user_id": targetID.String(),
			"granted_via":    grantViaManual,
		})
		sink.EmitDefault(r.Context(), unifiedlog.Entry{
			OccurredAt:    time.Now().UTC(),
			ActorID:       actorID.String(),
			TenantID:      actorTenantID,
			Kind:          unifiedlog.KindMe,
			TargetType:    "super_admin",
			TargetID:      targetID.String(),
			Action:        auditActionGrant,
			RowID:         uuid.New(),
			SubjectModule: unifiedlog.SubjectModuleCore,
			PayloadJSON:   sinkPayload,
		})
	}

	httpresp.WriteJSON(w, http.StatusOK, grantedRow)
}

// Demote handles DELETE /v1/admin/super-admins/{user_id}.
//
// Implements the LOAD-BEARING last-super_admin safety rail (P0-SA-1):
//
//  1. Takes the SuperAdminDemote advisory lock.
//  2. If no other grant sits on an account that can sign in → 409 Conflict.
//  3. DELETE the target row.
//  4. INSERT super_admin_audit_log row.
//  5. INSERT me_audit_log row.
//  6. Commit.
//
// 404 if the target user_id is not in super_admins.
func (h *Handler) Demote(w http.ResponseWriter, r *http.Request) {
	if !requireSuperAdmin(w, r) {
		return
	}

	targetID, err := uuid.Parse(strings.TrimSpace(chi.URLParam(r, "user_id")))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "user_id must be a UUID")
		return
	}

	actorID := actorFromContext(r.Context())
	if actorID == uuid.Nil {
		httpresp.WriteError(w, http.StatusInternalServerError, "actor user_id not on context")
		return
	}
	actorTenantID, terr := actorTenantFromContext(r.Context())
	if terr != nil {
		httperr.WriteInternal(w, r, "adminsuperadmins", terr)
		return
	}

	type result struct {
		notFound     bool
		lastStanding bool
	}
	var res result
	conn, ok := h.acquireAuthConn(w, r)
	if !ok {
		return
	}
	defer conn.Release()

	err = h.inTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		// LOAD-BEARING: serialise concurrent demotes, and anything else that
		// changes which grants are usable, under one advisory lock (#2273).
		// The table-row alternative `SELECT ... FOR UPDATE` requires UPDATE
		// privilege on super_admins, which atlas_app intentionally does NOT
		// hold.
		if lErr := superadmin.Lock(ctx, tx); lErr != nil {
			return lErr
		}

		var exists bool
		if xErr := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM super_admins WHERE user_id = $1)`,
			targetID,
		).Scan(&exists); xErr != nil {
			return fmt.Errorf("check super_admin exists: %w", xErr)
		}
		if !exists {
			res.notFound = true
			return nil
		}

		// Last-super_admin guard: another grant must sit on an account that
		// can sign in, in whatever tenant.
		another, cErr := superadmin.OtherUsable(ctx, conn, targetID)
		if cErr != nil {
			return cErr
		}
		if !another {
			res.lastStanding = true
			return nil
		}

		// DELETE the target row.
		if _, dErr := tx.Exec(ctx,
			`DELETE FROM super_admins WHERE user_id = $1`,
			targetID,
		); dErr != nil {
			return fmt.Errorf("delete super_admin: %w", dErr)
		}

		// super_admin_audit_log row.
		payload := mustMarshal(map[string]any{"cause": causeDemoted})
		if _, aErr := tx.Exec(ctx,
			`INSERT INTO super_admin_audit_log
			 (action, target_user_id, actor_user_id, actor_tenant_id, payload_json)
			 VALUES ($1, $2, $3, $4, $5)`,
			auditActionRevoke, targetID, actorID, actorTenantID, payload,
		); aErr != nil {
			return fmt.Errorf("insert super_admin_audit_log: %w", aErr)
		}

		// me_audit_log row.
		beforeBlob := mustMarshal(map[string]any{
			"target_user_id": targetID.String(),
		})
		afterBlob := mustMarshal(map[string]any{})
		if mErr := dbx.New(tx).InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
			TenantID: pgtype.UUID{Bytes: actorTenantID, Valid: true},
			UserID:   pgtype.UUID{Bytes: actorID, Valid: true},
			Action:   auditActionRevoke,
			Before:   beforeBlob,
			After:    afterBlob,
		}); mErr != nil {
			return fmt.Errorf("insert me_audit_log: %w", mErr)
		}
		return nil
	})
	if err != nil {
		httperr.WriteInternal(w, r, "demote super_admin", err)
		return
	}
	if res.notFound {
		httpresp.WriteError(w, http.StatusNotFound, "super_admin not found")
		return
	}
	if res.lastStanding {
		httpresp.WriteError(w, http.StatusConflict, "Cannot demote the last active super_admin")
		return
	}

	// External audit sink fanout (slice 126).
	sinkPayload := mustMarshal(map[string]any{
		"target_user_id": targetID.String(),
	})
	sink.EmitDefault(r.Context(), unifiedlog.Entry{
		OccurredAt:    time.Now().UTC(),
		ActorID:       actorID.String(),
		TenantID:      actorTenantID,
		Kind:          unifiedlog.KindMe,
		TargetType:    "super_admin",
		TargetID:      targetID.String(),
		Action:        auditActionRevoke,
		RowID:         uuid.New(),
		SubjectModule: unifiedlog.SubjectModuleCore,
		PayloadJSON:   sinkPayload,
	})

	w.WriteHeader(http.StatusNoContent)
}

// --- helpers ---

var (
	errNoSuchAccount   = errors.New("user not found")
	errAccountUnusable = errors.New("super_admin can only be granted to an account that is active and can sign in")
	// The page shows these texts as they stand.
	errOwnPasswordSetByLink   = passwordSetByLink("the account you picked")
	errOtherPasswordSetByLink = passwordSetByLink("another account of this person, not the one you picked,")
)

func passwordSetByLink(account string) error {
	return errors.New("super_admin was not granted: " + account + " has a password last set through a reset link. " +
		"Have the person change that account's password in Settings, which also ends their other sessions, then grant again. " +
		"If they cannot sign in to it, an operator can set the password with atlas-cli users reset-password")
}

// usableAccounts returns which of ids are accounts that can sign in.
func (h *Handler) usableAccounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	rows, err := h.authPool.Query(ctx,
		`SELECT u.id FROM users u WHERE u.id = ANY($1) AND `+superadmin.UsableAccount("u"), ids)
	if err != nil {
		return nil, fmt.Errorf("query usable accounts: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("scan usable accounts: %w", err)
	}
	out := make(map[uuid.UUID]bool, len(found))
	for _, id := range found {
		out[id] = true
	}
	return out, nil
}

// acquireAuthConn takes a BYPASSRLS connection, writing the response when
// there is none.
func (h *Handler) acquireAuthConn(w http.ResponseWriter, r *http.Request) (*pgxpool.Conn, bool) {
	if h.authPool == nil {
		httpresp.WriteError(w, http.StatusServiceUnavailable, "super_admin changes unavailable: no auth pool")
		return nil, false
	}
	conn, err := h.authPool.Acquire(r.Context())
	if err != nil {
		httperr.WriteInternal(w, r, "acquire auth connection", err)
		return nil, false
	}
	return conn, true
}

type userName struct {
	displayName string
	email       string
}

// crossTenantDisplayName is the only name a super admin from another
// tenant is shown by (#2684): the display name, else the email's local
// part. The email itself is never returned for such a row.
func crossTenantDisplayName(n userName) string {
	if d := strings.TrimSpace(n.displayName); d != "" {
		return d
	}
	local, _, _ := strings.Cut(n.email, "@")
	return strings.TrimSpace(local)
}

// crossTenantNames reads the users rows for ids from the BYPASSRLS
// pool, whatever their tenant. PK-bounded: only the given ids.
func (h *Handler) crossTenantNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]userName, error) {
	rows, err := h.authPool.Query(ctx,
		`SELECT id, display_name, email FROM users WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("query users: %w", err)
	}
	defer rows.Close()
	out := make(map[uuid.UUID]userName, len(ids))
	for rows.Next() {
		var id uuid.UUID
		var n userName
		if scanErr := rows.Scan(&id, &n.displayName, &n.email); scanErr != nil {
			return nil, fmt.Errorf("scan user: %w", scanErr)
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (h *Handler) inTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return fmt.Errorf("apply tenant: %w", err)
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// requireSuperAdmin returns true when the caller carries the
// super_admin bit. Defense-in-depth on top of the OPA policy gate
// (internal/authz/rego_bundle/super_admin.rego).
//
// The only authority that grants super_admin is the verified JWT's
// `atlas:super_admin` claim — that bit can be set ONLY by the slice-
// 192 user_resolver looking up the slice-198 super_admins table. The
// legacy bearer path (cred.IsAdmin via the slice-014 fixed-token
// admin) is a TENANT-scoped admin, NOT super_admin, and is rejected
// here to honour P0-SA-3 (no implicit platform-global escalation from
// per-tenant admin credentials).
func requireSuperAdmin(w http.ResponseWriter, r *http.Request) bool {
	claims := jwtmw.FromContext(r.Context())
	if claims != nil && claims.SuperAdmin {
		return true
	}
	httpresp.WriteError(w, http.StatusForbidden, "super_admin required")
	return false
}

// actorFromContext returns the caller's user_id from the JWT subject
// claim. Super_admin is JWT-only at v1 (requireSuperAdmin rejects the
// legacy bearer path), so the JWT subject is the authoritative source.
// Returns uuid.Nil only on a non-UUID subject — an integration
// invariant the super_admin gate above should have caught.
func actorFromContext(ctx context.Context) uuid.UUID {
	if claims := jwtmw.FromContext(ctx); claims != nil {
		// Subject is "user:<uuid>" (auth-substrate-v2); strip the prefix
		// before parsing or the real-auth caller resolves to uuid.Nil.
		if u, err := uuid.Parse(jwtmw.SubjectUserID(claims.Subject)); err == nil {
			return u
		}
	}
	return uuid.Nil
}

// actorTenantFromContext resolves the caller's session tenant UUID
// for the audit-log row tagging.
func actorTenantFromContext(ctx context.Context) (uuid.UUID, error) {
	str, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return uuid.Nil, errors.New("tenant context missing")
	}
	id, perr := uuid.Parse(str)
	if perr != nil {
		return uuid.Nil, errors.New("invalid tenant in context")
	}
	return id, nil
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		// Should be unreachable for the shapes we feed in (no
		// channels/funcs); panicking surfaces the programmer error
		// instead of writing malformed JSON.
		panic(fmt.Sprintf("adminsuperadmins: json marshal: %v", err))
	}
	return b
}
