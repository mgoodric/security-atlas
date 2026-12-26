//go:build integration

// #3311 — every role change through the admin API records the roles before and
// after in me_audit_log, in the transaction that makes it.

package adminusers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/adminusers"
)

type roleAudit3311 struct {
	actor         uuid.UUID
	before, after map[string]any
}

func roleAudits3311(t *testing.T, tenant uuid.UUID, action string) []roleAudit3311 {
	t.Helper()
	rows, err := adminPool.Query(context.Background(),
		`SELECT user_id, before, after FROM me_audit_log
		  WHERE tenant_id = $1 AND action = $2 ORDER BY occurred_at, id`, tenant, action)
	if err != nil {
		t.Fatalf("read audit rows: %v", err)
	}
	defer rows.Close()
	var out []roleAudit3311
	for rows.Next() {
		var a roleAudit3311
		var before, after []byte
		if err := rows.Scan(&a.actor, &before, &after); err != nil {
			t.Fatalf("scan audit row: %v", err)
		}
		if err := json.Unmarshal(before, &a.before); err != nil {
			t.Fatalf("before: %v", err)
		}
		if err := json.Unmarshal(after, &a.after); err != nil {
			t.Fatalf("after: %v", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate audit rows: %v", err)
	}
	return out
}

func assertRoles3311(t *testing.T, label string, blob map[string]any, want ...string) {
	t.Helper()
	list, ok := blob["roles"].([]any)
	if !ok {
		t.Fatalf("%s.roles = %#v, want a JSON array", label, blob["roles"])
	}
	got := []string{}
	for _, v := range list {
		got = append(got, v.(string))
	}
	if !slices.Equal(got, append([]string{}, want...)) {
		t.Errorf("%s.roles = %v, want %v", label, got, want)
	}
}

func patchRoles3311(t *testing.T, h http.Handler, target uuid.UUID, want int, roles ...string) {
	t.Helper()
	rr := doJSON(t, h, http.MethodPatch, "/v1/admin/users/"+target.String()+"/roles",
		map[string]any{"roles": append([]string{}, roles...)})
	if rr.Code != want {
		t.Fatalf("patch %v: status = %d, want %d; body = %s", roles, rr.Code, want, rr.Body.String())
	}
}

func TestPatchRoles_AuditsBeforeAndAfter_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3311-patch-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")
	h := lastAdminRouter(adminusers.New(appPool), tenant, actor)

	patchRoles3311(t, h, target, http.StatusOK, "grc_engineer", "auditor")
	// The same set, reordered and repeated, is not a change.
	patchRoles3311(t, h, target, http.StatusOK, "auditor", "grc_engineer", "auditor")

	rows := roleAudits3311(t, tenant, "user_roles_replace")
	if len(rows) != 1 {
		t.Fatalf("user_roles_replace rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.actor != actor {
		t.Errorf("actor = %s, want %s", got.actor, actor)
	}
	assertRoles3311(t, "before", got.before, "viewer")
	assertRoles3311(t, "after", got.after, "auditor", "grc_engineer")
	wantAfter := map[string]any{
		"target_user_id": target.String(),
		"dest_tenant_id": tenant.String(),
		"cross_tenant":   false,
		"roles":          []any{"auditor", "grc_engineer"},
	}
	if !reflect.DeepEqual(got.after, wantAfter) {
		t.Errorf("after = %v, want %v", got.after, wantAfter)
	}
	if got.before["target_user_id"] != target.String() {
		t.Errorf("before.target_user_id = %v, want %s", got.before["target_user_id"], target)
	}

	patchRoles3311(t, h, target, http.StatusOK)
	rows = roleAudits3311(t, tenant, "user_roles_replace")
	if len(rows) != 2 {
		t.Fatalf("after clearing, rows = %d, want 2", len(rows))
	}
	assertRoles3311(t, "before", rows[1].before, "auditor", "grc_engineer")
	assertRoles3311(t, "after", rows[1].after)
}

func TestPatchRoles_RefusedChangeWritesNoRow_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3311-refused-"+uuid.NewString()[:8])
	other := seedTenant478(t, "test-3311-other-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "")
	lastAdmin := seedMember2261(t, tenant, "active", "admin")
	foreign := seedMember2261(t, other, "active", "viewer")
	h := lastAdminRouter(adminusers.New(appPool), tenant, actor)

	patchRoles3311(t, h, lastAdmin, http.StatusConflict, "viewer")
	patchRoles3311(t, h, foreign, http.StatusNotFound, "admin")

	if rows := roleAudits3311(t, tenant, "user_roles_replace"); len(rows) != 0 {
		t.Errorf("refused changes wrote %d rows", len(rows))
	}
	if got := liveRoles2503(t, tenant, lastAdmin); !slices.Equal(got, []string{"admin"}) {
		t.Errorf("last admin roles = %v, want [admin]", got)
	}
}

// The row and the change share a transaction: when the row cannot be written,
// the roles stay as they were.
func TestPatchRoles_AuditFailureRollsBackChange_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	ctx := context.Background()
	tenant := seedTenant478(t, "test-3311-rollback-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")
	h := lastAdminRouter(adminusers.New(appPool), tenant, actor)

	for _, stmt := range []string{
		`CREATE OR REPLACE FUNCTION test_3311_fail() RETURNS trigger LANGUAGE plpgsql
		 AS $$ BEGIN RAISE EXCEPTION 'test_3311'; END $$`,
		`CREATE TRIGGER test_3311_fail BEFORE INSERT ON me_audit_log FOR EACH ROW
		 WHEN (NEW.tenant_id = '` + tenant.String() + `') EXECUTE FUNCTION test_3311_fail()`,
	} {
		if _, err := adminPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("install failing trigger: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = adminPool.Exec(ctx, `DROP TRIGGER IF EXISTS test_3311_fail ON me_audit_log`)
		_, _ = adminPool.Exec(ctx, `DROP FUNCTION IF EXISTS test_3311_fail()`)
	})

	patchRoles3311(t, h, target, http.StatusInternalServerError, "auditor")
	if got := liveRoles2503(t, tenant, target); !slices.Equal(got, []string{"viewer"}) {
		t.Errorf("roles = %v, want [viewer]", got)
	}
}

func TestAssignAndRevoke_AuditBeforeAndAfter_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3311-assign-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")
	h := newTenantAdminRouter478(t, tenant, actor)

	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/assign", map[string]any{
		"user_id": target.String(), "tenant_id": tenant.String(), "roles": []string{"auditor", "viewer"},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("assign status = %d; body = %s", rr.Code, rr.Body.String())
	}
	var resp adminusers.AssignResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// A seeded member has no IdP tuple, so assign keys the row it already is.
	member := uuid.MustParse(resp.UserID)
	rows := roleAudits3311(t, tenant, "user_tenant_assign")
	if len(rows) != 1 {
		t.Fatalf("user_tenant_assign rows = %d, want 1", len(rows))
	}
	held := liveRoles2503(t, tenant, member)
	assertRoles3311(t, "after", rows[0].after, held...)
	if member == target {
		assertRoles3311(t, "before", rows[0].before, "viewer")
	} else {
		t.Fatalf("assign wrote a second account %s for %s", member, target)
	}

	rr = doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d; body = %s", rr.Code, rr.Body.String())
	}
	rows = roleAudits3311(t, tenant, "user_tenant_revoke")
	if len(rows) != 1 {
		t.Fatalf("user_tenant_revoke rows = %d, want 1", len(rows))
	}
	assertRoles3311(t, "before", rows[0].before, held...)
	assertRoles3311(t, "after", rows[0].after)
	if rows[0].after["membership_removed"] != true {
		t.Errorf("after.membership_removed = %v, want true", rows[0].after["membership_removed"])
	}
}

