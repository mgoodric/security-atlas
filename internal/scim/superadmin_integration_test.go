//go:build integration

// SCIM activation changes on accounts that hold a super_admin grant.
package scim_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/scim"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// soleGrants empties the platform-global super_admins table and provisions
// one SCIM user holding a grant in a fresh tenant.
func soleGrants(t *testing.T) (tenant, id uuid.UUID) {
	t.Helper()
	requireAdminPool(t)
	mustExec(t, `DELETE FROM super_admins`)
	tenant, ids := seedAdminTenant(t, 2)
	grantSuper(t, ids[0])
	return tenant, ids[0]
}

func mustExec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := adminPool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func grantSuper(t *testing.T, id uuid.UUID) {
	t.Helper()
	mustExec(t, `INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')`, id)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = adminPool.Exec(ctx, `DELETE FROM notifications WHERE recipient_user_id = $1`, id.String())
		_, _ = adminPool.Exec(ctx, `DELETE FROM super_admin_audit_log WHERE target_user_id = $1`, id)
		_, _ = adminPool.Exec(ctx, `DELETE FROM super_admins WHERE user_id = $1`, id)
	})
}

func holdsGrantRow(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var ok bool
	if err := adminPool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM super_admins WHERE user_id = $1)`, id).Scan(&ok); err != nil {
		t.Fatalf("read grant: %v", err)
	}
	return ok
}

func usable(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var ok bool
	if err := adminPool.QueryRow(context.Background(),
		`SELECT status = 'active' AND active FROM users WHERE id = $1`, id).Scan(&ok); err != nil {
		t.Fatalf("read account: %v", err)
	}
	return ok
}

// otherTenantSuper gives a usable grant to a user in another tenant, which
// the RLS-bound pool cannot see.
func otherTenantSuper(t *testing.T) uuid.UUID {
	t.Helper()
	_, ids := seedAdminTenant(t, 1)
	grantSuper(t, ids[0])
	return ids[0]
}

func superStore() *scim.Store { return newProvStore().WithAuthPool(adminPool) }

func TestDeactivate_LastSuperAdminRefused(t *testing.T) {
	for name, deprovision := range deprovisioners {
		t.Run(name, func(t *testing.T) {
			tenant, id := soleGrants(t)
			// A second grant on an account that cannot sign in does not count.
			_, others := seedAdminTenant(t, 1)
			grantSuper(t, others[0])
			mustExec(t, `UPDATE users SET active = false WHERE id = $1`, others[0])

			err := deprovision(tenantCtx(t, tenant), superStore(), tenant, id)
			if !errors.Is(err, scim.ErrLastSuperAdmin) {
				t.Fatalf("err = %v, want ErrLastSuperAdmin", err)
			}
			if !usable(t, id) || !holdsGrantRow(t, id) {
				t.Error("refused deactivation changed the account")
			}
		})
	}
}

func TestDeactivate_WithAnotherSuperAdmin_ReactivationDoesNotRestoreGrant(t *testing.T) {
	for name, deprovision := range deprovisioners {
		t.Run(name, func(t *testing.T) {
			tenant, id := soleGrants(t)
			other := otherTenantSuper(t)
			ctx := tenantCtx(t, tenant)
			if err := deprovision(ctx, superStore(), tenant, id); err != nil {
				t.Fatalf("deactivate: %v", err)
			}
			credential := uuid.New()
			if _, err := superStore().Patch(ctx, credential, tenant.String(), id, []scim.PatchOperation{
				{Op: "replace", Path: "active", Value: []byte(`true`)},
			}); err != nil {
				t.Fatalf("reactivate: %v", err)
			}
			requireGrantEndedAudit(t, tenant, id, credential)
			if !usable(t, id) {
				t.Fatal("account not reactivated")
			}
			if holdsGrantRow(t, id) {
				t.Error("reactivation brought the grant back")
			}
			if !holdsGrantRow(t, other) {
				t.Error("unrelated grant ended")
			}
		})
	}
}

var reactivators = map[string]func(context.Context, *scim.Store, uuid.UUID, uuid.UUID) error{
	"patch": func(ctx context.Context, s *scim.Store, tenant, id uuid.UUID) error {
		_, err := s.Patch(ctx, uuid.New(), tenant.String(), id, []scim.PatchOperation{
			{Op: "replace", Path: "active", Value: []byte(`true`)},
		})
		return err
	},
	"replace": func(ctx context.Context, s *scim.Store, tenant, id uuid.UUID) error {
		// A super_admin keeps its address, so the PUT repeats the stored one.
		u, err := s.GetByID(ctx, tenant.String(), id)
		if err != nil {
			return err
		}
		_, err = s.Replace(ctx, uuid.New(), tenant.String(), id, scim.ReplaceInput{
			UserName: u.Email, DisplayName: "Back", Active: true,
		})
		return err
	},
}

// The two shapes an account that cannot sign in takes.
var unusableShapes = map[string]string{
	"status disabled": `UPDATE users SET status = 'disabled' WHERE id = $1`,
	"inactive":        `UPDATE users SET active = false WHERE id = $1`,
}

func TestReactivate_GrantEndsOnlyWhenAnotherSuperAdminExists(t *testing.T) {
	for shape, disable := range unusableShapes {
		for name, reactivate := range reactivators {
			for _, another := range []bool{true, false} {
				label := shape + "/" + name + "/sole"
				if another {
					label = shape + "/" + name + "/another"
				}
				t.Run(label, func(t *testing.T) {
					tenant, id := soleGrants(t)
					if another {
						otherTenantSuper(t)
					}
					mustExec(t, disable, id)
					if err := reactivate(tenantCtx(t, tenant), superStore(), tenant, id); err != nil {
						t.Fatalf("reactivate: %v", err)
					}
					if !usable(t, id) {
						t.Fatal("account not reactivated")
					}
					// The only grant is kept: ending it would leave the
					// install with nobody to administer it.
					if got := holdsGrantRow(t, id); got == another {
						t.Errorf("grant present = %v with another super_admin = %v", got, another)
					}
				})
			}
		}
	}
}

// The other grant ends while a deactivation waits for the super_admin lock.
// The two holders are in different tenants, so no tenant lock serialises
// them.
func TestDeactivate_WaitsForAConcurrentGrantChange(t *testing.T) {
	tenant, id := soleGrants(t)
	other := otherTenantSuper(t)
	ctx := context.Background()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := superadmin.Lock(ctx, tx); err != nil {
		t.Fatalf("lock: %v", err)
	}

	done := make(chan error, 1)
	tctx := tenantCtx(t, tenant)
	go func() { done <- superStore().Delete(tctx, uuid.New(), tenant.String(), id) }()
	select {
	case err := <-done:
		t.Fatalf("deactivation did not wait for the lock: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := tx.Exec(ctx, `DELETE FROM super_admins WHERE user_id = $1`, other); err != nil {
		t.Fatalf("demote: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := <-done; !errors.Is(err, scim.ErrLastSuperAdmin) {
		t.Fatalf("err = %v, want ErrLastSuperAdmin", err)
	}
}

func requireGrantEndedAudit(t *testing.T, tenant, id, credential uuid.UUID) {
	t.Helper()
	var actor, actorTenant uuid.UUID
	var cause, actorType string
	if err := adminPool.QueryRow(context.Background(),
		`SELECT actor_user_id, actor_tenant_id, payload_json->>'cause', payload_json->>'actor_type'
		   FROM super_admin_audit_log
		  WHERE target_user_id = $1 AND action = 'super_admin_revoke'`, id,
	).Scan(&actor, &actorTenant, &cause, &actorType); err != nil {
		t.Fatalf("read super_admin audit row: %v", err)
	}
	if actor != credential || actorTenant != tenant || cause != "account_reactivated" || actorType != "scim_credential" {
		t.Errorf("audit row = actor %v tenant %v cause %q actor_type %q", actor, actorTenant, cause, actorType)
	}
}

const refusedNotification = "super_admin.deprovision_refused"

// A refusal writes nothing to the account, and leaves a record of its own.
func TestDeactivate_RefusalIsRecordedAndNotified(t *testing.T) {
	for name, deprovision := range deprovisioners {
		t.Run(name, func(t *testing.T) {
			tenant, id := soleGrants(t)
			ctx := tenantCtx(t, tenant)
			for range 2 {
				if err := deprovision(ctx, superStore(), tenant, id); !errors.Is(err, scim.ErrLastSuperAdmin) {
					t.Fatalf("err = %v, want ErrLastSuperAdmin", err)
				}
			}
			var rows, notified int
			if err := adminPool.QueryRow(context.Background(),
				`SELECT count(*), COALESCE(sum((detail->>'super_admins_notified')::int), 0)
				   FROM scim_audit_log
				  WHERE tenant_id = $1 AND target_user_id = $2 AND action = $3`,
				tenant, id, scim.ActionDeprovisionRefused,
			).Scan(&rows, &notified); err != nil {
				t.Fatalf("read scim audit: %v", err)
			}
			if rows != 2 {
				t.Errorf("refusal audit rows = %d, want one per refusal (2)", rows)
			}
			// The unread notice is not repeated.
			if notified != 1 {
				t.Errorf("notices reported = %d, want 1", notified)
			}
			var notices int
			if err := adminPool.QueryRow(context.Background(),
				`SELECT count(*) FROM notifications
				  WHERE type = $1 AND recipient_user_id = $2 AND payload->>'user_id' = $2`,
				refusedNotification, id.String(),
			).Scan(&notices); err != nil {
				t.Fatalf("read notices: %v", err)
			}
			if notices != 1 {
				t.Errorf("notices = %d, want 1", notices)
			}
		})
	}
}

// The notifier is granted to the app role, so it says nothing about an
// account that is not the last usable super_admin.
func TestRefusalNotifier_OnlyForTheLastSuperAdmin(t *testing.T) {
	tenant, id := soleGrants(t)
	other := otherTenantSuper(t)
	ctx := tenantCtx(t, tenant)
	call := func(target, user uuid.UUID) (int, error) {
		tx, err := appPool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := tenancy.ApplyTenant(ctx, tx); err != nil {
			t.Fatalf("apply tenant: %v", err)
		}
		var n int
		err = tx.QueryRow(ctx,
			`SELECT notify_super_admins_deprovision_refused($1, $2)`, target, user).Scan(&n)
		return n, err
	}
	if n, err := call(tenant, id); err != nil || n != 0 {
		t.Errorf("with another super_admin: n = %d err = %v, want 0", n, err)
	}
	if _, err := call(tenant, other); err == nil {
		t.Error("a user of another tenant was accepted")
	}
	if _, err := call(uuid.New(), id); err == nil {
		t.Error("another tenant was accepted")
	}
}

// holdSuperAdminLock runs change inside a transaction that holds the lock,
// starts run, waits for waiters backends to queue on the lock, and commits.
func holdSuperAdminLock(t *testing.T, waiters int, start func(), change func(pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := superadmin.Lock(ctx, tx); err != nil {
		t.Fatalf("lock: %v", err)
	}
	start()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var queued int
		if err := adminPool.QueryRow(ctx,
			`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			    AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
		).Scan(&queued); err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		if queued >= waiters {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d backends waiting on the lock, want %d", queued, waiters)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if change != nil {
		change(tx)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func txExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// The only two usable holders, in different tenants, deactivated at once:
// one goes through and the other is refused.
func TestDeactivate_TwoSuperAdminsAtOnce(t *testing.T) {
	tenant, id := soleGrants(t)
	otherTenant, ids := seedAdminTenant(t, 1)
	grantSuper(t, ids[0])
	targets := []struct{ tenant, id uuid.UUID }{{tenant, id}, {otherTenant, ids[0]}}

	done := make(chan error, len(targets))
	holdSuperAdminLock(t, len(targets), func() {
		for _, target := range targets {
			tctx := tenantCtx(t, target.tenant)
			go func() { done <- superStore().Delete(tctx, uuid.New(), target.tenant.String(), target.id) }()
		}
	}, nil)

	var ok, refused int
	for range targets {
		switch err := <-done; {
		case err == nil:
			ok++
		case errors.Is(err, scim.ErrLastSuperAdmin):
			refused++
		default:
			t.Fatalf("delete: %v", err)
		}
	}
	if ok != 1 || refused != 1 {
		t.Errorf("succeeded = %d refused = %d, want 1 and 1", ok, refused)
	}
	if usable(t, id) == usable(t, ids[0]) {
		t.Error("want exactly one usable super_admin left")
	}
}

// A deactivation waiting on the lock must decide from the account as it is
// once the lock is held: here it was reactivated meanwhile.
func TestDeactivate_ReadsTheAccountUnderTheLock(t *testing.T) {
	for name, deprovision := range deprovisioners {
		t.Run(name, func(t *testing.T) {
			tenant, id := soleGrants(t)
			mustExec(t, `UPDATE users SET status = 'disabled', active = false WHERE id = $1`, id)
			done := make(chan error, 1)
			tctx := tenantCtx(t, tenant)
			holdSuperAdminLock(t, 1, func() {
				go func() { done <- deprovision(tctx, superStore(), tenant, id) }()
			}, func(tx pgx.Tx) {
				txExec(t, tx, `UPDATE users SET status = 'active', active = true WHERE id = $1`, id)
			})
			if err := <-done; !errors.Is(err, scim.ErrLastSuperAdmin) {
				t.Fatalf("err = %v, want ErrLastSuperAdmin", err)
			}
			if !usable(t, id) {
				t.Error("the last super_admin was deactivated")
			}
		})
	}
}

// The reverse: the account was active when the request arrived and was
// deactivated meanwhile, so the request is a reactivation.
func TestReactivate_ReadsTheAccountUnderTheLock(t *testing.T) {
	for name, reactivate := range reactivators {
		t.Run(name, func(t *testing.T) {
			tenant, id := soleGrants(t)
			otherTenantSuper(t)
			done := make(chan error, 1)
			tctx := tenantCtx(t, tenant)
			holdSuperAdminLock(t, 1, func() {
				go func() { done <- reactivate(tctx, superStore(), tenant, id) }()
			}, func(tx pgx.Tx) {
				txExec(t, tx, `UPDATE users SET status = 'disabled', active = false WHERE id = $1`, id)
			})
			if err := <-done; err != nil {
				t.Fatalf("reactivate: %v", err)
			}
			if holdsGrantRow(t, id) {
				t.Error("reactivation brought the grant back")
			}
		})
	}
}

// Activating a membership an admin removed leaves it unable to sign in, so it
// does not end the grant.
func TestReactivate_RemovedMembershipKeepsItsGrant(t *testing.T) {
	tenant, id := soleGrants(t)
	otherTenantSuper(t)
	mustExec(t, `UPDATE users SET status = 'disabled', active = false, membership_removed_at = now() WHERE id = $1`, id)
	ctx := tenantCtx(t, tenant)
	if _, err := superStore().Patch(ctx, uuid.New(), tenant.String(), id,
		[]scim.PatchOperation{{Op: "replace", Path: "active", Value: []byte(`true`)}}); err != nil {
		t.Fatalf("patch: %v", err)
	}
	if !holdsGrantRow(t, id) {
		t.Error("patch ended the grant")
	}
	mustExec(t, `UPDATE users SET active = false WHERE id = $1`, id)
	var email string
	if err := adminPool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, id).Scan(&email); err != nil {
		t.Fatalf("read email: %v", err)
	}
	if _, err := superStore().Replace(ctx, uuid.New(), tenant.String(), id,
		scim.ReplaceInput{UserName: email, DisplayName: "U", Active: true}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if !holdsGrantRow(t, id) {
		t.Error("replace ended the grant")
	}
}
