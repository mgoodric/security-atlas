//go:build integration

// Which accounts keep their address against SCIM, and what a replace that
// leaves `active` out does.
package scim_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/scim"
)

const newAddress = "renamed@example.com"

// scimAccount provisions an account through SCIM, holding no role.
func scimAccount(t *testing.T) (tenant, id uuid.UUID, address string) {
	t.Helper()
	requireAdminPool(t)
	mustExec(t, `DELETE FROM super_admins`)
	tenant, _ = seedAdminTenant(t, 0)
	address = "person-" + uuid.NewString()[:8] + "@example.com"
	u, err := newProvStore().Provision(tenantCtx(t, tenant), uuid.New(), tenant.String(), scim.ProvisionInput{
		UserName: address, DisplayName: "Person", Active: true,
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	return tenant, u.ID, address
}

func grantRole(t *testing.T, tenant, id uuid.UUID, role, origin string) {
	t.Helper()
	mustExec(t, `INSERT INTO user_roles (tenant_id, user_id, role, granted_by, origin)
		VALUES ($1, $2, $3, 'admin:test', $4)`, tenant, id.String(), role, origin)
}

func accountState(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var email, name, status string
	var active bool
	if err := adminPool.QueryRow(context.Background(),
		`SELECT email, display_name, status, active FROM users WHERE id = $1`, id,
	).Scan(&email, &name, &status, &active); err != nil {
		t.Fatalf("read account: %v", err)
	}
	return fmt.Sprintf("%s %q %s active=%v", email, name, status, active)
}

// renames are the requests that name a new address and a new display name, with
// `active` as given; nil leaves it out.
var renames = map[string]func(context.Context, uuid.UUID, uuid.UUID, string, *bool) (scim.DomainUser, error){
	"replace": func(ctx context.Context, tenant, id uuid.UUID, address string, active *bool) (scim.DomainUser, error) {
		return superStore().Replace(ctx, uuid.New(), tenant.String(), id, scim.ReplaceInput{
			UserName: address, DisplayName: "Changed",
			Active: active != nil && *active, KeepActive: active == nil,
		})
	},
	"patch": func(ctx context.Context, tenant, id uuid.UUID, address string, active *bool) (scim.DomainUser, error) {
		ops := []scim.PatchOperation{
			{Op: "replace", Path: "userName", Value: []byte(`"` + address + `"`)},
			{Op: "replace", Path: "displayName", Value: []byte(`"Changed"`)},
		}
		if active != nil {
			ops = append(ops, scim.PatchOperation{Op: "replace", Path: "active", Value: []byte(strconv.FormatBool(*active))})
		}
		return superStore().Patch(ctx, uuid.New(), tenant.String(), id, ops)
	},
}

// Requests that leave the account signed in: a rename in one of these is refused.
var notDeactivating = map[string]*bool{"active true": new(true), "active omitted": nil}

var deactivate = new(false)

// keptKinds make an account that keeps its address.
var keptKinds = map[string]func(t *testing.T, tenant, id uuid.UUID){
	"tenant admin": func(t *testing.T, tenant, id uuid.UUID) {
		grantRole(t, tenant, id, "admin", "manual")
	},
	"super admin": func(t *testing.T, _, id uuid.UUID) {
		grantSuper(t, id)
		otherTenantSuper(t)
	},
	"not created by SCIM": func(t *testing.T, _, id uuid.UUID) {
		mustExec(t, `UPDATE users SET scim_managed = false WHERE id = $1`, id)
	},
}

func seedAPIKey(t *testing.T, tenant, user uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	hash := sha256.Sum256([]byte(id.String()))
	mustExec(t, `INSERT INTO api_keys (id, tenant_id, token_hash, last4, issued_by, minted_by)
		VALUES ($1, $2, $3, 'zz99', $4, $4)`, id, tenant, hash[:], user.String())
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), `DELETE FROM api_keys WHERE id = $1`, id)
	})
	return id
}

func keyRevoked(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var revoked bool
	if err := adminPool.QueryRow(context.Background(),
		`SELECT revoked_at IS NOT NULL FROM api_keys WHERE id = $1`, id).Scan(&revoked); err != nil {
		t.Fatalf("key lookup: %v", err)
	}
	return revoked
}

func countKeptDetail(t *testing.T, tenant, id uuid.UUID) int {
	t.Helper()
	var n int
	if err := adminPool.QueryRow(context.Background(),
		`SELECT count(*) FROM scim_audit_log
		  WHERE tenant_id = $1 AND target_user_id = $2 AND detail->>'address_kept' = 'true'`,
		tenant, id).Scan(&n); err != nil {
		t.Fatalf("read scim audit: %v", err)
	}
	return n
}

