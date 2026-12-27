//go:build integration

// Admin changes to roles and memberships, seen together with what the
// identity provider does afterwards.

package adminusers_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/adminusers"
	"github.com/mgoodric/security-atlas/internal/auth/grouprole"
	"github.com/mgoodric/security-atlas/internal/scim"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func deriveGroups(t *testing.T, tenant, user uuid.UUID, groups ...string) {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	if _, err := grouprole.NewResolver(appPool).Derive(ctx, grouprole.DeriveInput{
		UserID: user.String(), Groups: groups, Source: grouprole.SourceSCIM,
	}); err != nil {
		t.Fatalf("derive %v: %v", groups, err)
	}
}

func roleOrigin(t *testing.T, tenant, user uuid.UUID, role string) (origin string, sources int) {
	t.Helper()
	if err := adminPool.QueryRow(context.Background(),
		`SELECT COALESCE((SELECT origin FROM user_roles WHERE tenant_id = $1 AND user_id = $2 AND role = $3), ''),
		        (SELECT count(*) FROM user_role_group_sources WHERE tenant_id = $1 AND user_id = $2 AND role = $3)`,
		tenant, user.String(), role).Scan(&origin, &sources); err != nil {
		t.Fatalf("read role origin: %v", err)
	}
	return origin, sources
}

func seedGroupMapping(t *testing.T, tenant uuid.UUID, group, role string) {
	t.Helper()
	if _, err := adminPool.Exec(context.Background(),
		`INSERT INTO oidc_idp_group_mappings (tenant_id, group_ref, role) VALUES ($1, $2, $3)`,
		tenant, group, role); err != nil {
		t.Fatalf("seed mapping: %v", err)
	}
}

func TestPatchRoles_KeptRoleStaysGroupDerived(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-roles-origin-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "")
	seedGroupMapping(t, tenant, "Eng", "control_owner")
	deriveGroups(t, tenant, target, "Eng")
	h := lastAdminRouter(adminusers.New(appPool), tenant, actor)

	// The same set, then a set that only adds.
	for _, roles := range [][]string{{"control_owner"}, {"control_owner", "viewer"}} {
		patchRoles3311(t, h, target, http.StatusOK, roles...)
		if origin, sources := roleOrigin(t, tenant, target, "control_owner"); origin != "group-derived" || sources != 1 {
			t.Fatalf("after %v: origin=%q sources=%d, want group-derived/1", roles, origin, sources)
		}
	}
	if origin, _ := roleOrigin(t, tenant, target, "viewer"); origin != "manual" {
		t.Errorf("viewer origin = %q, want manual", origin)
	}
	rows := roleAudits3311(t, tenant, "user_roles_replace")
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(rows))
	}
	assertRoles3311(t, "before", rows[0].before, "control_owner")
	assertRoles3311(t, "after", rows[0].after, "control_owner", "viewer")

	deriveGroups(t, tenant, target)
	if origin, _ := roleOrigin(t, tenant, target, "control_owner"); origin != "" {
		t.Errorf("control_owner still held after leaving the group (origin %q)", origin)
	}
	if origin, _ := roleOrigin(t, tenant, target, "viewer"); origin != "manual" {
		t.Errorf("viewer lost: origin = %q", origin)
	}
}

func TestPatchRoles_EmptySetClearsEverything(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-roles-clear-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")
	seedGroupMapping(t, tenant, "Eng", "control_owner")
	deriveGroups(t, tenant, target, "Eng")
	h := lastAdminRouter(adminusers.New(appPool), tenant, actor)

	patchRoles3311(t, h, target, http.StatusOK)
	if n := countUserRoles(t, tenant, target); n != 0 {
		t.Fatalf("roles left = %d, want 0", n)
	}
	rows := roleAudits3311(t, tenant, "user_roles_replace")
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(rows))
	}
	assertRoles3311(t, "before", rows[0].before, "control_owner", "viewer")
}

