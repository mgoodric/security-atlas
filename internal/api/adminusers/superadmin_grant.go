// #3288: what removing and restoring a membership does to a super_admin
// grant held on that account. Removal ends the grant, so re-adding the
// account cannot revive it. An account disabled with a grant still on it
// (removed before this, or disabled by SCIM) is restored only by a
// super_admin (doAssign).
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
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
)

const (
	// The super_admin_grant values in responses and audit payloads.
	grantEnded       = "ended"
	grantRestored    = "restored"
	grantNotRestored = "not_restored"

	causeMembershipRemoved = "membership_removed"

	auditActionSuperAdminRevoke = "super_admin_revoke"

	lastSuperAdminReason         = "Cannot remove the last active super_admin; grant super_admin to another active user first"
	restoreNeedsSuperAdminReason = "This account holds a super_admin grant; only a super_admin can re-add it"
	grantNeedsUserReason         = "This account holds a super_admin grant; sign in as a person to remove it"
)

var (
	errLastSuperAdmin         = errors.New("last active super_admin")
	errRestoreNeedsSuperAdmin = errors.New("restore needs super_admin")
	errGrantNeedsUser         = errors.New("ending a grant needs a user actor")
)

// rowQuerier is the part of a pool or tx that endGrant counts with.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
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
// everyTenant must see users rows in all tenants.
func endGrant(ctx context.Context, tx pgx.Tx, everyTenant rowQuerier, actorID, tenantID, userID uuid.UUID) (bool, error) {
	held, err := holdsGrant(ctx, tx, tenantID, userID)
	if err != nil || !held {
		return false, err
	}
	if actorID == uuid.Nil {
		return false, errGrantNeedsUser
	}
	// The demote lock: two removals, or a removal and a demote, cannot each
	// count the other's grant.
	if err := advisorylock.Lock(ctx, tx, advisorylock.SuperAdminDemote, 0); err != nil {
		return false, fmt.Errorf("acquire super_admin lock: %w", err)
	}
	// The other accounts may be in any tenant, which the RLS-bound pool
	// cannot see.
	if everyTenant == nil {
		return false, errors.New("no auth pool to count super_admins")
	}
	var another bool
	if err := everyTenant.QueryRow(ctx,
		`SELECT EXISTS (
		     SELECT 1 FROM super_admins sa JOIN users u ON u.id = sa.user_id
		      WHERE u.status = 'active' AND sa.user_id <> $1)`,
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
