//go:build integration

// #3262: an invite ends for good when its sender stops being an active
// admin, the pending list says which links are dead, and only a person's own
// sign-in issues one.
package invites_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/authz"
)

// session signs an admin token for user in tenant; mutate shapes it.
func (s stack) session(t *testing.T, tenant uuid.UUID, subject string, mutate func(*jwt.AtlasClaims)) string {
	t.Helper()
	now := time.Now()
	claims := jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer, Subject: subject, Audience: []string{issuer},
			ExpiresAt: now.Add(time.Hour).Unix(), IssuedAt: now.Unix(), NotBefore: now.Unix(), ID: uuid.NewString(),
		},
		IDPIssuer:        "local",
		CurrentTenantID:  tenant,
		AvailableTenants: []uuid.UUID{tenant},
		Roles:            map[uuid.UUID][]string{tenant: {string(authz.RoleAdmin)}},
	}
	if mutate != nil {
		mutate(&claims)
	}
	tok, err := s.signer.Sign(context.Background(), claims)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return tok
}

// pending returns the pending list keyed by email, as the admin page gets it.
func (s stack) pending(t *testing.T, bearer string) map[string]invites.Invite {
	t.Helper()
	rr := s.do(bearer, http.MethodGet, "/v1/admin/users/invites", nil)
	var body struct {
		Items []invites.Invite `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rr.Code, rr.Body.String())
	}
	out := map[string]invites.Invite{}
	for _, i := range body.Items {
		out[i.Email] = i
	}
	return out
}

// Removing the sender while their link is being accepted, roles first and
// the disable after, as the admin API does it: accept waits on the roster
// lock, so neither side is aborted as a deadlock victim.
func TestRemovingTheSenderDuringAcceptDoesNotDeadlock(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "inflight@example.test", authz.RoleAdmin)
	sender := issuerOf(t, got.Invite.ID)

	ctx := context.Background()
	tx, err := admin.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	step := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%q: %v", sql, err)
		}
	}
	// users.LockAdmins.
	step(`SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenant)
	step(`DELETE FROM user_roles WHERE tenant_id = $1 AND user_id = $2`, tenant, sender.String())
	done := make(chan int, 1)
	go func() { done <- s.accept(got.Token, goodPass).Code }()
	select {
	case code := <-done:
		t.Fatalf("accept answered %d without waiting for the removal", code)
	case <-time.After(1500 * time.Millisecond):
	}
	step(`UPDATE users SET status = 'disabled' WHERE tenant_id = $1 AND id = $2`, tenant, sender)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit removal: %v", err)
	}
	if code := <-done; code != http.StatusBadRequest {
		t.Errorf("accept = %d, want 400", code)
	}
}

