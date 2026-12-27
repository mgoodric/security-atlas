//go:build integration

package grouprole_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/grouprole"
)

// applyOrganizationRecords runs the migration as the migration role. The rows
// it adds for tenants other tests left behind are removed again.
func applyOrganizationRecords(t *testing.T) {
	t.Helper()
	sql, err := os.ReadFile("../../../migrations/sql/20261396000000_organization_records.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	ctx := context.Background()
	var before []uuid.UUID
	if err := adminPool.QueryRow(ctx, `SELECT coalesce(array_agg(id), '{}') FROM tenants`).Scan(&before); err != nil {
		t.Fatalf("list tenants: %v", err)
	}
	if _, err := adminPool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("apply migration: %v", err)
	}
	t.Cleanup(func() {
		if _, err := adminPool.Exec(ctx, `DELETE FROM tenants WHERE NOT (id = ANY($1))`, before); err != nil {
			t.Errorf("remove added tenants: %v", err)
		}
	})
}

func tenantRow(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var row string
	if err := adminPool.QueryRow(context.Background(),
		`SELECT coalesce((SELECT to_jsonb(t)::text FROM tenants t WHERE id = $1), '')`, id).Scan(&row); err != nil {
		t.Fatalf("read tenant row: %v", err)
	}
	return row
}

// #3512: a tenant with users and no record gets one, after which a sign-in
// that grants a role works there. Existing records stay as they are, and a
// second run changes nothing.
func TestOrganizationRecordsMigration_3512(t *testing.T) {
	requireAdminPool(t)
	existing := seedTenant(t, "gr-has-record")
	seedMember(t, existing, "active")
	existingBefore := tenantRow(t, existing)

	missing := uuid.New()
	t.Cleanup(func() {
		for _, table := range []string{"group_role_audit_log", "oidc_idp_group_mappings", "user_roles", "users"} {
			_, _ = adminPool.Exec(context.Background(), fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = $1`, table), missing)
		}
	})
	user := seedMember(t, missing, "active")
	seedMember(t, missing, "active")
	seedMapping(t, missing, uuid.Nil, "Viewers", "viewer")
	if row := tenantRow(t, missing); row != "" {
		t.Fatalf("tenant already has a record: %s", row)
	}

	applyOrganizationRecords(t)
	added := tenantRow(t, missing)
	var name string
	var bootstrap bool
	if err := adminPool.QueryRow(context.Background(),
		`SELECT name, is_bootstrap_tenant FROM tenants WHERE id = $1`, missing).Scan(&name, &bootstrap); err != nil {
		t.Fatalf("read added record: %v", err)
	}
	if name != "Organization "+missing.String() || bootstrap {
		t.Fatalf("added record: name=%q is_bootstrap_tenant=%v", name, bootstrap)
	}

	res, err := grouprole.NewResolver(appPool).Derive(tenantCtx(t, missing), grouprole.DeriveInput{
		UserID: user, Groups: []string{"Viewers"}, Source: grouprole.SourceOIDC,
	})
	if err != nil {
		t.Fatalf("sign-in derivation: %v", err)
	}
	if len(res.Granted) != 1 || rolesFor(t, missing, user)["viewer"] != "group-derived" {
		t.Fatalf("granted=%v roles=%v, want viewer", res.Granted, rolesFor(t, missing, user))
	}

	applyOrganizationRecords(t)
	if got := tenantRow(t, missing); got != added {
		t.Errorf("second run changed the added record: %s, was %s", got, added)
	}
	if got := tenantRow(t, existing); got != existingBefore {
		t.Errorf("existing record changed: %s, was %s", got, existingBefore)
	}
}

// #3512: an SSO config or a SCIM credential that is not revoked is reason
// enough for a record. A revoked credential and the all-zeros id are not.
func TestOrganizationRecordsMigration_ConfigAndCredential_3512(t *testing.T) {
	requireAdminPool(t)
	config, live, revoked := uuid.New(), uuid.New(), uuid.New()
	// The all-zeros id has its own user here, removed by id below.
	zeroUser := uuid.New()
	ctx := context.Background()
	t.Cleanup(func() {
		ids := []uuid.UUID{config, live, revoked}
		_, _ = adminPool.Exec(ctx, `DELETE FROM oidc_idp_configs WHERE tenant_id = ANY($1)`, ids)
		_, _ = adminPool.Exec(ctx, `DELETE FROM scim_credentials WHERE tenant_id = ANY($1)`, ids)
		_, _ = adminPool.Exec(ctx, `DELETE FROM users WHERE id = $1`, zeroUser)
	})
	seedIDPConfig(t, config, "records-idp")
	for tenant, revokedAt := range map[uuid.UUID]any{live: nil, revoked: time.Now()} {
		hash := sha256.Sum256([]byte(tenant.String()))
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO scim_credentials (tenant_id, token_hash, revoked_at) VALUES ($1, $2, $3)`,
			tenant, hash[:], revokedAt); err != nil {
			t.Fatalf("seed scim credential: %v", err)
		}
	}
	if _, err := adminPool.Exec(ctx,
		`INSERT INTO users (id, tenant_id, email, display_name, status) VALUES ($1, $2, $3, 'Zero', 'active')`,
		zeroUser, uuid.Nil, "test-zero-"+zeroUser.String()[:8]+"@example.com"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	zeroBefore := tenantRow(t, uuid.Nil)

	applyOrganizationRecords(t)
	for name, tenant := range map[string]uuid.UUID{"sso config": config, "live credential": live} {
		if tenantRow(t, tenant) == "" {
			t.Errorf("%s: no record added", name)
		}
	}
	if row := tenantRow(t, revoked); row != "" {
		t.Errorf("revoked credential: record added: %s", row)
	}
	if got := tenantRow(t, uuid.Nil); got != zeroBefore {
		t.Errorf("all-zeros id: record = %s, was %q", got, zeroBefore)
	}
}
