//go:build integration

package grouprole_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/grouprole"
)

// A revoke row says whether the user actually lost the role.
func TestDerive_RevokeRowSaysWhetherRoleWasRemoved(t *testing.T) {
	requireAdminPool(t)
	tenant := seedTenant(t, "gr-detail")
	seedMapping(t, tenant, uuid.Nil, "Eng", "control_owner")
	seedMapping(t, tenant, uuid.Nil, "Ops", "viewer")
	r := grouprole.NewResolver(appPool)
	ctx := tenantCtx(t, tenant)
	user := seedMember(t, tenant, "active")
	grantManualRole(t, tenant, user, "control_owner")

	for _, groups := range [][]string{{"Eng", "Ops"}, nil} {
		if _, err := r.Derive(ctx, grouprole.DeriveInput{
			UserID: user, Groups: groups, Source: grouprole.SourceSCIM,
		}); err != nil {
			t.Fatalf("derive %v: %v", groups, err)
		}
	}
	for role, want := range map[string]bool{"control_owner": false, "viewer": true} {
		var got *bool
		if err := adminPool.QueryRow(context.Background(),
			`SELECT (detail->>'role_removed')::boolean FROM group_role_audit_log
			  WHERE tenant_id = $1 AND user_id = $2 AND role = $3 AND change = 'revoke'`,
			tenant, user, role).Scan(&got); err != nil {
			t.Fatalf("%s: read revoke row: %v", role, err)
		}
		if got == nil || *got != want {
			t.Errorf("%s: detail.role_removed = %v, want %v", role, got, want)
		}
	}
}