// A deactivation is applied whatever address it names; the address stays. Then
// a rename that would reactivate the account is refused.
func TestRename_WithDeactivationKeepsTheAddress(t *testing.T) {
	for kind, keep := range keptKinds {
		for name, rename := range renames {
			t.Run(kind+"/"+name, func(t *testing.T) {
				tenant, id, address := scimAccount(t)
				keep(t, tenant, id)
				session, key := seedSession(t, tenant, id), seedAPIKey(t, tenant, id)
				ctx := tenantCtx(t, tenant)
				want := address + ` "Changed" disabled active=false`

				// The second run finds the account already deactivated.
				for run := 1; run <= 2; run++ {
					got, err := rename(ctx, tenant, id, newAddress, deactivate)
					if err != nil || got.Email != address || got.Active {
						t.Fatalf("run %d: %+v, err %v", run, got, err)
					}
					if state := accountState(t, id); state != want {
						t.Errorf("run %d: account = %s, want %s", run, state, want)
					}
					if n := countKeptDetail(t, tenant, id); n != run {
						t.Errorf("run %d: audit rows with address_kept = %d", run, n)
					}
				}
				if !sessionRevoked(t, session) || !keyRevoked(t, key) {
					t.Error("session or API key survived")
				}
				for state, active := range notDeactivating {
					if _, err := rename(ctx, tenant, id, newAddress, active); !errors.Is(err, scim.ErrAddressKept) {
						t.Errorf("%s: err = %v, want ErrAddressKept", state, err)
					}
					if got := accountState(t, id); got != want {
						t.Errorf("%s: account = %s, want %s", state, got, want)
					}
				}
			})
		}
	}
}

func TestRename_DeactivationOfTheLastSuperAdminStillRefused(t *testing.T) {
	for name, rename := range renames {
		t.Run(name, func(t *testing.T) {
			tenant, id, _ := scimAccount(t)
			grantSuper(t, id)
			before := accountState(t, id)
			_, err := rename(tenantCtx(t, tenant), tenant, id, newAddress, deactivate)
			if !errors.Is(err, scim.ErrLastSuperAdmin) {
				t.Errorf("err = %v, want ErrLastSuperAdmin", err)
			}
			if got := accountState(t, id); got != before {
				t.Errorf("account = %s, was %s", got, before)
			}
		})
	}
}

// An account SCIM may rename is deactivated even when the new address is taken.
func TestReplace_DeactivationWithATakenAddress(t *testing.T) {
	tenant, id, address := scimAccount(t)
	taken := "taken-" + uuid.NewString()[:8] + "@example.com"
	if _, err := newProvStore().Provision(tenantCtx(t, tenant), uuid.New(), tenant.String(), scim.ProvisionInput{
		UserName: taken, DisplayName: "Other", Active: true,
	}); err != nil {
		t.Fatalf("provision: %v", err)
	}
	got, err := renames["replace"](tenantCtx(t, tenant), tenant, id, taken, deactivate)
	if err != nil || got.Email != address || got.Active {
		t.Errorf("replace: %+v, err %v", got, err)
	}
	if n := countKeptDetail(t, tenant, id); n != 1 {
		t.Errorf("audit rows with address_kept = %d, want 1", n)
	}
}

// A deactivation that names no address keeps the stored one.
func TestReplace_DeactivationWithoutAnAddress(t *testing.T) {
	kinds := map[string]func(t *testing.T, tenant, id uuid.UUID){"no role": func(*testing.T, uuid.UUID, uuid.UUID) {}}
	maps.Copy(kinds, keptKinds)
	for kind, setUp := range kinds {
		t.Run(kind, func(t *testing.T) {
			tenant, id, address := scimAccount(t)
			setUp(t, tenant, id)
			session, key := seedSession(t, tenant, id), seedAPIKey(t, tenant, id)
			got, err := renames["replace"](tenantCtx(t, tenant), tenant, id, "", deactivate)
			if err != nil || got.Email != address || got.Active {
				t.Fatalf("replace: %+v, err %v", got, err)
			}
			if !sessionRevoked(t, session) || !keyRevoked(t, key) {
				t.Error("session or API key survived")
			}
			if n := countKeptDetail(t, tenant, id); n != 1 {
				t.Errorf("audit rows with address_kept = %d, want 1", n)
			}
		})
	}
}

