//go:build integration

package oauth_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
)

func TestIntegrationResolverAuthPool_UnusableAccount(t *testing.T) {
	appPool := openTokenIntegrationPool(t)
	adminPool := openAuthIntegrationPool(t)
	for name, disable := range map[string]string{
		"status disabled": `UPDATE users SET status = 'disabled' WHERE id = $1`,
		"inactive":        `UPDATE users SET active = false WHERE id = $1`,
	} {
		for _, holderIsSession := range []bool{false, true} {
			label := name + "/other account"
			if holderIsSession {
				label = name + "/session account"
			}
			t.Run(label, func(t *testing.T) {
				issuer, subject := "https://idp.example.test", "status-"+uuid.NewString()[:12]
				tenantA, tenantB := uuid.New(), uuid.New()
				holder, other := uuid.New(), uuid.New()
				seedTenant(t, adminPool, tenantA)
				seedTenant(t, adminPool, tenantB)
				seedUserViaAdmin(t, adminPool, holder, tenantA, issuer, subject, []string{"grc_engineer"})
				seedUserViaAdmin(t, adminPool, other, tenantB, issuer, subject, []string{"grc_engineer"})
				seedSuperAdminRow(t, adminPool, holder)
				t.Cleanup(func() {
					_, _ = adminPool.Exec(context.Background(), `DELETE FROM super_admins WHERE user_id = $1`, holder)
				})
				if _, err := adminPool.Exec(context.Background(), disable, holder); err != nil {
					t.Fatalf("disable: %v", err)
				}
				user, tenant := other, tenantB
				if holderIsSession {
					user, tenant = holder, tenantA
				}
				id, err := oauth.NewDBUserResolverWithAuthPool(appPool, adminPool).
					ResolveForOAuth(context.Background(), user, tenant)
				if err != nil {
					t.Fatalf("ResolveForOAuth: %v", err)
				}
				if id.SuperAdmin {
					t.Error("super_admin = true from an unusable account")
				}
				if !holderIsSession && len(id.AvailableTenants) != 1 {
					t.Errorf("available tenants = %v, want only the usable account's", id.AvailableTenants)
				}
			})
		}
	}
}
