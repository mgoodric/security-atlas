//go:build integration

package moduleaccess

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func TestIntegrationSuperAdminReadsRequireAUsableAccount(t *testing.T) {
	appURL, adminURL := os.Getenv("DATABASE_URL_APP"), os.Getenv("DATABASE_URL")
	if appURL == "" || adminURL == "" {
		t.Skip("DATABASE_URL_APP or DATABASE_URL not set")
	}
	ctx := context.Background()
	open := func(url string) *pgxpool.Pool {
		p, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatalf("pool: %v", err)
		}
		t.Cleanup(p.Close)
		return p
	}
	app, admin := open(appURL), open(adminURL)
	exec := func(sql string, args ...any) {
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	tenant, id := uuid.New(), uuid.New()
	exec(`INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $2)`, tenant, "ma-"+tenant.String())
	exec(`INSERT INTO users (id, tenant_id, email, status, active) VALUES ($1, $2, $3, 'active', false)`,
		id, tenant, id.String()+"@example.test")
	exec(`INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')`, id)
	t.Cleanup(func() {
		exec(`DELETE FROM super_admins WHERE user_id = $1`, id)
		exec(`DELETE FROM users WHERE id = $1`, id)
		exec(`DELETE FROM tenants WHERE id = $1`, tenant)
	})

	s := &Store{pool: app}
	ctx, err := tenancy.WithTenant(ctx, tenant.String())
	if err != nil {
		t.Fatalf("tenant: %v", err)
	}
	one, err := s.superAdmin(ctx, tenant, id.String())
	if err != nil {
		t.Fatalf("superAdmin: %v", err)
	}
	all, err := s.tenantUsers(ctx, tenant)
	if err != nil {
		t.Fatalf("tenantUsers: %v", err)
	}
	if one || all[id.String()] {
		t.Errorf("inactive grant holder reads as super_admin: one=%v all=%v", one, all[id.String()])
	}
}
