//go:build integration

package oauthclient_test

import (
	"context"
	"errors"
	"testing"

	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// A grant and a revoke each write one me_audit_log row naming the operator
// principal; a change that changes nothing writes none.
func TestRoleChanges_AreAudited(t *testing.T) {
	migrate := dbtest.NewMigratePool(t)
	tenant := seedTenantRow(t, migrate)
	s := oauthclient.New(dbtest.NewAppPool(t))
	ctx := context.Background()
	c, _, err := s.IssueForTenant(ctx, uniqueName("ut-role-audit"), tenant)
	if err != nil {
		t.Fatalf("IssueForTenant: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = migrate.Exec(ctx, `DELETE FROM user_roles WHERE tenant_id = $1`, tenant)
		_, _ = migrate.Exec(ctx, `DELETE FROM me_audit_log WHERE tenant_id = $1`, tenant)
	})

	for _, step := range []func() error{
		func() error { return s.RevokeRole(ctx, tenant, c.ClientID, "admin") },
		func() error { return s.GrantRole(ctx, tenant, c.ClientID, "admin") },
		func() error { return s.GrantRole(ctx, tenant, c.ClientID, "admin") },
		func() error { return s.RevokeRole(ctx, tenant, c.ClientID, "admin") },
		func() error { return s.RevokeRole(ctx, tenant, c.ClientID, "admin") },
	} {
		if err := step(); err != nil {
			t.Fatalf("role change: %v", err)
		}
	}

	rows, err := migrate.Query(ctx,
		`SELECT concat_ws(' ', action, actor_principal, user_id::text, after->>'target_user_id',
		        (before->'roles')::text, (after->'roles')::text)
		   FROM me_audit_log WHERE tenant_id = $1 ORDER BY occurred_at`, tenant)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	head := "user_roles_replace operator:atlas-cli " + c.ClientID + " oauth_client:" + c.ClientID
	want := []string{head + ` [] ["admin"]`, head + ` ["admin"] []`}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("audit rows = %q, want %q", got, want)
	}
}

// A disabled client keeps its roles until they are revoked, so a revoke has
// to be able to find it. Lookup still refuses it.
func TestRevokeRole_ReachesADisabledClient(t *testing.T) {
	migrate := dbtest.NewMigratePool(t)
	tenant := seedTenantRow(t, migrate)
	s := oauthclient.New(dbtest.NewAppPool(t))
	ctx := context.Background()
	c, _, err := s.IssueForTenant(ctx, uniqueName("ut-role-disabled"), tenant)
	if err != nil {
		t.Fatalf("IssueForTenant: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = migrate.Exec(ctx, `DELETE FROM user_roles WHERE tenant_id = $1`, tenant)
		_, _ = migrate.Exec(ctx, `DELETE FROM me_audit_log WHERE tenant_id = $1`, tenant)
	})
	if err := s.GrantRole(ctx, tenant, c.ClientID, "admin"); err != nil {
		t.Fatalf("GrantRole: %v", err)
	}
	if _, err := migrate.Exec(ctx, `UPDATE oauth_clients SET disabled_at = now() WHERE id = $1`, c.ID); err != nil {
		t.Fatalf("disable: %v", err)
	}

	if _, err := s.Lookup(ctx, c.ClientID); !errors.Is(err, oauthclient.ErrUnknownClient) {
		t.Errorf("Lookup(disabled): err = %v, want ErrUnknownClient", err)
	}
	got, err := s.LookupIncludingDisabled(ctx, c.ClientID)
	if err != nil {
		t.Fatalf("LookupIncludingDisabled: %v", err)
	}
	if got.DisabledAt == nil || got.TenantID == nil || *got.TenantID != tenant {
		t.Fatalf("LookupIncludingDisabled = %+v, want disabled and bound to %s", got, tenant)
	}
	if err := s.RevokeRole(ctx, *got.TenantID, got.ClientID, "admin"); err != nil {
		t.Fatalf("RevokeRole: %v", err)
	}
	var held int
	if err := migrate.QueryRow(ctx, `SELECT count(*) FROM user_roles WHERE tenant_id = $1`, tenant).Scan(&held); err != nil {
		t.Fatalf("count roles: %v", err)
	}
	if held != 0 {
		t.Errorf("roles held after revoke = %d, want 0", held)
	}
	if _, err := s.LookupIncludingDisabled(ctx, "example-missing-client"); !errors.Is(err, oauthclient.ErrUnknownClient) {
		t.Errorf("LookupIncludingDisabled(missing): err = %v, want ErrUnknownClient", err)
	}
}
