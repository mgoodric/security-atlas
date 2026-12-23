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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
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
)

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
// whether there was one. It returns errLastSuperAdmin, deleting nothing, when
// no other grant sits on an active account, and errGrantNeedsUser for a
// caller with no user id, which the platform audit log cannot record.
// The count must see users rows in all tenants: it runs on tx when txSeesAll
// (tx is on the BYPASSRLS pool), and otherwise on authPool.
func endGrant(ctx context.Context, tx pgx.Tx, txSeesAll bool, authPool *pgxpool.Pool, actorID, tenantID, userID uuid.UUID) (bool, error) {
	held, err := holdsGrant(ctx, tx, tenantID, userID)
	if err != nil || !held {
		return false, err
	}
	if actorID == uuid.Nil {
		return false, errGrantNeedsUser
	}
	// Taken before the lock: a holder of the install-wide lock must not wait
	// for a connection that the lock's waiters may be holding.
	count := tx.QueryRow
	if !txSeesAll {
		if authPool == nil {
			return false, errors.New("no auth pool to count super_admins")
		}
		conn, err := authPool.Acquire(ctx)
		if err != nil {
			return false, fmt.Errorf("acquire auth connection: %w", err)
		}
		defer conn.Release()
		count = conn.QueryRow
	}
	// The demote lock: two removals, or a removal and a demote, cannot each
	// count the other's grant.
	if err := advisorylock.Lock(ctx, tx, advisorylock.SuperAdminDemote, 0); err != nil {
		return false, fmt.Errorf("acquire super_admin lock: %w", err)
	}
	var another bool
	if err := count(ctx,
		`SELECT EXISTS (
		     SELECT 1 FROM super_admins sa JOIN users u ON u.id = sa.user_id
		      WHERE u.status = 'active' AND u.active AND sa.user_id <> $1)`,
		userID,
	).Scan(&another); err != nil {
		return false, fmt.Errorf("count super_admins: %w", err)
	}
	if !another {
		return false, errLastSuperAdmin
	}
	tag, err := tx.Exec(ctx, `DELETE FROM super_admins WHERE user_id = $1`, userID)
	if err != nil {
		return false, fmt.Errorf("delete super_admin: %w", err)
	}
	// Zero rows: a demote took it before the lock was ours.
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
