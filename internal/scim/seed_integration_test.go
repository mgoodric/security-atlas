//go:build integration

// The self-host seed (deploy/docker/bootstrap/seed.sql), run through psql the
// way bootstrap.sh runs it, on first boot and again on an existing install.
package scim_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/scim"
)

const (
	seedUserID  = "c0000000-0000-4000-8000-000000000001"
	seedAddress = "seeded@example.com"
)

// seedInstall returns an empty default tenant and removes what the seed wrote.
func seedInstall(t *testing.T) uuid.UUID {
	t.Helper()
	requireAdminPool(t)
	if _, err := exec.LookPath("psql"); err != nil {
		t.Skip("psql not on PATH")
	}
	tenant := uuid.New()
	// Only one tenant may be the bootstrap tenant.
	var prior []string
	if err := adminPool.QueryRow(context.Background(),
		`SELECT coalesce(array_agg(id::text), '{}') FROM tenants WHERE is_bootstrap_tenant`).Scan(&prior); err != nil {
		t.Fatalf("read bootstrap tenant: %v", err)
	}
	mustExec(t, `UPDATE tenants SET is_bootstrap_tenant = false WHERE is_bootstrap_tenant`)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = adminPool.Exec(ctx, `DELETE FROM super_admins WHERE user_id IN (SELECT id FROM users WHERE tenant_id = $1)`, tenant)
		for _, table := range []string{
			"scim_audit_log", "user_roles", "local_credentials", "users",
			"scope_cells", "scope_dimensions", "risk_categories",
		} {
			_, _ = adminPool.Exec(ctx, `DELETE FROM `+table+` WHERE tenant_id = $1`, tenant)
		}
		_, _ = adminPool.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, tenant)
		_, _ = adminPool.Exec(ctx, `UPDATE tenants SET is_bootstrap_tenant = true WHERE id::text = ANY($1)`, prior)
	})
	return tenant
}