// A group removal that commits after the save has read the user's roles, and
// before the save has its turn, is not undone by the save.
func TestPatchRoles_RoleRemovedMidSaveStaysRemoved(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-roles-midsave-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "")
	seedGroupMapping(t, tenant, "Eng", "control_owner")
	deriveGroups(t, tenant, target, "Eng")
	h := lastAdminRouter(adminusers.New(appPool), tenant, actor)

	// Hold the admin-roster lock, queue the removal and then the save behind
	// it, and release: they get the lock in that order.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("backend pid: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenant); err != nil {
		t.Fatalf("hold roster lock: %v", err)
	}

	removed := make(chan struct{}, 1)
	go func() {
		defer func() { removed <- struct{}{} }()
		deriveGroups(t, tenant, target)
	}()
	removalPID := waitBlockedBy3512(ctx, t, pid, removed)
	saved := make(chan int, 1)
	go func() {
		saved <- doJSON(t, h, http.MethodPatch, "/v1/admin/users/"+target.String()+"/roles",
			map[string]any{"roles": []string{"control_owner", "viewer"}}).Code
	}()
	waitBlockedBy3512(ctx, t, removalPID, saved)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	<-removed
	if got := <-saved; got != http.StatusOK {
		t.Fatalf("patch = %d, want 200", got)
	}

	if origin, _ := roleOrigin(t, tenant, target, "control_owner"); origin != "" {
		t.Errorf("control_owner is back with origin %q", origin)
	}
	rows := roleAudits3311(t, tenant, "user_roles_replace")
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(rows))
	}
	assertRoles3311(t, "after", rows[0].after, "viewer")
}

func TestPatchRoles_RoleHeldManuallyAndThroughGroup(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-roles-both-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	kept := seedMember2261(t, tenant, "active", "control_owner")
	dropped := seedMember2261(t, tenant, "active", "control_owner")
	seedGroupMapping(t, tenant, "Eng", "control_owner")
	h := lastAdminRouter(adminusers.New(appPool), tenant, actor)
	for _, id := range []uuid.UUID{kept, dropped} {
		deriveGroups(t, tenant, id, "Eng")
		if origin, sources := roleOrigin(t, tenant, id, "control_owner"); origin != "manual" || sources != 1 {
			t.Fatalf("seed: origin=%q sources=%d, want manual/1", origin, sources)
		}
	}

	patchRoles3311(t, h, kept, http.StatusOK, "control_owner", "viewer")
	if origin, sources := roleOrigin(t, tenant, kept, "control_owner"); origin != "manual" || sources != 1 {
		t.Errorf("kept: origin=%q sources=%d, want manual/1", origin, sources)
	}
	deriveGroups(t, tenant, kept)
	if origin, sources := roleOrigin(t, tenant, kept, "control_owner"); origin != "manual" || sources != 0 {
		t.Errorf("after leaving the group: origin=%q sources=%d, want manual/0", origin, sources)
	}

	patchRoles3311(t, h, dropped, http.StatusOK, "viewer")
	if origin, sources := roleOrigin(t, tenant, dropped, "control_owner"); origin != "" || sources != 0 {
		t.Errorf("dropped: origin=%q sources=%d, want none", origin, sources)
	}
}

func TestSCIMDeleteAuditNotesRemovedMembership(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-removed-delete-"+uuid.NewString()[:8])
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), `DELETE FROM scim_audit_log WHERE tenant_id = $1`, tenant)
	})
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")
	if code := revokeAs(t, tenant, actor, target, true); code != http.StatusNoContent {
		t.Fatalf("remove: %d", code)
	}
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := scim.NewStore(appPool).Delete(ctx, uuid.New(), tenant.String(), target); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var noted bool
	if err := adminPool.QueryRow(context.Background(),
		`SELECT COALESCE((detail->>'membership_removed')::boolean, false)
		   FROM scim_audit_log WHERE tenant_id = $1 AND target_user_id = $2 AND action = $3`,
		tenant, target, scim.ActionDelete).Scan(&noted); err != nil {
		t.Fatalf("read scim audit: %v", err)
	}
	if !noted {
		t.Error("the delete's audit row does not carry membership_removed")
	}
}