// A role granted without the roster lock (as a group mapping grants one) after
// the replacement has started is removed by it, so before must name it: here
// the request asks for exactly what the user held when it arrived.
func TestPatchRoles_BeforeIncludesRoleAddedMeanwhile_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3311-meanwhile-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")
	h := adminusers.New(appPool).SetBeforeRolesReplaceForTest(func() {
		if _, err := adminPool.Exec(context.Background(),
			`INSERT INTO user_roles (tenant_id, user_id, role, granted_by) VALUES ($1, $2, 'auditor', 'test-meanwhile')`,
			tenant, target.String()); err != nil {
			t.Errorf("grant meanwhile: %v", err)
		}
	})

	patchRoles3311(t, lastAdminRouter(h, tenant, actor), target, http.StatusOK, "viewer")

	rows := roleAudits3311(t, tenant, "user_roles_replace")
	if len(rows) != 1 {
		t.Fatalf("user_roles_replace rows = %d, want 1", len(rows))
	}
	assertRoles3311(t, "before", rows[0].before, "auditor", "viewer")
	assertRoles3311(t, "after", rows[0].after, "viewer")
}

// An assign waits for a replacement in flight, so its row's after is what the
// user ends up holding.
func TestAssign_WaitsForRoleReplacement_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3311-serial-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")

	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	h := adminusers.New(appPool).SetBeforeRolesReplaceForTest(func() {
		close(paused)
		<-release
	})

	patched := make(chan int, 1)
	go func() {
		patched <- doJSON(t, lastAdminRouter(h, tenant, actor), http.MethodPatch,
			"/v1/admin/users/"+target.String()+"/roles", map[string]any{"roles": []string{"auditor"}}).Code
	}()
	<-paused

	assigned := make(chan int, 1)
	go func() {
		assigned <- doJSON(t, newTenantAdminRouter478(t, tenant, actor), http.MethodPost, "/v1/admin/users/assign",
			map[string]any{"user_id": target.String(), "tenant_id": tenant.String(), "roles": []string{"control_owner"}}).Code
	}()
	if !waitRosterLockWaiterOr(t, assigned) {
		t.Error("the assign did not wait for the replacement")
	}
	unblock()
	if got := <-patched; got != http.StatusOK {
		t.Fatalf("patch = %d, want 200", got)
	}
	if got := <-assigned; got != http.StatusOK {
		t.Fatalf("assign = %d, want 200", got)
	}

	rows := roleAudits3311(t, tenant, "user_tenant_assign")
	if len(rows) != 1 {
		t.Fatalf("user_tenant_assign rows = %d, want 1", len(rows))
	}
	assertRoles3311(t, "before", rows[0].before, "auditor")
	assertRoles3311(t, "after", rows[0].after, "auditor", "control_owner")
}

