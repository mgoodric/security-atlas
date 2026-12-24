// #3288: what removing and restoring a membership does to a super_admin
// grant held on that account. Removal ends the grant, so re-adding the
// account cannot revive it. Assigning an account that is disabled and still
// holds a grant takes a super_admin (doAssign).
package adminusers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/users"
)

const (
	// The super_admin_grant values in responses and audit payloads.
	grantEnded       = "ended"
	grantRestored    = "restored"
	grantNotRestored = "not_restored"
	// The account holds a grant and still cannot sign in.
	grantHeldNoSignIn = "held_no_sign_in"

	causeMembershipRemoved = "membership_removed"

	auditActionSuperAdminRevoke = "super_admin_revoke"

	lastSuperAdminReason         = "Cannot remove the last active super_admin; ask a super admin to grant super_admin to another active user first"
	restoreNeedsSuperAdminReason = "This account holds a super_admin grant; only a super_admin can re-add it"
	grantNeedsUserReason         = "This account holds a super_admin grant; sign in as a person to remove it"
)

var (
	errLastSuperAdmin         = errors.New("last active super_admin")
	errRestoreNeedsSuperAdmin = errors.New("restore needs super_admin")
	errGrantNeedsUser         = errors.New("ending a grant needs a user actor")
	errGrantKept              = errors.New("grant kept on an account that cannot sign in")
	errNoAuthPool             = errors.New("no auth pool to count super_admins")
)

// queryRowFunc is the QueryRow of a tx or connection that sees users rows in
// every tenant.
type queryRowFunc func(ctx context.Context, sql string, args ...any) pgx.Row

// queryRow adapts a queryRowFunc to superadmin.Querier.
type queryRow queryRowFunc

func (f queryRow) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return f(ctx, sql, args...)
}

// accountCanSignIn reads the two columns users.SignInAllowed checks.
func accountCanSignIn(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (bool, error) {
	var status string
	var active bool
	if err := tx.QueryRow(ctx,
		`SELECT status, active FROM users WHERE id = $1`, userID,
	).Scan(&status, &active); err != nil {
		return false, fmt.Errorf("read account: %w", err)
	}
	return users.SignInAllowed(status, active), nil
}

// holdsGrant reports whether this tenant's account userID has a super_admins
// row. The join keeps a caller naming the wrong tenant from reaching a grant.
func holdsGrant(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) (bool, error) {
	var held bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (
		     SELECT 1 FROM super_admins sa JOIN users u ON u.id = sa.user_id
		      WHERE u.id = $1 AND u.tenant_id = $2)`,
		userID, tenantID,
	).Scan(&held); err != nil {
		return false, fmt.Errorf("read super_admin grant: %w", err)
	}
	return held, nil
}

// endGrant deletes the grant on the account being removed, and reports
// whether there was one. When no other grant sits on an account that can sign
// in, it deletes nothing and returns errLastSuperAdmin if this account can
// sign in, errGrantKept if it cannot. It returns errGrantNeedsUser for a caller
// with no user id, which the platform audit log cannot record, and
// errNoAuthPool when countAll is nil.
func endGrant(ctx context.Context, tx pgx.Tx, countAll queryRowFunc, actorID, tenantID, userID uuid.UUID) (bool, error) {
	// Before the read: a grant made meanwhile would otherwise survive the
	// removal.
	if err := superadmin.Lock(ctx, tx); err != nil {
		return false, err
	}
	held, err := holdsGrant(ctx, tx, tenantID, userID)
	if err != nil || !held {
		return false, err
	}
	if actorID == uuid.Nil {
		return false, errGrantNeedsUser
	}
	if countAll == nil {
		return false, errNoAuthPool
	}
	another, err := superadmin.OtherUsable(ctx, queryRow(countAll), userID)
	if err != nil {
		return false, err
	}
	if !another {
		usable, uerr := accountCanSignIn(ctx, tx, userID)
		if uerr != nil {
			return false, uerr
		}
		if !usable {
			// Removing it takes no working super_admin away. Keep the
			// grant: ending it would leave nothing to restore.
			return false, errGrantKept
		}
		return false, errLastSuperAdmin
	}
	tag, err := tx.Exec(ctx, `DELETE FROM super_admins WHERE user_id = $1`, userID)
	if err != nil {
		return false, fmt.Errorf("delete super_admin: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// grantEndedByRemoval reports whether the last thing to happen to this
// account's grant was a membership removal ending it.
func grantEndedByRemoval(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (bool, error) {
	var ended bool
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE((
		     SELECT action = $2 AND payload_json->>'cause' = $3
		       FROM super_admin_audit_log
		      WHERE target_user_id = $1 AND action IN ('super_admin_grant', $2)
		      ORDER BY occurred_at DESC, audit_id DESC
		      LIMIT 1), false)`,
		userID, auditActionSuperAdminRevoke, causeMembershipRemoved,
	).Scan(&ended); err != nil {
		return false, fmt.Errorf("read super_admin history: %w", err)
	}
	return ended, nil
}

// writeGrantEndedAudit records the grant's end the way a demote does.
func writeGrantEndedAudit(ctx context.Context, tx pgx.Tx, actorID, actorTenantID, targetID uuid.UUID) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO super_admin_audit_log
		 (action, target_user_id, actor_user_id, actor_tenant_id, payload_json)
		 VALUES ($1, $2, $3, $4, $5)`,
		auditActionSuperAdminRevoke, targetID, actorID, actorTenantID,
		mustMarshalJSON(map[string]any{"super_admin_grant": grantEnded, "cause": causeMembershipRemoved}),
	); err != nil {
		return fmt.Errorf("insert super_admin_audit_log: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO me_audit_log (tenant_id, user_id, action, before, after, subject_module)
		 VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, 'core')`,
		actorTenantID, actorID, auditActionSuperAdminRevoke,
		mustMarshalJSON(map[string]any{"target_user_id": targetID.String()}),
		mustMarshalJSON(map[string]any{"target_user_id": targetID.String(), "super_admin_grant": grantEnded}),
	); err != nil {
		return fmt.Errorf("insert me_audit_log: %w", err)
	}
	return nil
}

func emitGrantEndedSink(ctx context.Context, actorID, actorTenantID, targetID uuid.UUID) {
	sink.EmitDefault(ctx, unifiedlog.Entry{
		OccurredAt:    time.Now().UTC(),
		ActorID:       actorID.String(),
		TenantID:      actorTenantID,
		Kind:          unifiedlog.KindMe,
		TargetType:    "super_admin",
		TargetID:      targetID.String(),
		Action:        auditActionSuperAdminRevoke,
		RowID:         uuid.New(),
		SubjectModule: unifiedlog.SubjectModuleCore,
		PayloadJSON: mustMarshalJSON(map[string]any{
			"target_user_id":    targetID.String(),
			"super_admin_grant": grantEnded,
		}),
	})
}