// Whatever takes the sender's admin standing, giving it back does not bring
// the link back.
func TestInviteStaysEndedWhenTheSenderRegainsAdmin(t *testing.T) {
	type change struct {
		lose, regain func(t *testing.T, s stack, tenant, sender uuid.UUID, other string)
	}
	sql := func(queries ...string) func(*testing.T, stack, uuid.UUID, uuid.UUID, string) {
		return func(t *testing.T, _ stack, tenant, sender uuid.UUID, _ string) {
			t.Helper()
			for _, q := range queries {
				exec(t, q, tenant, sender.String())
			}
		}
	}
	patch := func(role authz.Role) func(*testing.T, stack, uuid.UUID, uuid.UUID, string) {
		return func(t *testing.T, s stack, _, sender uuid.UUID, other string) {
			t.Helper()
			rr := s.do(other, http.MethodPatch, "/v1/admin/users/"+sender.String()+"/roles",
				map[string]any{"roles": []authz.Role{role}})
			if rr.Code != http.StatusOK {
				t.Fatalf("patch roles = %d %s", rr.Code, rr.Body.String())
			}
		}
	}
	remove := func(t *testing.T, s stack, tenant, sender uuid.UUID, other string) {
		t.Helper()
		rr := s.do(other, http.MethodPost, "/v1/admin/users/revoke",
			map[string]any{"tenant_id": tenant, "user_id": sender, "remove_membership": true})
		if rr.Code != http.StatusNoContent && rr.Code != http.StatusOK {
			t.Fatalf("revoke = %d %s", rr.Code, rr.Body.String())
		}
	}
	const grant = `INSERT INTO user_roles (tenant_id, user_id, role) VALUES ($1, $2, 'admin')`
	const enable = `UPDATE users SET status = 'active', active = true WHERE tenant_id = $1 AND id = $2::uuid`
	for name, c := range map[string]change{
		"role replaced": {patch(authz.RoleViewer), patch(authz.RoleAdmin)},
		"removed":       {remove, sql(enable, grant)},
		// SCIM deprovisioning sets both columns and leaves the role rows.
		"scim deprovisioned": {sql(`UPDATE users SET status = 'disabled', active = false WHERE tenant_id = $1 AND id = $2::uuid`), sql(enable)},
		"deactivated":        {sql(`UPDATE users SET active = false WHERE tenant_id = $1 AND id = $2::uuid`), sql(enable)},
		// Group mappings and SSO config removal delete the role row.
		"role row deleted": {sql(`DELETE FROM user_roles WHERE tenant_id = $1 AND user_id = $2`), sql(grant)},
	} {
		t.Run(name, func(t *testing.T) {
			s, tenant := newStack(t), seedTenant(t)
			boss := s.member(t, tenant, authz.RoleAdmin)
			other := s.member(t, tenant, authz.RoleAdmin)
			got := s.invite(t, boss, "heir@example.test", authz.RoleAdmin)
			sender := issuerOf(t, got.Invite.ID)

			c.lose(t, s, tenant, sender, other)
			c.regain(t, s, tenant, sender, other)

			if rr := s.accept(got.Token, goodPass); rr.Code != http.StatusBadRequest {
				t.Fatalf("accept after the sender regained admin = %d %s, want 400", rr.Code, rr.Body.String())
			}
			if why := s.pending(t, other)["heir@example.test"].Unusable; why != invites.UnusableSenderNotAdmin {
				t.Errorf("pending list says %q, want %q", why, invites.UnusableSenderNotAdmin)
			}

			// A current admin gives it a new link.
			rr := s.do(other, http.MethodPost, "/v1/admin/users/invites/"+got.Invite.ID.String()+"/reissue", map[string]any{})
			var again issued
			if err := json.Unmarshal(rr.Body.Bytes(), &again); err != nil || rr.Code != http.StatusOK {
				t.Fatalf("reissue = %d %s", rr.Code, rr.Body.String())
			}
			if again.Invite.Unusable != "" {
				t.Errorf("reissued invite still unusable: %q", again.Invite.Unusable)
			}
			if rr := s.accept(again.Token, goodPass); rr.Code != http.StatusOK {
				t.Errorf("accept of the reissued link = %d %s", rr.Code, rr.Body.String())
			}
		})
	}
}

// A replacement that keeps admin removes and re-adds the row in one
// transaction; it ends nothing.
func TestRoleReplacementThatKeepsAdminKeepsInvites(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	other := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "kept@example.test", authz.RoleViewer)
	rr := s.do(other, http.MethodPatch, "/v1/admin/users/"+issuerOf(t, got.Invite.ID).String()+"/roles",
		map[string]any{"roles": []authz.Role{authz.RoleAdmin, authz.RoleViewer}})
	if rr.Code != http.StatusOK {
		t.Fatalf("patch roles = %d %s", rr.Code, rr.Body.String())
	}
	if why := s.pending(t, other)["kept@example.test"].Unusable; why != "" {
		t.Errorf("unusable = %q, want none", why)
	}
	if rr := s.accept(got.Token, goodPass); rr.Code != http.StatusOK {
		t.Errorf("accept = %d %s", rr.Code, rr.Body.String())
	}
}

func TestPendingListMarksAnInviteWhoseEmailHasAnAccount(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	s.invite(t, boss, "fine@example.test", authz.RoleViewer)
	s.invite(t, boss, "taken@example.test", authz.RoleViewer)
	exec(t, `INSERT INTO users (id, tenant_id, email, display_name, status)
	         VALUES (gen_random_uuid(), $1, 'Taken@example.test', 'From SSO', 'active')`, tenant)
	// Its sender ended too: the account wins, since a reissue would be
	// refused.
	exec(t, `UPDATE local_invites SET ended_at = now() WHERE tenant_id = $1 AND email = 'taken@example.test'`, tenant)
	list := s.pending(t, boss)
	if got := list["taken@example.test"].Unusable; got != invites.UnusableAccountExists {
		t.Errorf("taken = %q", got)
	}
	if got := list["fine@example.test"].Unusable; got != "" {
		t.Errorf("fine = %q", got)
	}
}

