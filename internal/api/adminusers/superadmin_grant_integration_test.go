//go:build integration

// #3288: removing a membership ends a super_admin grant on that account, and
// re-adding an account that still holds one needs a super_admin.
package adminusers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/adminusers"
	"github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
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

// deactivate3288 leaves status 'active' and clears active: the account cannot
// sign in.
func deactivate3288(t *testing.T, userID uuid.UUID) {
	t.Helper()
	if _, err := adminPool.Exec(context.Background(),
		`UPDATE users SET active = false WHERE id = $1`, userID); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
}

// A second grant on an account that cannot sign in, by either column, is not a
// super_admin anyone can use.
func TestRemoveMembership_LastUsableSuperAdminRefused_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-last")
	admin := member3288(t, tenant, "admin")
	target := member3288(t, tenant, "admin")
	seedSuperAdmin(t, target)
	seedSuperAdmin(t, seedMember2261(t, tenant, "disabled", "viewer"))
	inactive := member3288(t, tenant, "viewer")
	deactivate3288(t, inactive)
	seedSuperAdmin(t, inactive)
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

// The outcome is about this account's grant, so a grant the person holds on
// another account, usable or not, changes nothing.
func TestAssign_NotRestoredWhateverAnotherAccountHolds_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	for _, status := range []string{"active", "disabled"} {
		t.Run(status, func(t *testing.T) {
			isolateSuperAdmins(t)
			tenant := seedTenant478(t, "test-3288-sib")
			other := seedTenant478(t, "test-3288-sib-other")
			admin := member3288(t, tenant, "admin")
			subject := uuid.NewString()
			target := seedUser478(t, tenant, "t-"+subject+"@example.com", "T", "urn:test", subject)
			sib := seedUser478(t, other, "s-"+subject+"@example.com", "S", "urn:test", subject)
			if _, err := adminPool.Exec(context.Background(),
				`UPDATE users SET status = $2 WHERE id = $1`, sib, status); err != nil {
				t.Fatalf("set status: %v", err)
			}
			seedSuperAdmin(t, target)
			seedSuperAdmin(t, sib)
			// So that removing target is not removing the last usable grant.
			seedSuperAdmin(t, member3288(t, other, "admin"))
			h := newTenantAdminRouter478(t, tenant, admin)

			rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
			if rr.Code != http.StatusOK {
				t.Fatalf("remove = %d %s, want 200", rr.Code, rr.Body)
			}
			rr = doJSON(t, h, http.MethodPost, "/v1/admin/users/assign", assignBody3288(target, tenant))
			if rr.Code != http.StatusOK {
				t.Fatalf("restore = %d %s, want 200", rr.Code, rr.Body)
			}
			if got := grantOutcome3288(t, rr.Body.Bytes()); got != "not_restored" {
				t.Errorf("restore outcome = %q, want not_restored", got)
			}
			if me, _ := auditOutcome3288(t, tenant, target, "user_tenant_assign", "not_restored"); me != 1 {
				t.Errorf("audit rows saying not_restored = %d, want 1", me)
			}
		})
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

// Without the BYPASSRLS pool the other super_admins cannot be counted.
func TestRemoveMembership_GrantHolderWithoutAuthPool_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-nopool")
	admin := member3288(t, tenant, "admin")
	target := member3288(t, tenant, "viewer")
	seedSuperAdmin(t, member3288(t, tenant, "viewer"))
	seedSuperAdmin(t, target)

	rr := doJSON(t, lastAdminRouter(adminusers.New(appPool), tenant, admin), http.MethodPost,
		"/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("remove without auth pool = %d %s, want 503", rr.Code, rr.Body)
	}
	if !hasGrant3288(t, target) || status3288(t, target) != "active" || countUserRoles(t, tenant, target) != 1 {
		t.Error("refused removal changed the account")
	}
}

// The external audit stream says what a re-add did about the grant.
func TestAssign_ExternalAuditEventCarriesGrant_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-sink")
	admin := member3288(t, tenant, "admin")
	target := seedMember2261(t, tenant, "disabled", "viewer")
	seedSuperAdmin(t, target)

	var out bytes.Buffer
	external, err := sink.New(sink.Options{Writer: &out, HMACKey: bytes.Repeat([]byte("k"), sink.MinHMACKeyLen)})
	if err != nil {
		t.Fatalf("sink: %v", err)
	}
	sink.SetDefault(external)
	t.Cleanup(func() { sink.SetDefault(nil) })

	rr := doJSON(t, newRouter478(t, tenant, admin, true), http.MethodPost,
		"/v1/admin/users/assign", assignBody3288(target, tenant))
	if rr.Code != http.StatusOK {
		t.Fatalf("restore = %d %s, want 200", rr.Code, rr.Body)
	}
	if err := external.Shutdown(context.Background()); err != nil {
		t.Fatalf("drain sink: %v", err)
	}
	if !strings.Contains(out.String(), `"super_admin_grant":"restored"`) {
		t.Errorf("external event lacks the grant outcome: %s", out.String())
	}
}

