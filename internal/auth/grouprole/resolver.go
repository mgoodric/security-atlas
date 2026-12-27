package grouprole

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// ErrInvalidSource is returned when Derive is called with an unrecognized
// source. A defensive guard — callers should always pass SourceOIDC/SourceSCIM.
var ErrInvalidSource = errors.New("grouprole: invalid derivation source")

// DeriveInput is the validated identity + group set fed to the resolver. The
// caller (a verified-JWT claim reader or an authenticated SCIM-group handler)
// MUST have validated `Groups` already — the resolver never accepts raw,
// unvalidated input (P0-509-2). The resolver only maps + reconciles.
type DeriveInput struct {
	// UserID is the affected atlas user's id (the user_roles.user_id text form).
	UserID string
	// IDPConfigID scopes the lookup. For the OIDC-claim path it is the specific
	// oidc_idp_configs row the login used (multi-IdP independence, AC-6). For
	// the SCIM path it is uuid.Nil → matches the NULL-source (SCIM) mappings.
	IDPConfigID uuid.UUID
	// Groups is the VALIDATED set of IdP group identifiers (ids or names) the
	// identity belongs to. Unmapped groups contribute nothing (fail-closed,
	// P0-509-1). Empty is valid: it revokes all of the user's group-derived
	// roles (subject to the last-admin guard).
	Groups []string
	// Source is the derivation channel, recorded in the audit log.
	Source Source
}

// DeriveResult reports what the reconciliation did (for callers + tests).
type DeriveResult struct {
	Granted []string // roles newly granted as group-derived
	Revoked []string // group-derived roles removed
	// SuppressedRevokes are group-derived roles whose revoke was blocked by the
	// last-admin guard (AC-5 / P0-509-3); they remain granted.
	SuppressedRevokes []string
	// ResolvedRoles is the full target role set the mappings produced for the
	// validated group set (the union, de-duplicated).
	ResolvedRoles []string
}

// defaultSignInLockWait bounds how long a sign-in waits for the admin-roster
// lock. The changes that hold it are short transactions.
const defaultSignInLockWait = 5 * time.Second

// The SQLSTATEs of a lock wait that ran out of time: 57014 when
// statement_timeout expires, 55P03 when lock_timeout does.
const (
	pgQueryCanceled    = "57014"
	pgLockNotAvailable = "55P03"
)

// Resolver derives + reconciles group-mapped roles. It is the ONE resolver both
// the OIDC and SCIM sources call (AC-2), so the mapping logic cannot diverge.
type Resolver struct {
	pool           *pgxpool.Pool
	signInLockWait time.Duration
}

// NewResolver constructs a Resolver over the RLS app pool.
func NewResolver(pool *pgxpool.Pool) *Resolver {
	return &Resolver{pool: pool, signInLockWait: defaultSignInLockWait}
}