// An SSO or SCIM insert of the address in another letter case that has not
// committed yet is waited for, not missed (#3225 decisions D9).
func TestUncommittedAccountInAnotherCaseIsADeadLink(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "racing@example.test", authz.RoleViewer)
	code := s.acceptDuring(t, got.Token,
		`INSERT INTO users (id, tenant_id, email, display_name, status)
		 VALUES (gen_random_uuid(), $1, 'Racing@Example.test', 'From SCIM', 'active')`, tenant)
	if code != http.StatusBadRequest {
		t.Errorf("accept = %d, want 400", code)
	}
	if n := str(t, `SELECT count(*)::text FROM users WHERE tenant_id = $1 AND lower(email) = 'racing@example.test'`, tenant); n != "1" {
		t.Errorf("accounts for the address = %s, want 1", n)
	}
}

// A super admin who switched tenants has no account there.
func TestCallerFromAnotherOrganisationIsToldWhy(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "theirs@example.test", authz.RoleViewer)
	visitor := s.session(t, tenant, "user:"+uuid.NewString(), func(c *jwt.AtlasClaims) { c.SuperAdmin = true })
	for path, body := range map[string]map[string]any{
		"/v1/admin/users/invites": {"email": "v@example.test", "display_name": "V", "role": "viewer"},
		"/v1/admin/users/invites/" + got.Invite.ID.String() + "/reissue": {},
	} {
		rr := s.do(visitor, http.MethodPost, path, body)
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "belongs to another organisation") {
			t.Errorf("%s = %d %s, want 403 saying why", path, rr.Code, rr.Body.String())
		}
	}
}

// Neither an API key nor a machine client creates or reissues an invite,
// even a key bound to an admin.
func TestOnlyASignInIssuesAnInvite(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "held@example.test", authz.RoleViewer)
	sender := issuerOf(t, got.Invite.ID)

	t.Run("store", func(t *testing.T) {
		store := invites.NewStore(app, hasher(t))
		ctx := context.Background()
		for name, actor := range map[string]invites.Actor{
			// What a key bound to an admin user resolves to.
			"api key": {UserID: sender, Principal: sender.String()},
			// A machine client names no user.
			"machine client":           {Principal: "oauth_client:x"},
			"machine client signed in": {Principal: "oauth_client:x", SignedIn: true},
		} {
			_, _, err := store.Create(ctx, tenant, actor,
				invites.NewInput{Email: "s@example.test", DisplayName: "S", Role: "viewer"})
			if !errors.Is(err, invites.ErrNotAdmin) {
				t.Errorf("%s: create = %v, want ErrNotAdmin", name, err)
			}
			if _, _, err := store.Reissue(ctx, tenant, actor, got.Invite.ID); !errors.Is(err, invites.ErrNotAdmin) {
				t.Errorf("%s: reissue = %v, want ErrNotAdmin", name, err)
			}
		}
	})

	t.Run("handler", func(t *testing.T) {
		// Without the server's key-token gate in front.
		for name, token := range map[string]string{
			"token from an api key": s.session(t, tenant, "user:"+sender.String(), func(c *jwt.AtlasClaims) {
				c.APIKey = &jwt.APIKeyClaim{ID: "key_" + uuid.NewString()}
			}),
			"machine client": s.session(t, tenant, "oauth_client:"+uuid.NewString(), func(c *jwt.AtlasClaims) { c.SuperAdmin = true }),
		} {
			for path, body := range map[string]map[string]any{
				"/v1/admin/users/invites": {"email": "h@example.test", "display_name": "H", "role": "viewer"},
				"/v1/admin/users/invites/" + got.Invite.ID.String() + "/reissue": {},
			} {
				if rr := s.do(token, http.MethodPost, path, body); rr.Code != http.StatusForbidden {
					t.Errorf("%s: %s = %d %s, want 403", name, path, rr.Code, rr.Body.String())
				}
			}
		}
	})

	if rr := s.accept(got.Token, goodPass); rr.Code != http.StatusOK {
		t.Errorf("the refused reissues replaced the link: %d %s", rr.Code, rr.Body.String())
	}
}

func TestReissueEmailsOnlyWhenAsked(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "again@example.test", authz.RoleViewer)
	path := "/v1/admin/users/invites/" + got.Invite.ID.String() + "/reissue"
	s.do(boss, http.MethodPost, path, map[string]any{})
	if len(s.mail.sent) != 0 {
		t.Fatalf("plain reissue sent %d messages", len(s.mail.sent))
	}
	rr := s.do(boss, http.MethodPost, path, map[string]any{"send_email": true})
	var out issued
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil || !out.EmailSent || len(s.mail.sent) != 1 {
		t.Fatalf("reissue = %d %s, messages %d", rr.Code, rr.Body.String(), len(s.mail.sent))
	}
	if !strings.Contains(s.mail.sent[0].HTMLBody, issuer+"/login/invite#"+out.Token) {
		t.Errorf("body lacks the new link: %s", s.mail.sent[0].HTMLBody)
	}
}
