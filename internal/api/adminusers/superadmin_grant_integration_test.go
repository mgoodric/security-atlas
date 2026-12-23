//go:build integration

// #3288: removing a membership ends a super_admin grant on that account, and
// re-adding an account that still holds one needs a super_admin.
package adminusers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/adminusers"
)

// isolateSuperAdmins empties the platform-global super_admins table, so a
// grant another test left behind cannot count as "another super_admin".
func isolateSuperAdmins(t *testing.T) {
	t.Helper()
	if _, err := adminPool.Exec(context.Background(), `DELETE FROM super_admins`); err != nil {
		t.Fatalf("clear super_admins: %v", err)
	}
}

func hasGrant3288(t *testing.T, userID uuid.UUID) bool {
	t.Helper()
	var ok bool
	if err := adminPool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM super_admins WHERE user_id = $1)`, userID).Scan(&ok); err != nil {
		t.Fatalf("read grant: %v", err)
	}
	return ok
}

func status3288(t *testing.T, userID uuid.UUID) string {
	t.Helper()
	var s string
	if err := adminPool.QueryRow(context.Background(),
		`SELECT status FROM users WHERE id = $1`, userID).Scan(&s); err != nil {
		t.Fatalf("read status: %v", err)
	}
	return s
}

// auditOutcome3288 counts audit rows for target with the given action whose
// payload records grant as the outcome.
func auditOutcome3288(t *testing.T, tenant, target uuid.UUID, action, grant string) (me, platform int) {
	t.Helper()
	ctx := context.Background()
	if err := adminPool.QueryRow(ctx,
		`SELECT count(*) FROM me_audit_log
		  WHERE tenant_id = $1 AND action = $2
		    AND after->>'target_user_id' = $3 AND after->>'super_admin_grant' = $4`,
		tenant, action, target.String(), grant).Scan(&me); err != nil {
		t.Fatalf("count me_audit_log: %v", err)
	}
	if err := adminPool.QueryRow(ctx,
		`SELECT count(*) FROM super_admin_audit_log
		  WHERE target_user_id = $1 AND action = $2 AND payload_json->>'super_admin_grant' = $3`,
		target, action, grant).Scan(&platform); err != nil {
		t.Fatalf("count super_admin_audit_log: %v", err)
	}
	return me, platform
}

func grantOutcome3288(t *testing.T, body []byte) string {
	t.Helper()
	var out struct {
		SuperAdminGrant string `json:"super_admin_grant"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return out.SuperAdminGrant
}

func assignBody3288(user, tenant uuid.UUID) map[string]any {
	return map[string]any{"user_id": user.String(), "tenant_id": tenant.String(), "roles": []string{"viewer"}}
}

// member3288 seeds an active member holding role.
func member3288(t *testing.T, tenant uuid.UUID, role string) uuid.UUID {
	t.Helper()
	return seedMember2261(t, tenant, "active", role)
}

func TestRemoveMembership_EndsGrant_RestoreDoesNotReviveIt_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-end")
	other := seedTenant478(t, "test-3288-end-other")
	admin := member3288(t, tenant, "admin")
	target := member3288(t, tenant, "viewer")
	// The only other usable grant is in another tenant: the RLS-bound pool
	// cannot see that account.
	seedSuperAdmin(t, member3288(t, other, "viewer"))
	seedSuperAdmin(t, target)
	h := newTenantAdminRouter478(t, tenant, admin)

	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusOK {
		t.Fatalf("remove = %d %s, want 200", rr.Code, rr.Body)
	}
	if got := grantOutcome3288(t, rr.Body.Bytes()); got != "ended" {
		t.Errorf("remove outcome = %q, want ended", got)
	}
	if hasGrant3288(t, target) {
		t.Error("grant survived the removal")
	}
	if me, platform := auditOutcome3288(t, tenant, target, "super_admin_revoke", "ended"); me != 1 || platform != 1 {
		t.Errorf("super_admin_revoke audit rows me=%d platform=%d, want 1/1", me, platform)
	}
	if me, _ := auditOutcome3288(t, tenant, target, "user_tenant_revoke", "ended"); me != 1 {
		t.Errorf("user_tenant_revoke rows recording the grant = %d, want 1", me)
	}

	rr = doJSON(t, h, http.MethodPost, "/v1/admin/users/assign", assignBody3288(target, tenant))
	if rr.Code != http.StatusOK {
		t.Fatalf("restore = %d %s, want 200", rr.Code, rr.Body)
	}
	if got := grantOutcome3288(t, rr.Body.Bytes()); got != "not_restored" {
		t.Errorf("restore outcome = %q, want not_restored", got)
	}
	if me, _ := auditOutcome3288(t, tenant, target, "user_tenant_assign", "not_restored"); me != 1 {
		t.Errorf("user_tenant_assign rows recording the grant = %d, want 1", me)
	}
	if hasGrant3288(t, target) {
		t.Error("restore revived the grant")
	}
}

// A second grant on a disabled account is not a super_admin anyone can use.
func TestRemoveMembership_LastUsableSuperAdminRefused_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-last")
	admin := member3288(t, tenant, "admin")
	target := member3288(t, tenant, "admin")
	seedSuperAdmin(t, target)
	seedSuperAdmin(t, seedMember2261(t, tenant, "disabled", "viewer"))
	h := newTenantAdminRouter478(t, tenant, admin)

	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusConflict {
		t.Fatalf("remove last super_admin = %d %s, want 409", rr.Code, rr.Body)
	}
	if !hasGrant3288(t, target) || status3288(t, target) != "active" || countUserRoles(t, tenant, target) != 1 {
		t.Error("refused removal changed the account")
	}
	if n := revokeAudits2261(t, tenant); n != 0 {
		t.Errorf("refused removal wrote %d audit rows", n)
	}
}