func TestAssign_RecordsMembershipRestored_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3311-restore-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "viewer")
	h := newTenantAdminRouter478(t, tenant, actor)
	assign := func() {
		t.Helper()
		rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/assign", map[string]any{
			"user_id": target.String(), "tenant_id": tenant.String(), "roles": []string{"viewer"},
		})
		if rr.Code != http.StatusOK {
			t.Fatalf("assign status = %d; body = %s", rr.Code, rr.Body.String())
		}
	}

	assign()
	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d; body = %s", rr.Code, rr.Body.String())
	}
	assign()

	rows := roleAudits3311(t, tenant, "user_tenant_assign")
	if len(rows) != 2 {
		t.Fatalf("user_tenant_assign rows = %d, want 2", len(rows))
	}
	if _, ok := rows[0].after["membership_restored"]; ok {
		t.Errorf("active member: after = %v, want no membership_restored", rows[0].after)
	}
	if rows[1].after["membership_restored"] != true {
		t.Errorf("after.membership_restored = %v, want true", rows[1].after["membership_restored"])
	}
}

func platformRoles3311(t *testing.T, actor uuid.UUID, action string) map[string]any {
	t.Helper()
	var blob []byte
	if err := adminPool.QueryRow(context.Background(),
		`SELECT payload_json FROM super_admin_audit_log WHERE actor_user_id = $1 AND action = $2`,
		actor, action).Scan(&blob); err != nil {
		t.Fatalf("read platform row: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(blob, &out); err != nil {
		t.Fatalf("payload: %v", err)
	}
	return out
}

// A change in another tenant: the actor's row holds the request only, the
// platform row the roles before and after.
func TestCrossTenantChange_RolesOnlyInPlatformLog_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	session := seedTenant478(t, "test-3311-xs-"+uuid.NewString()[:8])
	dest := seedTenant478(t, "test-3311-xd-"+uuid.NewString()[:8])
	actor := seedMember2261(t, session, "active", "")
	seedSuperAdmin(t, actor)
	target := seedMember2261(t, dest, "active", "viewer")
	h := newRouter478(t, session, actor, true)

	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, dest, true))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d; body = %s", rr.Code, rr.Body.String())
	}
	rows := roleAudits3311(t, session, "user_tenant_revoke")
	if len(rows) != 1 {
		t.Fatalf("user_tenant_revoke rows = %d, want 1", len(rows))
	}
	want := map[string]any{
		"target_user_id": target.String(), "dest_tenant_id": dest.String(),
		"roles": nil, "cross_tenant": true,
	}
	if !reflect.DeepEqual(rows[0].after, want) || len(rows[0].before) != 0 {
		t.Errorf("actor's row: before = %v, after = %v; want {} and %v", rows[0].before, rows[0].after, want)
	}
	platform := platformRoles3311(t, actor, "user_tenant_revoke")
	assertRoles3311(t, "roles_before", map[string]any{"roles": platform["roles_before"]}, "viewer")
	assertRoles3311(t, "roles_after", map[string]any{"roles": platform["roles_after"]})
	if platform["membership_removed"] != true {
		t.Errorf("platform membership_removed = %v, want true", platform["membership_removed"])
	}
}

