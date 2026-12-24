//go:build integration

package adminusers_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
)

// The only grant sits on an account that already cannot sign in: removing its
// membership takes no working super_admin away, so it is not refused. The
// grant stays, because ending it would leave nothing to restore.
func TestRemoveMembership_SoleGrantOnUnusableAccount(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-status-sole")
	admin := member3288(t, tenant, "admin")
	target := member3288(t, tenant, "viewer")
	deactivate3288(t, target)
	seedSuperAdmin(t, target)

	rr := doJSON(t, newTenantAdminRouter478(t, tenant, admin), http.MethodPost,
		"/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusOK {
		t.Fatalf("remove = %d %s, want 200", rr.Code, rr.Body)
	}
	if got := grantOutcome3288(t, rr.Body.Bytes()); got != "held_no_sign_in" {
		t.Errorf("outcome = %q, want held_no_sign_in", got)
	}
	if !hasGrant3288(t, target) || status3288(t, target) != "disabled" {
		t.Error("want the membership removed and the grant kept")
	}
}

// A grant made while a removal is under way is seen by the removal: it takes
// the super_admin lock before it reads whether the account holds a grant.
func TestRemoveMembership_ReadsTheGrantUnderTheLock(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	tenant := seedTenant478(t, "test-grant-under-lock")
	admin := member3288(t, tenant, "admin")
	target := member3288(t, tenant, "viewer")
	other := member3288(t, tenant, "viewer")
	seedSuperAdmin(t, other)
	router := newTenantAdminRouter478(t, tenant, admin)

	ctx := context.Background()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := superadmin.Lock(ctx, tx); err != nil {
		t.Fatalf("lock: %v", err)
	}

	done := make(chan int, 1)
	var body []byte
	go func() {
		rr := doJSON(t, router, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
		body = rr.Body.Bytes()
		done <- rr.Code
	}()
	if !waitDemoteLockWaiterOr(t, done) {
		t.Fatal("the removal did not wait for the super_admin lock")
	}
	seedSuperAdmin(t, target)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if code := <-done; code != http.StatusOK {
		t.Fatalf("remove = %d %s, want 200", code, body)
	}
	if got := grantOutcome3288(t, body); got != "ended" {
		t.Errorf("outcome = %q, want ended", got)
	}
	if hasGrant3288(t, target) {
		t.Error("a grant was left on the removed account")
	}
}