// Revoking roles alone leaves the account and its grant alone.
func TestRevokeRoles_KeepsGrant_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-roles")
	admin := member3288(t, tenant, "admin")
	target := member3288(t, tenant, "viewer")
	seedSuperAdmin(t, target)

	rr := doJSON(t, newTenantAdminRouter478(t, tenant, admin), http.MethodPost,
		"/v1/admin/users/revoke", revokeBody(target, tenant, false))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("revoke roles = %d %s, want 204", rr.Code, rr.Body)
	}
	if !hasGrant3288(t, target) {
		t.Error("role revoke ended the grant")
	}
}

// A super_admin naming the wrong tenant for an account must not end its grant.
func TestRemoveMembership_WrongTenantKeepsGrant_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	actorTenant := seedTenant478(t, "test-3288-wrong-actor")
	home := seedTenant478(t, "test-3288-wrong-home")
	named := seedTenant478(t, "test-3288-wrong-named")
	actor := member3288(t, actorTenant, "admin")
	seedSuperAdmin(t, actor)
	target := member3288(t, home, "viewer")
	seedSuperAdmin(t, target)

	rr := doJSON(t, newRouter478(t, actorTenant, actor, true), http.MethodPost,
		"/v1/admin/users/revoke", revokeBody(target, named, true))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("revoke in the wrong tenant = %d %s, want 204", rr.Code, rr.Body)
	}
	if !hasGrant3288(t, target) {
		t.Error("grant ended for an account that was not removed")
	}
}

// The cross-tenant path deletes the grant through the BYPASSRLS pool.
func TestRemoveMembership_CrossTenantEndsGrant_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	actorTenant := seedTenant478(t, "test-3288-x-actor")
	dest := seedTenant478(t, "test-3288-x-dest")
	actor := member3288(t, actorTenant, "admin")
	seedSuperAdmin(t, actor)
	member3288(t, dest, "admin")
	target := member3288(t, dest, "viewer")
	seedSuperAdmin(t, target)

	rr := doJSON(t, newRouter478(t, actorTenant, actor, true), http.MethodPost,
		"/v1/admin/users/revoke", revokeBody(target, dest, true))
	if rr.Code != http.StatusOK {
		t.Fatalf("cross-tenant remove = %d %s, want 200", rr.Code, rr.Body)
	}
	if hasGrant3288(t, target) {
		t.Error("grant survived the removal")
	}
}

// An admin API key has no user id for the platform audit log to name.
func TestRemoveMembership_GrantHolderByAPIKeyRefused_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-key")
	member3288(t, tenant, "admin")
	target := member3288(t, tenant, "viewer")
	seedSuperAdmin(t, member3288(t, tenant, "viewer"))
	seedSuperAdmin(t, target)
	h := lastAdminRouter(adminusers.New(appPool).SetAuthPool(adminPool), tenant, uuid.Nil)

	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("remove by key = %d %s, want 403", rr.Code, rr.Body)
	}
	if !hasGrant3288(t, target) || status3288(t, target) != "active" {
		t.Error("refused removal changed the account")
	}
}

// An account disabled with its grant still on it (removed before #3288, or
// SCIM-disabled) is restored only by a super_admin.
func TestAssign_DisabledGrantHolder_NeedsSuperAdmin_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-restore")
	admin := member3288(t, tenant, "admin")
	target := seedMember2261(t, tenant, "disabled", "viewer")
	seedSuperAdmin(t, target)

	rr := doJSON(t, newTenantAdminRouter478(t, tenant, admin), http.MethodPost,
		"/v1/admin/users/assign", assignBody3288(target, tenant))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("tenant-admin restore = %d %s, want 403", rr.Code, rr.Body)
	}
	if got := status3288(t, target); got != "disabled" {
		t.Errorf("status after refusal = %q, want disabled", got)
	}

	rr = doJSON(t, newRouter478(t, tenant, admin, true), http.MethodPost,
		"/v1/admin/users/assign", assignBody3288(target, tenant))
	if rr.Code != http.StatusOK {
		t.Fatalf("super_admin restore = %d %s, want 200", rr.Code, rr.Body)
	}
	if got := grantOutcome3288(t, rr.Body.Bytes()); got != "restored" {
		t.Errorf("restore outcome = %q, want restored", got)
	}
	if me, platform := auditOutcome3288(t, tenant, target, "user_tenant_assign", "restored"); me != 1 || platform != 1 {
		t.Errorf("restore audit rows me=%d platform=%d, want 1/1", me, platform)
	}
}

func TestRemoveMembership_ConcurrentLastTwoSuperAdminsLeaveOne_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	// Separate tenants, so the per-tenant admin roster lock cannot be what
	// serialises the two removals.
	var targets, tenants, admins [2]uuid.UUID
	for i := range targets {
		tenants[i] = seedTenant478(t, fmt.Sprintf("test-3288-race-%d", i))
		admins[i] = member3288(t, tenants[i], "admin")
		targets[i] = member3288(t, tenants[i], "viewer")
		seedSuperAdmin(t, targets[i])
	}
	codes := make(chan int, 2)
	for i := range targets {
		h := newTenantAdminRouter478(t, tenants[i], admins[i])
		body := revokeBody(targets[i], tenants[i], true)
		go func() {
			codes <- doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", body).Code
		}()
	}
	a, b := <-codes, <-codes
	if a+b != http.StatusOK+http.StatusConflict {
		t.Fatalf("codes = %d, %d; want one 200 and one 409", a, b)
	}
	if hasGrant3288(t, targets[0]) == hasGrant3288(t, targets[1]) {
		t.Error("want exactly one grant left")
	}
}