func runSeed(t *testing.T, tenant uuid.UUID, address string) {
	t.Helper()
	cmd := exec.Command("psql", os.Getenv("DATABASE_URL"), "-X", "-q",
		"-v", "ON_ERROR_STOP=1",
		"-v", "default_tenant_id="+tenant.String(),
		"-v", "default_user_email="+address,
		"-v", "default_user_password_hash=not-a-real-hash",
		"-f", "../../deploy/docker/bootstrap/seed.sql")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

// grantsIn lists "<user id> <grant>" for every grant held in the tenant.
func grantsIn(t *testing.T, tenant uuid.UUID) []string {
	t.Helper()
	var out []string
	if err := adminPool.QueryRow(context.Background(), `
		SELECT coalesce(array_agg(g ORDER BY g), '{}') FROM (
			SELECT user_id || ' ' || role AS g FROM user_roles WHERE tenant_id = $1
			UNION ALL
			SELECT sa.user_id::text || ' super_admin' FROM super_admins sa
			  JOIN users u ON u.id = sa.user_id WHERE u.tenant_id = $1
		) x`, tenant).Scan(&out); err != nil {
		t.Fatalf("read grants: %v", err)
	}
	return out
}

// installState is everything the seed could have written for the tenant.
func installState(t *testing.T, tenant uuid.UUID) string {
	t.Helper()
	var users string
	if err := adminPool.QueryRow(context.Background(), `
		SELECT coalesce(string_agg(u.id::text || ' ' || u.email || ' ' || coalesce(lc.password_hash, '-'), ', ' ORDER BY u.id), '')
		  FROM users u LEFT JOIN local_credentials lc ON lc.user_id = u.id
		 WHERE u.tenant_id = $1`, tenant).Scan(&users); err != nil {
		t.Fatalf("read users: %v", err)
	}
	return users + " | " + strings.Join(grantsIn(t, tenant), ", ")
}

func TestSeed_FirstRunGrantsTheSeedAccount(t *testing.T) {
	tenant := seedInstall(t)
	runSeed(t, tenant, seedAddress)
	want := []string{seedUserID + " admin", seedUserID + " super_admin"}
	if got := grantsIn(t, tenant); !slices.Equal(got, want) {
		t.Fatalf("grants = %v, want %v", got, want)
	}
	first := installState(t, tenant)
	runSeed(t, tenant, seedAddress)
	if got := installState(t, tenant); got != first {
		t.Errorf("re-run changed the install:\n%s\nwas\n%s", got, first)
	}
}

// #3512: the default tenant's row may exist before the seed runs, without the
// bootstrap flag. The seed flags it, unless another tenant holds the flag.
func TestSeed_FlagsAnExistingDefaultTenant_3512(t *testing.T) {
	for name, otherFlagged := range map[string]bool{"no tenant flagged": false, "another flagged": true} {
		t.Run(name, func(t *testing.T) {
			tenant := seedInstall(t)
			mustExec(t, `INSERT INTO tenants (id, name) VALUES ($1, $2)`, tenant, "Organization "+tenant.String())
			if otherFlagged {
				other := seedTenant(t, "seed-flag-"+uuid.NewString()[:8])
				mustExec(t, `UPDATE tenants SET is_bootstrap_tenant = true WHERE id = $1`, other)
			}
			runSeed(t, tenant, seedAddress)
			var flagged bool
			if err := adminPool.QueryRow(context.Background(),
				`SELECT is_bootstrap_tenant FROM tenants WHERE id = $1`, tenant).Scan(&flagged); err != nil {
				t.Fatalf("read flag: %v", err)
			}
			if flagged == otherFlagged {
				t.Errorf("is_bootstrap_tenant = %v with another flagged = %v", flagged, otherFlagged)
			}
		})
	}
}

// A re-run leaves an install as it found it, whatever happened to the seed
// account since.
func TestSeed_RerunWritesNothing(t *testing.T) {
	other := func(t *testing.T, tenant uuid.UUID, address string) {
		mustExec(t, `INSERT INTO users (id, tenant_id, email, display_name, status)
			VALUES ($1, $2, $3, 'Other', 'active')`, uuid.New(), tenant, address)
	}
	dropGrants := func(t *testing.T, tenant uuid.UUID) {
		mustExec(t, `DELETE FROM user_roles WHERE tenant_id = $1`, tenant)
		mustExec(t, `DELETE FROM super_admins WHERE user_id = $1`, seedUserID)
	}
	move := func(t *testing.T, tenant uuid.UUID) {
		dropGrants(t, tenant)
		mustExec(t, `UPDATE users SET email = 'moved@example.com' WHERE id = $1`, seedUserID)
	}
	removeSeedUser := func(t *testing.T, tenant uuid.UUID) {
		dropGrants(t, tenant)
		mustExec(t, `DELETE FROM local_credentials WHERE user_id = $1`, seedUserID)
		mustExec(t, `DELETE FROM users WHERE id = $1`, seedUserID)
	}
	for name, change := range map[string]func(*testing.T, uuid.UUID){
		"grants removed": dropGrants,
		"password removed": func(t *testing.T, _ uuid.UUID) {
			mustExec(t, `DELETE FROM local_credentials WHERE user_id = $1`, seedUserID)
		},
		"address changed": move,
		"address reused": func(t *testing.T, tenant uuid.UUID) {
			move(t, tenant)
			other(t, tenant, seedAddress)
		},
		"address held by another id": func(t *testing.T, tenant uuid.UUID) {
			removeSeedUser(t, tenant)
			other(t, tenant, seedAddress)
		},
		"address held in another case": func(t *testing.T, tenant uuid.UUID) {
			removeSeedUser(t, tenant)
			other(t, tenant, strings.ToUpper(seedAddress))
		},
	} {
		t.Run(name, func(t *testing.T) {
			tenant := seedInstall(t)
			runSeed(t, tenant, seedAddress)
			change(t, tenant)
			before := installState(t, tenant)
			runSeed(t, tenant, seedAddress)
			if got := installState(t, tenant); got != before {
				t.Errorf("re-run changed the install:\n%s\nwas\n%s", got, before)
			}
		})
	}
}

func TestSeed_RerunAfterSCIMRequests(t *testing.T) {
	tenant := seedInstall(t)
	runSeed(t, tenant, seedAddress)
	ctx := tenantCtx(t, tenant)
	store := superStore()
	_, err := store.Replace(ctx, uuid.New(), tenant.String(), uuid.MustParse(seedUserID), scim.ReplaceInput{
		UserName: "moved@example.com", DisplayName: "Moved", Active: true,
	})
	if !errors.Is(err, scim.ErrAddressKept) {
		t.Errorf("replace err = %v, want ErrAddressKept", err)
	}
	if _, err := store.Provision(ctx, uuid.New(), tenant.String(), scim.ProvisionInput{
		UserName: seedAddress, DisplayName: "Second", Active: true,
	}); !errors.Is(err, scim.ErrConflict) {
		t.Errorf("provision err = %v, want ErrConflict", err)
	}
	runSeed(t, tenant, seedAddress)
	want := []string{seedUserID + " admin", seedUserID + " super_admin"}
	if got := grantsIn(t, tenant); !slices.Equal(got, want) {
		t.Errorf("grants = %v, want %v", got, want)
	}
}

// An account made by single sign-on is deactivated and reactivated like any
// other, and keeps its address.
func TestSSOAccount_DeactivateAndReactivate(t *testing.T) {
	requireAdminPool(t)
	for name, deprovision := range deprovisioners {
		t.Run(name, func(t *testing.T) {
			tenant := seedTenant(t, "scim-sso-"+uuid.NewString()[:8])
			id := uuid.New()
			mustExec(t, `INSERT INTO users (id, tenant_id, email, display_name, status, idp_issuer, idp_subject)
				VALUES ($1, $2, 'sso@example.com', 'Sso', 'active', 'https://idp.example.com', $3)`,
				id, tenant, id.String())
			ctx := tenantCtx(t, tenant)
			if err := deprovision(ctx, superStore(), tenant, id); err != nil {
				t.Fatalf("deactivate: %v", err)
			}
			got, err := superStore().GetByID(ctx, tenant.String(), id)
			if err != nil || got.Active {
				t.Fatalf("after deactivate: %+v, err %v", got, err)
			}
			got, err = superStore().Patch(ctx, uuid.New(), tenant.String(), id, []scim.PatchOperation{
				{Op: "replace", Path: "active", Value: []byte(`true`)},
			})
			if err != nil || !got.Active || got.Email != "sso@example.com" {
				t.Errorf("after reactivate: %+v, err %v", got, err)
			}
		})
	}
}