func TestRename_RefusalIsAudited(t *testing.T) {
	for name, rename := range renames {
		t.Run(name, func(t *testing.T) {
			tenant, id, _ := scimAccount(t)
			grantRole(t, tenant, id, "admin", "manual")
			if _, err := rename(tenantCtx(t, tenant), tenant, id, newAddress, nil); !errors.Is(err, scim.ErrAddressKept) {
				t.Fatalf("err = %v, want ErrAddressKept", err)
			}
			if n := countAction(t, tenant, scim.ActionAddressChangeRefused); n != 1 {
				t.Errorf("refusal audit rows = %d, want 1", n)
			}
		})
	}
}

func TestRename_RefusedForAnAccountHoldingAnAdminRole(t *testing.T) {
	holds := map[string]func(t *testing.T, tenant, id uuid.UUID){
		"admin granted by an admin": func(t *testing.T, tenant, id uuid.UUID) {
			grantRole(t, tenant, id, "admin", "manual")
		},
		"admin from a group": func(t *testing.T, tenant, id uuid.UUID) {
			grantRole(t, tenant, id, "admin", "group-derived")
		},
		"super_admin": func(t *testing.T, _, id uuid.UUID) {
			grantSuper(t, id)
			otherTenantSuper(t)
		},
		"super_admin on another row of the same identity": func(t *testing.T, _, id uuid.UUID) {
			_, others := seedAdminTenant(t, 1)
			mustExec(t, `UPDATE users SET idp_issuer = 'https://idp.example.com', idp_subject = $3
				WHERE id IN ($1, $2)`, id, others[0], id.String())
			grantSuper(t, others[0])
		},
	}
	for held, grant := range holds {
		for name, rename := range renames {
			t.Run(held+"/"+name, func(t *testing.T) {
				tenant, id, _ := scimAccount(t)
				grant(t, tenant, id)
				before := accountState(t, id)
				for state, active := range notDeactivating {
					_, err := rename(tenantCtx(t, tenant), tenant, id, newAddress, active)
					if !errors.Is(err, scim.ErrAddressKept) {
						t.Errorf("%s: err = %v, want ErrAddressKept", state, err)
					}
					if got := accountState(t, id); got != before {
						t.Errorf("%s: account = %s, was %s", state, got, before)
					}
				}
			})
		}
	}
}

func TestRename_AllowedForASCIMAccountWithoutAnAdminRole(t *testing.T) {
	tenant, id, _ := scimAccount(t)
	grantRole(t, tenant, id, "viewer", "manual")
	got, err := superStore().Replace(tenantCtx(t, tenant), uuid.New(), tenant.String(), id, scim.ReplaceInput{
		UserName: newAddress, DisplayName: "Person", Active: true,
	})
	if err != nil || got.Email != newAddress {
		t.Errorf("replace: %+v, err %v", got, err)
	}
}

// The stored spelling of a kept address stays.
func TestRename_SameAddressInAnotherCaseIsAccepted(t *testing.T) {
	tenant, id, address := scimAccount(t)
	grantRole(t, tenant, id, "admin", "manual")
	got, err := superStore().Replace(tenantCtx(t, tenant), uuid.New(), tenant.String(), id, scim.ReplaceInput{
		UserName: "P" + address[1:], DisplayName: "Changed", Active: true,
	})
	if err != nil || got.Email != address || got.DisplayName != "Changed" {
		t.Errorf("replace: %+v, err %v", got, err)
	}
}

// A row stored with blanks around its address accepts that address with or
// without them, and keeps it as stored.
func TestRename_StoredAddressWithBlanks(t *testing.T) {
	tenant, id, address := scimAccount(t)
	grantRole(t, tenant, id, "admin", "manual")
	stored := " " + address + " "
	mustExec(t, `UPDATE users SET email = $2 WHERE id = $1`, id, stored)
	for name, rename := range renames {
		for _, sent := range []string{stored, address} {
			got, err := rename(tenantCtx(t, tenant), tenant, id, sent, nil)
			if err != nil || got.Email != stored {
				t.Errorf("%s %q: %+v, err %v", name, sent, got, err)
			}
		}
	}
}