// Derive maps the validated group set to roles via the tenant's mappings and
// reconciles the user's group-derived role rows in one transaction. Manual
// roles are never touched (AC-4); the last-admin guard holds (AC-5); every
// grant/revoke writes an append-only audit row (AC-7). The tenant comes from
// the RLS context (ctx), never from input.
func (r *Resolver) Derive(ctx context.Context, in DeriveInput) (DeriveResult, error) {
	if !in.Source.Valid() {
		return DeriveResult{}, ErrInvalidSource
	}
	if in.UserID == "" {
		return DeriveResult{}, errors.New("grouprole: user_id required")
	}

	tenantStr, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return DeriveResult{}, err
	}
	tenantID, err := uuid.Parse(tenantStr)
	if err != nil {
		return DeriveResult{}, fmt.Errorf("grouprole: parse tenant id: %w", err)
	}
	tID := pgtype.UUID{Bytes: tenantID, Valid: true}
	idpCfg := nullableUUID(in.IDPConfigID)

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return DeriveResult{}, fmt.Errorf("grouprole: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return DeriveResult{}, err
	}
	q := dbx.New(tx)

	// 1. Read the target role set and the roles THIS source already derives
	//    for the user.
	target, current, triggeringGroup, err := readDerivation(ctx, q, tID, idpCfg, in)
	if err != nil {
		return DeriveResult{}, err
	}

	adminCount := 0
	userKeepsAdmin := false
	// 2. Every change takes the tenant's admin-roster lock, the one the admin
	//    API's role changes take, so changes to the same roles wait their turn.
	//    A reconcile that changes nothing takes no lock (#2273), so an
	//    ordinary sign-in does not wait for any other.
	if !maps.Equal(target, current) {
		guard, err := r.lockRoster(ctx, tx, q, tenantID, in.Source)
		if err != nil {
			return DeriveResult{}, err
		}
		// The account is checked again when the sign-in has its turn.
		if in.Source == SourceOIDC {
			if err := requireCanSignIn(ctx, q, tID, in.UserID); err != nil {
				return DeriveResult{}, err
			}
		}
		// Plan from what is true under the lock, not from the reads above.
		target, current, triggeringGroup, err = readDerivation(ctx, q, tID, idpCfg, in)
		if err != nil {
			return DeriveResult{}, err
		}

		// 3. The inputs to the last-admin guard (AC-5), needed only when the
		//    plan would revoke this user's group-derived admin role. The count
		//    is of ACTIVE admins.
		if revokesAdmin(target, current) {
			adminCount = guard.Before()
			userKeepsAdmin, err = q.HasManualRole(ctx, dbx.HasManualRoleParams{
				TenantID: tID, UserID: in.UserID, Role: roleAdmin,
			})
			if err != nil {
				return DeriveResult{}, fmt.Errorf("grouprole: check manual admin: %w", err)
			}
			if !userKeepsAdmin {
				// Another source deriving admin keeps it too (#2760).
				userKeepsAdmin, err = q.GroupRoleHasOtherSource(ctx, dbx.GroupRoleHasOtherSourceParams{
					TenantID: tID, UserID: in.UserID, Role: roleAdmin, IdpConfigID: idpCfg,
				})
				if err != nil {
					return DeriveResult{}, fmt.Errorf("grouprole: check other admin source: %w", err)
				}
			}
		}
	}

	// 4. Compute the pure plan.
	plan := planReconcile(reconcileState{
		target:           target,
		current:          current,
		tenantAdminCount: adminCount,
		userKeepsAdmin:   userKeepsAdmin,
	})

	// 5. Apply grants.
	for _, role := range plan.grants {
		if err := q.InsertGroupDerivedRole(ctx, dbx.InsertGroupDerivedRoleParams{
			TenantID:  tID,
			UserID:    in.UserID,
			Role:      role,
			GrantedBy: "group:" + string(in.Source),
		}); err != nil {
			return DeriveResult{}, fmt.Errorf("grouprole: grant %s: %w", role, err)
		}
		if err := q.InsertGroupRoleSource(ctx, dbx.InsertGroupRoleSourceParams{
			TenantID: tID, UserID: in.UserID, Role: role, IdpConfigID: idpCfg,
		}); err != nil {
			return DeriveResult{}, fmt.Errorf("grouprole: record source of %s: %w", role, err)
		}
		if err := r.audit(ctx, q, tID, in, role, "grant", map[string]any{"resolved_via_group": triggeringGroup[role]}); err != nil {
			return DeriveResult{}, err
		}
	}

	// 6. Apply revokes: this source's derivation, then the user_roles row
	//    only when no other source still derives the role (#2760).
	for _, role := range plan.revokes {
		removed, err := revokeSource(ctx, q, tID, in.UserID, role, idpCfg)
		if err != nil {
			return DeriveResult{}, err
		}
		// role_removed is false when the role stays, held manually or
		// derived by another source.
		if err := r.audit(ctx, q, tID, in, role, "revoke", map[string]any{"role_removed": removed}); err != nil {
			return DeriveResult{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return DeriveResult{}, fmt.Errorf("grouprole: commit: %w", err)
	}

	return DeriveResult{
		Granted:           plan.grants,
		Revoked:           plan.revokes,
		SuppressedRevokes: plan.suppressedRevokes,
		ResolvedRoles:     sortedKeys(target),
	}, nil
}

// readDerivation returns the role set the mappings resolve for the input's
// groups, the roles the input's source currently derives for the user, and the
// group that triggers each target role (for the audit row).
func readDerivation(ctx context.Context, q *dbx.Queries, tID, idpCfg pgtype.UUID, in DeriveInput) (target, current map[string]struct{}, triggeringGroup map[string]string, err error) {
	// Only groups present in the mapping table produce a row: unmapped groups
	// contribute nothing (P0-509-1).
	target = make(map[string]struct{})
	triggeringGroup = make(map[string]string)
	if len(in.Groups) > 0 {
		rows, rErr := q.ResolveRolesForGroups(ctx, dbx.ResolveRolesForGroupsParams{
			TenantID:    tID,
			IdpConfigID: idpCfg,
			Groups:      in.Groups,
		})
		if rErr != nil {
			return nil, nil, nil, fmt.Errorf("grouprole: resolve roles: %w", rErr)
		}
		for _, row := range rows {
			target[row.Role] = struct{}{}
			// First group that grants a role is recorded as the trigger; stable
			// because ResolveRolesForGroups orders deterministically via DISTINCT.
			if _, seen := triggeringGroup[row.Role]; !seen {
				triggeringGroup[row.Role] = row.GroupRef
			}
		}
	}
	// A role another source derives is not in the diff, so this source's
	// reconcile never revokes it (#2760).
	currentRoles, err := q.ListGroupDerivedRolesForSource(ctx, dbx.ListGroupDerivedRolesForSourceParams{
		TenantID: tID, UserID: in.UserID, IdpConfigID: idpCfg,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("grouprole: list current derived: %w", err)
	}
	return target, setOf(currentRoles), triggeringGroup, nil
}

// lockRoster takes the tenant's admin-roster lock. A sign-in waits at most
// signInLockWait and is then refused with users.ErrRosterBusy. A SCIM
// re-derivation has no limit of its own.
func (r *Resolver) lockRoster(ctx context.Context, tx pgx.Tx, q *dbx.Queries, tenantID uuid.UUID, source Source) (users.AdminGuard, error) {
	// statement_timeout, not lock_timeout: queueing for a row lock can be more
	// than one lock wait, and the limit is on all of it.
	limited := source == SourceOIDC
	if limited {
		if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`,
			strconv.FormatInt(r.signInLockWait.Milliseconds(), 10)); err != nil {
			return users.AdminGuard{}, fmt.Errorf("grouprole: set statement_timeout: %w", err)
		}
	}
	guard, err := users.LockAdmins(ctx, q, tenantID)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == pgQueryCanceled || pgErr.Code == pgLockNotAvailable) {
		return users.AdminGuard{}, fmt.Errorf("grouprole: %w: %w", users.ErrRosterBusy, err)
	}
	if err != nil {
		return users.AdminGuard{}, fmt.Errorf("grouprole: %w", err)
	}
	if limited {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout TO DEFAULT`); err != nil {
			return users.AdminGuard{}, fmt.Errorf("grouprole: reset statement_timeout: %w", err)
		}
	}
	return guard, nil
}

// requireCanSignIn returns users.ErrSignInNotAllowed unless the user exists and
// may still start a session.
func requireCanSignIn(ctx context.Context, q *dbx.Queries, tID pgtype.UUID, userID string) error {
	id, err := uuid.Parse(userID)
	if err != nil {
		return fmt.Errorf("grouprole: parse user id: %w", err)
	}
	u, err := q.GetUserByID(ctx, dbx.GetUserByIDParams{TenantID: tID, ID: pgtype.UUID{Bytes: id, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return users.ErrSignInNotAllowed
	}
	if err != nil {
		return fmt.Errorf("grouprole: read user: %w", err)
	}
	if !users.SignInAllowed(u.Status, u.Active) {
		return users.ErrSignInNotAllowed
	}
	return nil
}

// revokeSource removes one source's derivation of the user's role and, when
// no other source derives it, the group-derived user_roles row (#2760). It
// reports whether that row was removed. The row DELETE is
// origin='group-derived'-scoped, so a manual row with the same (tenant,
// user, role) is never removed (AC-4).
func revokeSource(ctx context.Context, q *dbx.Queries, tID pgtype.UUID, userID, role string, idpCfg pgtype.UUID) (bool, error) {
	if _, err := q.DeleteGroupRoleSource(ctx, dbx.DeleteGroupRoleSourceParams{
		TenantID: tID, UserID: userID, Role: role, IdpConfigID: idpCfg,
	}); err != nil {
		return false, fmt.Errorf("grouprole: remove source of %s: %w", role, err)
	}
	still, err := q.GroupRoleHasSource(ctx, dbx.GroupRoleHasSourceParams{
		TenantID: tID, UserID: userID, Role: role,
	})
	if err != nil {
		return false, fmt.Errorf("grouprole: check sources of %s: %w", role, err)
	}
	if still {
		return false, nil
	}
	n, err := q.DeleteGroupDerivedRole(ctx, dbx.DeleteGroupDerivedRoleParams{
		TenantID: tID, UserID: userID, Role: role,
	})
	if err != nil {
		return false, fmt.Errorf("grouprole: revoke %s: %w", role, err)
	}
	return n > 0, nil
}

// audit appends one group_role_audit_log row for a grant/revoke (AC-7).
func (r *Resolver) audit(ctx context.Context, q *dbx.Queries, tID pgtype.UUID, in DeriveInput, role, change string, extra map[string]any) error {
	group, _ := extra["resolved_via_group"].(string)
	if _, ok := extra["resolved_via_group"]; !ok {
		extra["resolved_via_group"] = ""
	}
	detail, _ := json.Marshal(extra)
	if err := q.InsertGroupRoleAudit(ctx, dbx.InsertGroupRoleAuditParams{
		TenantID:        tID,
		UserID:          in.UserID,
		Role:            role,
		Change:          change,
		Source:          string(in.Source),
		IdpConfigID:     nullableUUID(in.IDPConfigID),
		TriggeringGroup: group,
		Detail:          detail,
	}); err != nil {
		return fmt.Errorf("grouprole: audit %s %s: %w", change, role, err)
	}
	return nil
}

// ValidateMappingRole rejects a mapping that targets a non-existent atlas role
// (P0-509-4). The DB CHECK is the backstop; this is the clean-400 gate the CRUD
// handler calls before the INSERT.
func ValidateMappingRole(role string) error {
	if !authz.IsCanonical(authz.Role(role)) {
		return fmt.Errorf("grouprole: unknown role %q (mappings may only target an existing atlas role)", role)
	}
	return nil
}

// --- helpers ---

func nullableUUID(u uuid.UUID) pgtype.UUID {
	if u == uuid.Nil {
		return pgtype.UUID{Valid: false}
	}
	return pgtype.UUID{Bytes: u, Valid: true}
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	// small set; insertion of canonical roles — keep deterministic.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1] > out[j]; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}
