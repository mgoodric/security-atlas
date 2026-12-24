//go:build integration

// SCIM deactivation of a super_admin, over HTTP through the server's own
// wiring: the refusal needs the auth pool the server hands the SCIM store.
package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/scim"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func TestSCIM_LastSuperAdminDeactivationRefusedByTheServer(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := dbtest.SeedTenant(t, admin, "scim_audit_log", "scim_credentials", "notifications", "users")
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	exec(`INSERT INTO tenants (id, name) VALUES ($1, $2)`, tenant, "scim-"+tenant[:8])
	t.Cleanup(func() { _, _ = admin.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, tenant) })
	id := uuid.New()
	exec(`INSERT INTO users (id, tenant_id, email, status) VALUES ($1, $2, $3, 'active')`,
		id, tenant, id.String()+"@example.test")
	exec(`DELETE FROM super_admins`)
	exec(`INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')`, id)
	t.Cleanup(func() { _, _ = admin.Exec(ctx, `DELETE FROM super_admins WHERE user_id = $1`, id) })

	hasher, err := bearer.NewHasher([]byte("test-bearer-hash-key-at-least-32-bytes-long!!"))
	if err != nil {
		t.Fatalf("hasher: %v", err)
	}
	creds := scim.NewCredentialStore(app, admin, hasher)
	creds.SetPrefix(bearer.PrefixTest)
	tctx, err := tenancy.WithTenant(ctx, tenant)
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	_, token, err := creds.Issue(tctx, tenant, "test-idp", scim.Actor{})
	if err != nil {
		t.Fatalf("issue credential: %v", err)
	}

	srv := api.New(api.Config{})
	srv.AttachDB(app)
	srv.AttachAuthPool(admin)
	srv.AttachSCIM(creds)
	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)

	const off = `{"Operations":[{"op":"replace","path":"active","value":false}]}`
	for _, call := range []struct{ method, body string }{
		{http.MethodPatch, off},
		{http.MethodPut, `{"userName":"` + id.String() + `@example.test","active":false}`},
		{http.MethodDelete, ""},
	} {
		req, err := http.NewRequest(call.method, ts.URL+"/scim/v2/Users/"+id.String(), strings.NewReader(call.body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", scim.ContentType)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", call.method, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Errorf("%s = %d, want 409", call.method, resp.StatusCode)
		}
	}
}
