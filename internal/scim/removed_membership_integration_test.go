//go:build integration

// SCIM changes to a membership an admin removed.
package scim_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/scim"
)

// markedButUsable leaves the removal mark on an account that can sign in,
// which a restore that changes only status and active does.
func markedButUsable(t *testing.T, id uuid.UUID) {
	t.Helper()
	mustExec(t, `UPDATE users SET status = 'active', active = true, membership_removed_at = now() WHERE id = $1`, id)
}

func auditRows(t *testing.T, tenant, id uuid.UUID, action string) int {
	t.Helper()
	var n int
	if err := adminPool.QueryRow(context.Background(),
		`SELECT count(*) FROM scim_audit_log WHERE tenant_id = $1 AND target_user_id = $2 AND action = $3`,
		tenant, id, action).Scan(&n); err != nil {
		t.Fatalf("audit count: %v", err)
	}
	return n
}

// An update after which the account can no longer sign in is a deactivation,
// although the request says `active: true`.
func TestRemovedMembership_LosingSignInIsADeactivation(t *testing.T) {
	for name, activate := range reactivators {
		t.Run(name, func(t *testing.T) {
			tenant, ids := seedAdminTenant(t, 2)
			id := ids[0]
			key := seedAPIKey(t, tenant, id)
			session := seedSession(t, tenant, id)
			markedButUsable(t, id)

			if err := activate(tenantCtx(t, tenant), superStore(), tenant, id); err != nil {
				t.Fatalf("activate: %v", err)
			}
			if usable(t, id) {
				t.Error("removed account can still sign in")
			}
			if !keyRevoked(t, key) || !sessionRevoked(t, session) {
				t.Errorf("key revoked = %v, session revoked = %v; want both", keyRevoked(t, key), sessionRevoked(t, session))
			}
			if n := auditRows(t, tenant, id, scim.ActionDeprovision); n != 1 {
				t.Errorf("deprovision audit rows = %d, want 1", n)
			}
			var lost bool
			if err := adminPool.QueryRow(context.Background(),
				`SELECT COALESCE((detail->>'lost_sign_in')::boolean, false) FROM scim_audit_log
				  WHERE tenant_id = $1 AND target_user_id = $2 AND action = $3`,
				tenant, id, scim.ActionDeprovision).Scan(&lost); err != nil {
				t.Fatalf("payload: %v", err)
			}
			if !lost {
				t.Error("payload does not say the account lost sign-in")
			}
		})
	}
}

// The same change counts for the last-admin alert.
func TestRemovedMembership_LosingSignInAlertsOnTheLastAdmin(t *testing.T) {
	for name, activate := range reactivators {
		t.Run(name, func(t *testing.T) {
			tenant, ids := seedAdminTenant(t, 1)
			markedButUsable(t, ids[0])
			if err := activate(tenantCtx(t, tenant), superStore(), tenant, ids[0]); err != nil {
				t.Fatalf("activate: %v", err)
			}
			if n := auditRows(t, tenant, ids[0], scim.ActionLastAdminDeprovisioned); n != 1 {
				t.Errorf("last-admin audit rows = %d, want 1", n)
			}
		})
	}
}

func TestRemovedMembership_LosingSignInKeepsTheSuperAdminRule(t *testing.T) {
	for name, activate := range reactivators {
		t.Run(name+"/another", func(t *testing.T) {
			tenant, id := soleGrants(t)
			otherTenantSuper(t)
			session := seedSession(t, tenant, id)
			markedButUsable(t, id)
			if err := activate(tenantCtx(t, tenant), superStore(), tenant, id); err != nil {
				t.Fatalf("activate: %v", err)
			}
			if usable(t, id) || !holdsGrantRow(t, id) {
				t.Errorf("usable = %v, grant = %v; want disabled with the grant kept", usable(t, id), holdsGrantRow(t, id))
			}
			if !sessionRevoked(t, session) {
				t.Error("session not revoked")
			}
		})
		t.Run(name+"/sole", func(t *testing.T) {
			tenant, id := soleGrants(t)
			session := seedSession(t, tenant, id)
			markedButUsable(t, id)
			err := activate(tenantCtx(t, tenant), superStore(), tenant, id)
			if !errors.Is(err, scim.ErrLastSuperAdmin) {
				t.Fatalf("err = %v, want ErrLastSuperAdmin", err)
			}
			if !usable(t, id) || !holdsGrantRow(t, id) || sessionRevoked(t, session) {
				t.Error("refused update changed the account")
			}
		})
	}
}

// A PUT that does not name `active` leaves a removed account's state alone.
func TestRemovedMembership_PutWithoutActiveKeepsState(t *testing.T) {
	tenant, id := soleGrants(t)
	otherTenantSuper(t)
	mustExec(t, `UPDATE users SET status = 'disabled', active = true, membership_removed_at = now() WHERE id = $1`, id)
	ctx := tenantCtx(t, tenant)
	u, err := superStore().GetByID(ctx, tenant.String(), id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if _, err := superStore().Replace(ctx, uuid.New(), tenant.String(), id, scim.ReplaceInput{
		UserName: u.Email, DisplayName: u.DisplayName, KeepActive: true,
	}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	var status string
	var active, marked bool
	if err := adminPool.QueryRow(ctx,
		`SELECT status, active, membership_removed_at IS NOT NULL FROM users WHERE id = $1`, id).Scan(&status, &active, &marked); err != nil {
		t.Fatalf("read: %v", err)
	}
	if status != "disabled" || !active || !marked {
		t.Errorf("status = %q, active = %v, marked = %v; want disabled, true, true", status, active, marked)
	}
}

// The upgrade note's restore for an upgraded install also clears the removal
// mark, so a later `active: true` leaves the account able to sign in.
func TestRemovedMembership_RestoreAfterUpgradeHolds(t *testing.T) {
	for name, activate := range reactivators {
		t.Run(name, func(t *testing.T) {
			tenant, id := soleGrants(t)
			mustExec(t, `UPDATE users SET status = 'disabled', active = true, membership_removed_at = now() WHERE id = $1`, id)
			mustExec(t, `UPDATE users SET status = 'active', active = true, membership_removed_at = NULL, updated_at = now()
				WHERE id = $1 AND id IN (SELECT user_id FROM super_admins)`, id)
			if err := activate(tenantCtx(t, tenant), superStore(), tenant, id); err != nil {
				t.Fatalf("activate: %v", err)
			}
			if !usable(t, id) || !holdsGrantRow(t, id) {
				t.Errorf("usable = %v, grant = %v; want both", usable(t, id), holdsGrantRow(t, id))
			}
		})
	}
}