func TestCrossTenantAssign_ActorRowHoldsRequestedRoles_3311(t *testing.T) {
	skipIfNoAdminPool(t)
	session := seedTenant478(t, "test-3311-as-"+uuid.NewString()[:8])
	dest := seedTenant478(t, "test-3311-ad-"+uuid.NewString()[:8])
	actor := seedMember2261(t, session, "active", "")
	seedSuperAdmin(t, actor)
	// One principal, a member of dest already.
	sub := "sub-" + uuid.NewString()
	email := "test-3311-" + uuid.NewString()[:8] + "@example.com"
	origin := seedUser478(t, session, email, "Target", "https://idp.test/", sub)
	member := seedUser478(t, dest, email, "Target", "https://idp.test/", sub)
	seedUserRole(t, dest, member.String(), "viewer")

	rr := doJSON(t, newRouter478(t, session, actor, true), http.MethodPost, "/v1/admin/users/assign",
		map[string]any{"user_id": origin.String(), "tenant_id": dest.String(), "roles": []string{"auditor"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("assign status = %d; body = %s", rr.Code, rr.Body.String())
	}
	rows := roleAudits3311(t, session, "user_tenant_assign")
	if len(rows) != 1 {
		t.Fatalf("user_tenant_assign rows = %d, want 1", len(rows))
	}
	want := map[string]any{
		"target_user_id": member.String(), "dest_tenant_id": dest.String(),
		"roles": []any{"auditor"}, "cross_tenant": true,
	}
	if !reflect.DeepEqual(rows[0].after, want) || len(rows[0].before) != 0 {
		t.Errorf("actor's row: before = %v, after = %v; want {} and %v", rows[0].before, rows[0].after, want)
	}
	platform := platformRoles3311(t, actor, "user_tenant_assign")
	assertRoles3311(t, "roles_before", map[string]any{"roles": platform["roles_before"]}, "viewer")
	assertRoles3311(t, "roles_after", map[string]any{"roles": platform["roles_after"]}, "auditor", "viewer")
}

// Re-enabling a member of another tenant is recorded in the platform log only;
// the actor's row holds the request (#3400).
func TestCrossTenantAssign_RecordsMembershipRestored_3400(t *testing.T) {
	skipIfNoAdminPool(t)
	session := seedTenant478(t, "test-3400-rs-"+uuid.NewString()[:8])
	dest := seedTenant478(t, "test-3400-rd-"+uuid.NewString()[:8])
	actor := seedMember2261(t, session, "active", "")
	seedSuperAdmin(t, actor)
	sub := "sub-" + uuid.NewString()
	email := "test-3400-" + uuid.NewString()[:8] + "@example.com"
	origin := seedUser478(t, session, email, "Target", "https://idp.test/", sub)
	member := seedUser478(t, dest, email, "Target", "https://idp.test/", sub)
	seedUserRole(t, dest, member.String(), "viewer")
	h := newRouter478(t, session, actor, true)

	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(member, dest, true))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d; body = %s", rr.Code, rr.Body.String())
	}
	rr = doJSON(t, h, http.MethodPost, "/v1/admin/users/assign",
		map[string]any{"user_id": origin.String(), "tenant_id": dest.String(), "roles": []string{"auditor"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("assign status = %d; body = %s", rr.Code, rr.Body.String())
	}

	var active bool
	if err := adminPool.QueryRow(context.Background(),
		`SELECT status = 'active' AND membership_removed_at IS NULL FROM users WHERE id = $1`,
		member).Scan(&active); err != nil {
		t.Fatalf("read member: %v", err)
	}
	if !active {
		t.Error("member was not re-enabled")
	}
	platform := platformRoles3311(t, actor, "user_tenant_assign")
	if platform["membership_restored"] != true {
		t.Errorf("platform membership_restored = %v, want true", platform["membership_restored"])
	}
	rows := roleAudits3311(t, session, "user_tenant_assign")
	if len(rows) != 1 {
		t.Fatalf("user_tenant_assign rows = %d, want 1", len(rows))
	}
	want := map[string]any{
		"target_user_id": member.String(), "dest_tenant_id": dest.String(),
		"roles": []any{"auditor"}, "cross_tenant": true,
	}
	if !reflect.DeepEqual(rows[0].after, want) {
		t.Errorf("actor's row: after = %v, want %v", rows[0].after, want)
	}
}
