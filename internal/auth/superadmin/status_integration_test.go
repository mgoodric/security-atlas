//go:build integration

package superadmin_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
)

var unusableShapes = map[string]string{
	"status disabled": `UPDATE users SET status = 'disabled' WHERE id = $1`,
	"inactive":        `UPDATE users SET active = false WHERE id = $1`,
}

func TestIntegrationDBChecker_UnusableAccount(t *testing.T) {
	pool := openAdminPool(t)
	c := superadmin.NewDBChecker(pool)
	for name, disable := range unusableShapes {
		t.Run(name, func(t *testing.T) {
			holder := seedUser(t, pool, "", "")
			grant(t, pool, holder)
			exec(t, pool, disable, holder)
			if isSuperAdmin(t, c, holder) {
				t.Error("unusable grant holder reads as super_admin")
			}

			// The person's account in another tenant.
			subject := uuid.NewString()
			a := seedUser(t, pool, "https://idp.example.test", subject)
			b := seedUser(t, pool, "https://idp.example.test", subject)
			grant(t, pool, a)
			exec(t, pool, disable, a)
			if isSuperAdmin(t, c, b) {
				t.Error("grant on an unusable account applies through another tenant")
			}

			// A usable grant does not apply to an unusable account.
			exec(t, pool, `UPDATE users SET status = 'active', active = true WHERE id = $1`, a)
			exec(t, pool, disable, b)
			if isSuperAdmin(t, c, b) {
				t.Error("unusable account reads as super_admin through another tenant")
			}
		})
	}
}

// A grant on an id with no users row counts for nothing.
func TestIntegrationDBChecker_NoUsersRow(t *testing.T) {
	pool := openAdminPool(t)
	c := superadmin.NewDBChecker(pool)
	id := uuid.New()
	grant(t, pool, id)
	if isSuperAdmin(t, c, id) {
		t.Error("an id with no users row reads as super_admin")
	}
}

func TestIntegrationNoUsableSuperAdmin(t *testing.T) {
	pool := openAdminPool(t)
	ctx := context.Background()
	// Rolled back, so emptying the platform-global tables touches nothing.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	want := func(label string, missing bool) {
		t.Helper()
		got, err := superadmin.NoneUsable(ctx, tx)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if got != missing {
			t.Errorf("%s: NoneUsable = %v, want %v", label, got, missing)
		}
	}
	run(`DELETE FROM super_admins`)
	run(`DELETE FROM users`)
	want("fresh install", false)
	id := uuid.New()
	run(`INSERT INTO users (id, tenant_id, email, status) VALUES ($1, $2, 'a@example.test', 'active')`, id, uuid.New())
	want("users and no grant", true)
	run(`INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')`, id)
	want("usable grant", false)
	run(`UPDATE users SET active = false WHERE id = $1`, id)
	want("unusable grant", true)
	run(`DELETE FROM users`)
	want("grant with no users row", true)
}
