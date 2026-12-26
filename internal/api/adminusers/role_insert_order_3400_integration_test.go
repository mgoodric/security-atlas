//go:build integration

// #3400 — assign and role replacement insert roles in sorted order, as the
// group-role resolver does, so adding the same roles at the same time does not
// deadlock.

package adminusers_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/adminusers"
)

// raceSortedGrant3400 grants roles (sorted) to user in its own transaction, as
// a group-role grant does without the roster lock: it inserts the first role,
// starts request, waits for request to block on that row, then inserts the
// rest. Both sides must succeed.
func raceSortedGrant3400(t *testing.T, tenant, user uuid.UUID, roles []string, request func() (int, string)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	insert := func(role string) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO user_roles (tenant_id, user_id, role, granted_by) VALUES ($1, $2, $3, 'test-3400')
			 ON CONFLICT (tenant_id, user_id, role) DO NOTHING`,
			tenant, user.String(), role)
		return err
	}
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("backend pid: %v", err)
	}
	if err := insert(roles[0]); err != nil {
		t.Fatalf("insert %s: %v", roles[0], err)
	}

	type result struct {
		code int
		body string
	}
	done := make(chan result, 1)
	go func() {
		code, body := request()
		done <- result{code, body}
	}()

	for blocked := 0; blocked == 0; {
		if len(done) > 0 {
			r := <-done
			t.Fatalf("request did not wait for the grant: status = %d; body = %s", r.code, r.body)
		}
		if err := adminPool.QueryRow(ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`,
			pid).Scan(&blocked); err != nil {
			t.Fatalf("wait for the request to block: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	for _, role := range roles[1:] {
		if err := insert(role); err != nil {
			t.Errorf("concurrent grant of %s: %v", role, err)
			break
		}
	}
	if !t.Failed() {
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("commit concurrent grant: %v", err)
		}
	} else {
		_ = tx.Rollback(ctx)
	}
	if r := <-done; r.code != http.StatusOK {
		t.Errorf("request status = %d; body = %s", r.code, r.body)
	}
	if got := liveRoles2503(t, tenant, user); !slices.Equal(got, roles) {
		t.Errorf("roles = %v, want %v", got, roles)
	}
}

func TestAssign_InsertsRolesInSortedOrder_3400(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3400-assign-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	target := seedMember2261(t, tenant, "active", "")
	h := newTenantAdminRouter478(t, tenant, actor)

	raceSortedGrant3400(t, tenant, target, []string{"auditor", "viewer"}, func() (int, string) {
		rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/assign", map[string]any{
			"user_id": target.String(), "tenant_id": tenant.String(), "roles": []string{"viewer", "auditor"},
		})
		return rr.Code, rr.Body.String()
	})
}

// The replacement collects the requested roles in a map, so an unsorted insert
// order differs from run to run; several rounds make one show. The request
// names admin, the role the other side holds, last: map iteration tends to
// follow insertion order from a random start, so an unsorted loop then rarely
// begins with admin.
func TestPatchRoles_InsertsRolesInSortedOrder_3400(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3400-patch-"+uuid.NewString()[:8])
	actor := seedMember2261(t, tenant, "active", "admin")
	h := lastAdminRouter(adminusers.New(appPool), tenant, actor)
	roles := []string{"admin", "auditor", "control_owner", "grc_engineer", "viewer"}

	requested := []string{"auditor", "control_owner", "grc_engineer", "viewer", "admin"}

	for round := 0; round < 5 && !t.Failed(); round++ {
		target := seedMember2261(t, tenant, "active", "")
		raceSortedGrant3400(t, tenant, target, roles, func() (int, string) {
			rr := doJSON(t, h, http.MethodPatch, "/v1/admin/users/"+target.String()+"/roles",
				map[string]any{"roles": requested})
			return rr.Code, rr.Body.String()
		})
	}
}