// Deactivating and reactivating ends the super_admin grant and leaves tenant
// admin, so the address is still kept afterwards.
func TestRename_AfterDeactivateAndReactivate(t *testing.T) {
	tenant, id, address := scimAccount(t)
	grantRole(t, tenant, id, "admin", "manual")
	grantSuper(t, id)
	otherTenantSuper(t)
	ctx := tenantCtx(t, tenant)
	for _, active := range []bool{false, true} {
		if _, err := superStore().Replace(ctx, uuid.New(), tenant.String(), id, scim.ReplaceInput{
			UserName: address, DisplayName: "Person", Active: active,
		}); err != nil {
			t.Fatalf("set active=%v: %v", active, err)
		}
	}
	if holdsGrantRow(t, id) {
		t.Fatal("grant survived the reactivation")
	}
	if _, err := renames["replace"](ctx, tenant, id, newAddress, new(true)); !errors.Is(err, scim.ErrAddressKept) {
		t.Errorf("err = %v, want ErrAddressKept", err)
	}
}

// The role is read before the same request ends it.
func TestRename_WithTheReactivationThatEndsTheGrant(t *testing.T) {
	tenant, id, _ := scimAccount(t)
	grantSuper(t, id)
	otherTenantSuper(t)
	mustExec(t, `UPDATE users SET status = 'disabled', active = false WHERE id = $1`, id)
	before := accountState(t, id)
	_, err := superStore().Replace(tenantCtx(t, tenant), uuid.New(), tenant.String(), id, scim.ReplaceInput{
		UserName: newAddress, DisplayName: "Person", Active: true,
	})
	if !errors.Is(err, scim.ErrAddressKept) {
		t.Errorf("err = %v, want ErrAddressKept", err)
	}
	if got := accountState(t, id); got != before || !holdsGrantRow(t, id) {
		t.Errorf("account = %s (grant %v), was %s", got, holdsGrantRow(t, id), before)
	}
}

// An admin role granted while the request waits for the admin roster lock is
// seen.
func TestRename_ReadsRolesUnderTheRosterLock(t *testing.T) {
	for name, rename := range renames {
		t.Run(name, func(t *testing.T) {
			tenant, id, _ := scimAccount(t)
			ctx, tctx := context.Background(), tenantCtx(t, tenant)
			tx, err := adminPool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			txExec(t, tx, `SELECT 1 FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenant)
			done := make(chan error, 1)
			go func() {
				_, err := rename(tctx, tenant, id, newAddress, nil)
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("did not wait for the roster lock: %v", err)
			case <-time.After(500 * time.Millisecond):
			}
			txExec(t, tx, `INSERT INTO user_roles (tenant_id, user_id, role, granted_by, origin)
				VALUES ($1, $2, 'admin', 'admin:test', 'manual')`, tenant, id.String())
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if err := <-done; !errors.Is(err, scim.ErrAddressKept) {
				t.Errorf("err = %v, want ErrAddressKept", err)
			}
		})
	}
}

// A super_admin grant written while the request waits for the super_admin lock
// is seen.
func TestRename_ReadsTheGrantUnderTheSuperAdminLock(t *testing.T) {
	for name, rename := range renames {
		t.Run(name, func(t *testing.T) {
			tenant, id, _ := scimAccount(t)
			t.Cleanup(func() {
				_, _ = adminPool.Exec(context.Background(), `DELETE FROM super_admins WHERE user_id = $1`, id)
			})
			tctx := tenantCtx(t, tenant)
			done := make(chan error, 1)
			holdSuperAdminLock(t, 1, func() {
				go func() {
					_, err := rename(tctx, tenant, id, newAddress, nil)
					done <- err
				}()
			}, func(tx pgx.Tx) {
				txExec(t, tx, `INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')`, id)
			})
			if err := <-done; !errors.Is(err, scim.ErrAddressKept) {
				t.Errorf("err = %v, want ErrAddressKept", err)
			}
		})
	}
}

// A replace that leaves `active` out changes neither half of the state,
// including a disabled status beside active=true.
func TestReplace_WithoutActiveKeepsTheState(t *testing.T) {
	for name, state := range map[string]string{
		"active":      `status = 'active', active = true`,
		"deactivated": `status = 'disabled', active = false`,
		"removed":     `status = 'disabled', active = true`,
	} {
		t.Run(name, func(t *testing.T) {
			tenant, id, address := scimAccount(t)
			mustExec(t, `UPDATE users SET `+state+` WHERE id = $1`, id)
			before := accountState(t, id)
			if _, err := superStore().Replace(tenantCtx(t, tenant), uuid.New(), tenant.String(), id, scim.ReplaceInput{
				UserName: address, DisplayName: "Person", KeepActive: true,
			}); err != nil {
				t.Fatalf("replace: %v", err)
			}
			if got := accountState(t, id); got != before {
				t.Errorf("account = %s, was %s", got, before)
			}
		})
	}
}
