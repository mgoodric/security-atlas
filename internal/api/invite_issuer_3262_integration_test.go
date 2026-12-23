//go:build integration

// #3262: over the real HTTP chain, only a person's own sign-in creates or
// reissues an invite. A token exchanged from an admin's API key and a machine
// client's token are refused.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
)

func TestInvitesAreIssuedOnlyByASignIn3262(t *testing.T) {
	e := newEnv3223(t)
	hasher, err := bearer.NewHasher([]byte("test-bearer-hash-key-at-least-32-bytes-long!!"))
	if err != nil {
		t.Fatalf("hasher: %v", err)
	}
	// The invite routes exist only once a store is attached, so build the
	// handler again.
	e.srv.AttachInvites(invites.NewStore(e.app, hasher))
	ts := httptest.NewServer(e.srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)
	e.url = ts.URL
	ctx := context.Background()
	// The admin-roster lock is taken on the tenant's row, which every install
	// has and the shared harness does not seed.
	if _, err := e.admin.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $2)`,
		e.tenant, "test-3262-"+e.tenant); err != nil {
		t.Fatalf("seed tenant row: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.admin.Exec(ctx, `DELETE FROM local_invites WHERE tenant_id = $1`, e.tenant)
		_, _ = e.admin.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, e.tenant)
	})

	_, session := e.person(t, e.tenant, "admin")
	status, out := e.call(t, http.MethodPost, "/v1/admin/users/invites", session, "application/json",
		`{"email":"signed-in@example.test","display_name":"S","role":"viewer"}`)
	if status != http.StatusCreated {
		t.Fatalf("control: a signed-in admin's create = %d %v; want 201", status, out)
	}
	invite, _ := out["invite"].(map[string]any)
	id, _ := invite["id"].(string)

	_, key := e.issue(t, session, `{"roles":["admin"],"ttl_seconds":3600}`)
	machine := testjwt.AdminFor(uuid.MustParse(e.tenant))
	machine.Subject = "oauth_client:" + uuid.NewString()

	for name, token := range map[string]string{
		"token from an admin's api key": e.token(t, key),
		"machine client":                e.srv.IssueTestJWT(t, machine),
	} {
		for path, body := range map[string]string{
			"/v1/admin/users/invites":                    `{"email":"other@example.test","display_name":"O","role":"viewer"}`,
			"/v1/admin/users/invites/" + id + "/reissue": `{}`,
		} {
			if status, out := e.call(t, http.MethodPost, path, token, "application/json", body); status != http.StatusForbidden {
				t.Errorf("%s: POST %s = %d %v; want 403", name, path, status, out)
			}
		}
	}
}
