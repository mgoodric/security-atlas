//go:build integration

package adminsuperadmins_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

var unusableShapes = map[string]string{
	"status disabled": `UPDATE users SET status = 'disabled' WHERE id = $1`,
	"inactive":        `UPDATE users SET active = false WHERE id = $1`,
}

func grantCount(t *testing.T, id uuid.UUID) int {
	t.Helper()
	var n int
	if err := adminPool.QueryRow(context.Background(),
		`SELECT count(*) FROM super_admins WHERE user_id = $1`, id).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// The other usable accounts sit in another tenant than the caller's session,
// so only the BYPASSRLS pool can see them.
func TestDemote_GrantOnUnusableAccountDoesNotCount(t *testing.T) {
	for name, disable := range unusableShapes {
		t.Run(name, func(t *testing.T) {
			resetSuperAdmins(t)
			session := seedTenant(t, "demote session "+uuid.NewString())
			home := seedTenant(t, "demote home "+uuid.NewString())
			working, dormant := uuid.New(), uuid.New()
			seedAccount(t, home, working)
			seedAccount(t, home, dormant)
			seedSuperAdmin(t, working, "bootstrap_first_install")
			seedSuperAdmin(t, dormant, "manual_grant")
			if _, err := adminPool.Exec(context.Background(), disable, dormant); err != nil {
				t.Fatalf("disable: %v", err)
			}
			h := newRouter(t, session, working, true)

			res, body := doRequest(t, h, http.MethodDelete, "/v1/admin/super-admins/"+working.String(), nil)
			if res.StatusCode != http.StatusConflict || grantCount(t, working) != 1 {
				t.Fatalf("demote of the only usable super_admin = %d %v, want 409", res.StatusCode, body)
			}
			res, body = doRequest(t, h, http.MethodDelete, "/v1/admin/super-admins/"+dormant.String(), nil)
			if res.StatusCode != http.StatusNoContent || grantCount(t, dormant) != 0 {
				t.Fatalf("demote of the unusable grant = %d %v, want 204", res.StatusCode, body)
			}
		})
	}
}

func TestGrant_RefusesUnusableOrMissingAccount(t *testing.T) {
	resetSuperAdmins(t)
	session := seedTenant(t, "grant session "+uuid.NewString())
	home := seedTenant(t, "grant home "+uuid.NewString())
	actor := uuid.New()
	seedAccount(t, session, actor)
	seedSuperAdmin(t, actor, "bootstrap_first_install")
	h := newRouter(t, session, actor, true)

	grant := func(id uuid.UUID) (int, map[string]any) {
		res, body := doRequest(t, h, http.MethodPost, "/v1/admin/super-admins",
			map[string]string{"user_id": id.String()})
		return res.StatusCode, body
	}
	missing := uuid.New()
	if code, body := grant(missing); code != http.StatusNotFound || grantCount(t, missing) != 0 {
		t.Errorf("grant to a missing account = %d %v, want 404 and no row", code, body)
	}
	for name, disable := range unusableShapes {
		id := uuid.New()
		seedAccount(t, home, id)
		if _, err := adminPool.Exec(context.Background(), disable, id); err != nil {
			t.Fatalf("disable: %v", err)
		}
		if code, body := grant(id); code != http.StatusConflict || grantCount(t, id) != 0 {
			t.Errorf("%s: grant = %d %v, want 409 and no row", name, code, body)
		}
	}
}

// The list says which holders can sign in, so the page can apply the rule
// Demote applies.
func TestList_SaysWhichAccountsCanSignIn(t *testing.T) {
	resetSuperAdmins(t)
	session := seedTenant(t, "list session "+uuid.NewString())
	home := seedTenant(t, "list home "+uuid.NewString())
	working, dormant, rowless := uuid.New(), uuid.New(), uuid.New()
	seedAccount(t, session, working)
	seedAccount(t, home, dormant)
	for _, id := range []uuid.UUID{working, dormant, rowless} {
		seedSuperAdmin(t, id, "manual_grant")
	}
	if _, err := adminPool.Exec(context.Background(), unusableShapes["inactive"], dormant); err != nil {
		t.Fatalf("disable: %v", err)
	}

	res, body := doRequest(t, newRouter(t, session, working, true), http.MethodGet, "/v1/admin/super-admins", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list = %d %v", res.StatusCode, body)
	}
	got := map[string]any{}
	items, _ := body["items"].([]any)
	for _, item := range items {
		m, _ := item.(map[string]any)
		id, _ := m["user_id"].(string)
		got[id] = m["can_sign_in"]
	}
	for id, want := range map[uuid.UUID]bool{working: true, dormant: false, rowless: false} {
		if got[id.String()] != want {
			t.Errorf("can_sign_in[%s] = %v, want %v", id, got[id.String()], want)
		}
	}
}