// Assigning an account that is disabled and still holds a grant takes a
// super_admin.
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

// Re-adding sets status only, so an account with active = false still cannot
// sign in: the response must not say its grant is back in use.
func TestAssign_GrantHolderStillCannotSignIn_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-3288-inactive")
	admin := member3288(t, tenant, "admin")
	target := seedMember2261(t, tenant, "disabled", "viewer")
	deactivate3288(t, target)
	seedSuperAdmin(t, target)

	rr := doJSON(t, newRouter478(t, tenant, admin, true), http.MethodPost,
		"/v1/admin/users/assign", assignBody3288(target, tenant))
	if rr.Code != http.StatusOK {
		t.Fatalf("super_admin restore = %d %s, want 200", rr.Code, rr.Body)
	}
	if got := grantOutcome3288(t, rr.Body.Bytes()); got != "held_no_sign_in" {
		t.Errorf("restore outcome = %q, want held_no_sign_in", got)
	}
	if me, platform := auditOutcome3288(t, tenant, target, "user_tenant_assign", "held_no_sign_in"); me != 1 || platform != 1 {
		t.Errorf("restore audit rows me=%d platform=%d, want 1/1", me, platform)
	}
}

// waitDemoteLockWaiterOr waits until a backend is blocked on the super_admin
// advisory lock, or until done fires. It reports whether it saw the waiter.
func waitDemoteLockWaiterOr(t *testing.T, done <-chan int) bool {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if len(done) > 0 {
			return false
		}
		var n int
		if err := appPool.QueryRow(context.Background(),
			`SELECT count(*) FROM pg_locks
			  WHERE locktype = 'advisory' AND NOT granted
			    AND classid = $1::int::oid AND objid = 0 AND objsubid = 2`,
			int32(advisorylock.SuperAdminDemote)).Scan(&n); err != nil {
			t.Fatalf("poll pg_locks: %v", err)
		}
		if n > 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no backend waiting on the super_admin lock within 15s")
	return false
}

// Two removals of the last two super_admins. The first has counted the other
// and not committed; the second must wait for it, then find no other and
// refuse. Without the lock both count two and both commit, leaving none.
func TestRemoveMembership_ConcurrentLastTwoSuperAdminsLeaveOne_3288(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	// Separate tenants, so the per-tenant admin roster lock cannot be what
	// serialises the two removals.
	pausing, paused, release := pausedRevoker(t)
	// The second has no hook: a shared one would block it outside the database.
	handlers := [2]*adminusers.Handler{
		pausing.SetAuthPool(adminPool),
		adminusers.New(appPool).SetAuthPool(adminPool),
	}
	// Released before the seed cleanups, which would block on the open tx.
	defer release()
	var targets [2]uuid.UUID
	var removals [2]func() int
	for i := range targets {
		tenant := seedTenant478(t, fmt.Sprintf("test-3288-race-%d", i))
		admin := member3288(t, tenant, "admin")
		targets[i] = member3288(t, tenant, "viewer")
		seedSuperAdmin(t, targets[i])
		router, body := lastAdminRouter(handlers[i], tenant, admin), revokeBody(targets[i], tenant, true)
		removals[i] = func() int {
			return doJSON(t, router, http.MethodPost, "/v1/admin/users/revoke", body).Code
		}
	}

	first, second := make(chan int, 1), make(chan int, 1)
	go func() { first <- removals[0]() }()
	select {
	case <-paused:
	case code := <-first:
		t.Fatalf("first removal = %d before reaching its commit", code)
	}
	go func() { second <- removals[1]() }()
	waited := waitDemoteLockWaiterOr(t, second)
	release()

	if a, b := <-first, <-second; a != http.StatusOK || b != http.StatusConflict {
		t.Errorf("codes = %d, %d; want 200 then 409", a, b)
	}
	if !waited {
		t.Error("the second removal did not wait for the super_admin lock")
	}
	if hasGrant3288(t, targets[0]) || !hasGrant3288(t, targets[1]) {
		t.Error("want only the second account's grant left")
	}
}
