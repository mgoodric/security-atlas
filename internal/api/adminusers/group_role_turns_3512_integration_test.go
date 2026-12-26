//go:build integration

// #3400, #3512 — a group grant and an admin's change of the same roles wait
// their turn on the tenant's admin-roster lock, whichever starts first.

package adminusers_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/adminusers"
	"github.com/mgoodric/security-atlas/internal/auth/grouprole"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// waitBlockedBy3512 waits until a backend other than pid is blocked by pid, or
// by one of also, and returns it. done carries the result of the call expected
// to block: one arriving first fails at once.
func waitBlockedBy3512[T any](ctx context.Context, t *testing.T, pid int, done <-chan T, also ...int) int {
	t.Helper()
	for {
		if len(done) > 0 {
			t.Fatalf("finished without waiting: %+v", <-done)
		}
		var blocked int
		if err := adminPool.QueryRow(ctx,
			`SELECT coalesce(min(pid), 0) FROM pg_stat_activity
			  WHERE pid <> $1 AND pg_blocking_pids(pid) && $2::int[]`,
			pid, append([]int{pid}, also...)).Scan(&blocked); err != nil {
			t.Fatalf("wait for a backend blocked by %d: %v", pid, err)
		}
		if blocked != 0 {
			return blocked
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// onRosterLock3512 reports whether the backend's statement is the roster
// lock. A role sees the statement text of its own sessions only, and the two
// sides use either pool.
func onRosterLock3512(ctx context.Context, t *testing.T, pid int) bool {
	t.Helper()
	for _, pool := range []*pgxpool.Pool{appPool, adminPool} {
		var yes bool
		if err := pool.QueryRow(ctx,
			`SELECT coalesce(bool_or(query ILIKE '%FOR NO KEY UPDATE%'), false)
			   FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&yes); err != nil {
			t.Fatalf("read the statement of %d: %v", pid, err)
		}
		if yes {
			return true
		}
	}
	return false
}

// inTurn3512 runs first and second so that second starts while first holds the
// admin-roster lock: an uncommitted insert of one of the roles first writes
// pauses it after it takes the lock, until second is seen waiting on it for
// that lock.
func inTurn3512(t *testing.T, tenant, user uuid.UUID, pauseRole string, first, second func() error) {
	t.Helper()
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
	if _, err := tx.Exec(ctx,
		`INSERT INTO user_roles (tenant_id, user_id, role, granted_by) VALUES ($1, $2, $3, 'test-3512')`,
		tenant, user.String(), pauseRole); err != nil {
		t.Fatalf("insert pause role: %v", err)
	}

	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first() }()
	firstPID := waitBlockedBy3512(ctx, t, pid, firstDone)
	go func() { secondDone <- second() }()
	// A second side that does not wait its turn can be seen blocked by the
	// pause instead, and is reported below.
	secondPID := waitBlockedBy3512(ctx, t, firstPID, secondDone, pid)
	if !onRosterLock3512(ctx, t, secondPID) {
		t.Errorf("second side is waiting, but not for the admin-roster lock")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("release pause: %v", err)
	}
	if err := <-firstDone; err != nil {
		t.Errorf("first: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Errorf("second: %v", err)
	}
}

// rolesAndSources3512 maps each role the user holds to its origin, plus
// "+group" when a group source is recorded for it.
func rolesAndSources3512(t *testing.T, tenant, user uuid.UUID) map[string]string {
	t.Helper()
	rows, err := adminPool.Query(context.Background(),
		`SELECT ur.role, ur.origin || CASE WHEN EXISTS (
		        SELECT 1 FROM user_role_group_sources s
		         WHERE s.tenant_id = ur.tenant_id AND s.user_id = ur.user_id AND s.role = ur.role)
		        THEN '+group' ELSE '' END
		   FROM user_roles ur WHERE ur.tenant_id = $1 AND ur.user_id = $2`,
		tenant, user.String())
	if err != nil {
		t.Fatalf("read roles: %v", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var role, origin string
		if err := rows.Scan(&role, &origin); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out[role] = origin
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

func TestGroupGrantAndAdminChange_TakeTurns_3512(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant := seedTenant478(t, "test-3512-turns-"+uuid.NewString()[:8])
	t.Cleanup(func() {
		for _, table := range []string{"group_role_audit_log", "oidc_idp_group_mappings"} {
			_, _ = adminPool.Exec(context.Background(), fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = $1`, table), tenant)
		}
	})
	for group, role := range map[string]string{"Auditors": "auditor", "Viewers": "viewer"} {
		if _, err := adminPool.Exec(context.Background(),
			`INSERT INTO oidc_idp_group_mappings (tenant_id, group_ref, role) VALUES ($1, $2, $3)`,
			tenant, group, role); err != nil {
			t.Fatalf("seed mapping: %v", err)
		}
	}
	actor := seedMember2261(t, tenant, "active", "admin")
	assignRouter := newTenantAdminRouter478(t, tenant, actor)
	patchRouter := lastAdminRouter(adminusers.New(appPool), tenant, actor)
	resolver := grouprole.NewResolver(appPool)

	groupGrant := func(user uuid.UUID) func() error {
		return func() error {
			ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			_, err = resolver.Derive(ctx, grouprole.DeriveInput{
				UserID: user.String(), Groups: []string{"Auditors", "Viewers"}, Source: grouprole.SourceSCIM,
			})
			return err
		}
	}
	request := func(h http.Handler, method, path string, body map[string]any) func() error {
		return func() error {
			if rr := doJSON(t, h, method, path, body); rr.Code != http.StatusOK {
				return fmt.Errorf("status = %d; body = %s", rr.Code, rr.Body.String())
			}
			return nil
		}
	}
	assign := func(user uuid.UUID) func() error {
		return request(assignRouter, http.MethodPost, "/v1/admin/users/assign", map[string]any{
			"user_id": user.String(), "tenant_id": tenant.String(), "roles": []string{"viewer", "auditor"},
		})
	}
	// The replacement keeps viewer and drops auditor.
	replace := func(user uuid.UUID) func() error {
		return request(patchRouter, http.MethodPatch, "/v1/admin/users/"+user.String()+"/roles",
			map[string]any{"roles": []string{"viewer", "grc_engineer"}})
	}

	for name, tc := range map[string]struct {
		admin      func(uuid.UUID) func() error
		groupFirst bool
		want       map[string]string
	}{
		"group grant then assign": {assign, true, map[string]string{
			"auditor": "group-derived+group", "viewer": "group-derived+group"}},
		"assign then group grant": {assign, false, map[string]string{
			"auditor": "manual+group", "viewer": "manual+group"}},
		"group grant then replacement": {replace, true, map[string]string{
			"viewer": "group-derived+group", "grc_engineer": "manual"}},
		"replacement then group grant": {replace, false, map[string]string{
			"viewer": "manual+group", "grc_engineer": "manual", "auditor": "group-derived+group"}},
	} {
		t.Run(name, func(t *testing.T) {
			for round := 0; round < 3 && !t.Failed(); round++ {
				user := seedMember2261(t, tenant, "active", "")
				first, second := groupGrant(user), tc.admin(user)
				// Both sides insert viewer, so it pauses either one.
				if !tc.groupFirst {
					first, second = second, first
				}
				inTurn3512(t, tenant, user, "viewer", first, second)
				if got := rolesAndSources3512(t, tenant, user); !maps.Equal(got, tc.want) {
					t.Errorf("round %d: roles = %v, want %v", round, got, tc.want)
				}
			}
		})
	}
}