// A SCIM update that is already waiting on the removal when the removal commits
// still sees the removal.
func TestRemovalHoldsAgainstAConcurrentSCIMUpdate(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-removed-race-"+uuid.NewString()[:8])
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), `DELETE FROM scim_audit_log WHERE tenant_id = $1`, tenant)
	})
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	h := lastAdminRouter(adminusers.New(appPool).SetAuthPool(adminPool).SetBeforeRevokeCommitForTest(func() {
		go func() {
			_, perr := scim.NewStore(appPool).Patch(ctx, uuid.New(), tenant.String(), target,
				[]scim.PatchOperation{{Op: "replace", Path: "active", Value: []byte(`true`)}})
			done <- perr
		}()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			var waiting bool
			if err := adminPool.QueryRow(context.Background(),
				`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				   WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
				t.Errorf("read activity: %v", err)
				return
			}
			if waiting {
				return
			}
			if time.Now().After(deadline) {
				t.Error("the SCIM update never waited on the removal")
				return
			}
		}
	}), tenant, actor)

	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", rr.Code, rr.Body.String())
	}
	select {
	case perr := <-done:
		if perr != nil {
			t.Fatalf("patch: %v", perr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the SCIM update did not finish")
	}
	if got := userStatus(t, target); got != "disabled" {
		t.Errorf("status = %q, want disabled", got)
	}
}

// An identity provider cannot undo an admin's removal of a membership; only
// an admin's assign does.
func TestRemovedMembershipStaysRemovedThroughSCIM(t *testing.T) {
	skipIfNoAdminPool(t)
	type step string
	const (
		remove     step = "admin removes"
		deactivate step = "scim deactivates"
		patchOn    step = "scim patches active"
		putOn      step = "scim replaces active"
	)
	for name, steps := range map[string][]step{
		"patch after removal":                 {remove, patchOn},
		"put after removal":                   {remove, putOn},
		"removal then deactivate, reactivate": {remove, deactivate, patchOn},
		"deactivate then removal, reactivate": {deactivate, remove, patchOn},
	} {
		t.Run(name, func(t *testing.T) {
			tenant := seedTenant478(t, "test-removed-"+uuid.NewString()[:8])
			t.Cleanup(func() {
				_, _ = adminPool.Exec(context.Background(), `DELETE FROM scim_audit_log WHERE tenant_id = $1`, tenant)
			})
			actor := seedMember2261(t, tenant, "active", "admin")
			target := seedMember2261(t, tenant, "active", "viewer")
			// The replace step renames, which SCIM may do only to its own accounts.
			if _, err := adminPool.Exec(context.Background(), `UPDATE users SET scim_managed = true WHERE id = $1`, target); err != nil {
				t.Fatalf("mark scim managed: %v", err)
			}
			h := newTenantAdminRouter478(t, tenant, actor)
			if rr := revokeAs(t, tenant, actor, target, false); rr != http.StatusNoContent {
				t.Fatalf("plain revoke: %d", rr)
			}
			store := scim.NewStore(appPool)
			ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
			if err != nil {
				t.Fatal(err)
			}
			setActive := func(v string) {
				if _, err := store.Patch(ctx, uuid.New(), tenant.String(), target,
					[]scim.PatchOperation{{Op: "replace", Path: "active", Value: []byte(v)}}); err != nil {
					t.Fatalf("patch active=%s: %v", v, err)
				}
			}
			for _, s := range steps {
				switch s {
				case remove:
					if code := revokeAs(t, tenant, actor, target, true); code != http.StatusNoContent {
						t.Fatalf("remove: %d", code)
					}
				case deactivate:
					setActive(`false`)
				case patchOn:
					setActive(`true`)
				case putOn:
					if _, err := store.Replace(ctx, uuid.New(), tenant.String(), target, scim.ReplaceInput{
						UserName: target.String() + "@example.com", DisplayName: "Member", Active: true,
					}); err != nil {
						t.Fatalf("replace: %v", err)
					}
				}
			}
			if got := userStatus(t, target); got != "disabled" {
				t.Fatalf("status = %q, want disabled", got)
			}
			var held bool
			if err := adminPool.QueryRow(context.Background(),
				`SELECT COALESCE(bool_or((detail->>'membership_removed')::boolean), false)
				   FROM scim_audit_log WHERE tenant_id = $1 AND target_user_id = $2`,
				tenant, target).Scan(&held); err != nil {
				t.Fatalf("read scim audit: %v", err)
			}
			if !held {
				t.Errorf("no SCIM audit row says the membership is removed")
			}

			// An admin's assign undoes the removal, and SCIM governs again.
			rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/assign", map[string]any{
				"user_id": target.String(), "tenant_id": tenant.String(), "roles": []string{"viewer"},
			})
			if rr.Code != http.StatusOK {
				t.Fatalf("assign: %d %s", rr.Code, rr.Body.String())
			}
			// assign matches on the IdP tuple it backfills, so it reuses the row.
			if got := userStatus(t, target); got != "active" {
				t.Fatalf("status after assign = %q, want active", got)
			}
			setActive(`false`)
			setActive(`true`)
			if got := userStatus(t, target); got != "active" {
				t.Errorf("status after assign + SCIM off/on = %q, want active", got)
			}
		})
	}
}

func revokeAs(t *testing.T, tenant, actor, target uuid.UUID, removeMembership bool) int {
	t.Helper()
	h := lastAdminRouter(adminusers.New(appPool).SetAuthPool(adminPool), tenant, actor)
	return doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, removeMembership)).Code
}

func userStatus(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var s string
	if err := adminPool.QueryRow(context.Background(), `SELECT status FROM users WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatalf("read status: %v", err)
	}
	return s
}

func TestAssignAndRevoke_UnknownTenantIs404(t *testing.T) {
	skipIfNoAdminPool(t)
	home := seedTenant478(t, "test-unknown-tenant-"+uuid.NewString()[:8])
	actor := seedMember2261(t, home, "active", "admin")
	seedSuperAdmin(t, actor)
	target := seedMember2261(t, home, "active", "viewer")
	missing := uuid.New()
	t.Cleanup(func() {
		ctx := context.Background()
		for _, table := range []string{"user_roles", "me_audit_log", "users"} {
			_, _ = adminPool.Exec(ctx, `DELETE FROM `+table+` WHERE tenant_id = $1`, missing)
		}
	})
	h := newRouter478(t, home, actor, true)

	for _, c := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/admin/users/assign", map[string]any{"user_id": target.String(), "tenant_id": missing.String(), "roles": []string{"viewer"}}},
		{"/v1/admin/users/revoke", revokeBody(target, missing, false)},
		{"/v1/admin/users/revoke", revokeBody(target, missing, true)},
	} {
		if rr := doJSON(t, h, http.MethodPost, c.path, c.body); rr.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404; body = %s", c.path, rr.Code, rr.Body.String())
		}
	}
	var n int
	if err := adminPool.QueryRow(context.Background(),
		`SELECT (SELECT count(*) FROM users WHERE tenant_id = $1)
		      + (SELECT count(*) FROM user_roles WHERE tenant_id = $1)
		      + (SELECT count(*) FROM me_audit_log WHERE after->>'dest_tenant_id' = $1::text)
		      + (SELECT count(*) FROM super_admin_audit_log WHERE target_user_id = $2)`,
		missing, target).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("%d rows written for a tenant that does not exist", n)
	}
}
