//go:build integration

// #3359: a signed-in browser session gets a code from /oauth/authorize, and
// the code redeems for a token, all through the production router.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// authorize3359 is a browser's GET /oauth/authorize with its session cookie,
// and the redirect it is answered with.
func (e *env3230) authorize3359(t *testing.T, clientID, tenantID, verifier string) *url.URL {
	t.Helper()
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect3230},
		"state": {"s3359"}, "code_challenge": {challenge3230(verifier)}, "code_challenge_method": {"S256"},
	}
	if tenantID != "" {
		q.Set("tenant_id", tenantID)
	}
	req, err := http.NewRequest(http.MethodGet, e.url+"/oauth/authorize?"+q.Encode(), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.AddCookie(e.session)
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize = %d; want 302", resp.StatusCode)
	}
	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("Location: %v", err)
	}
	return loc
}

// unboundClient3359 is a client of no tenant, so the request says which one.
func (e *env3230) unboundClient3359(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	c, _, err := oauthclient.New(e.app).Issue(ctx, "it-3359-"+uuid.NewString())
	if err != nil {
		t.Fatalf("issue client: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.admin.Exec(context.Background(), `DELETE FROM oauth_clients WHERE client_id = $1`, c.ClientID)
	})
	if err := oauthcode.New(e.app).RegisterRedirectURI(ctx, c.ClientID, redirect3230); err != nil {
		t.Fatalf("register redirect: %v", err)
	}
	return c.ClientID
}

func TestAuthorize_SignedInSessionGetsACodeAndAToken(t *testing.T) {
	e := newEnv3230(t)
	unbound := e.unboundClient3359(t)
	for name, tc := range map[string]struct{ clientID, tenantID string }{
		"multi-tenant, tenant_id named":   {unbound, e.tenant},
		"multi-tenant, client's tenant":   {e.clientID, ""},
		"single-tenant, tenant_id absent": {unbound, ""},
	} {
		t.Run(name, func(t *testing.T) {
			verifier := uuid.NewString() + uuid.NewString()
			loc := e.authorize3359(t, tc.clientID, tc.tenantID, verifier)
			code := loc.Query().Get("code")
			if loc.Host != "web.example" || code == "" || loc.Query().Get("state") != "s3359" {
				t.Fatalf("authorize redirected to %s; want the client with a code", loc.Path)
			}
			token := e.grant(t, url.Values{
				"grant_type": {"authorization_code"}, "code": {code},
				"code_verifier": {verifier}, "redirect_uri": {redirect3230}, "client_id": {tc.clientID},
			})
			claims, err := e.signer.Verify(context.Background(), token)
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			tenant := uuid.MustParse(e.tenant)
			if claims.CurrentTenantID != tenant || !slices.Contains(claims.Roles[tenant], "admin") {
				t.Errorf("tenant/roles = %s %v", claims.CurrentTenantID, claims.Roles)
			}
			if status, _ := e.call(t, http.MethodGet, "/v1/me", token, "", ""); status != http.StatusOK {
				t.Errorf("GET /v1/me = %d; want 200", status)
			}
		})
	}
}

func TestAuthorize_SessionOfAnotherTenantGoesToSignIn(t *testing.T) {
	e := newEnv3230(t)
	unbound := e.unboundClient3359(t)
	other := dbtest.SeedTenant(t, e.admin)

	loc := e.authorize3359(t, unbound, other, uuid.NewString()+uuid.NewString())
	back, err := url.Parse(loc.Query().Get("from"))
	if err != nil || loc.Path != "/login" || back.Query().Get("tenant_id") != other || loc.Query().Get("code") != "" {
		t.Fatalf("authorize redirected to %s; want sign-in for the other tenant", loc.Path)
	}
	// The same cookie is good in its own tenant.
	if e.authorize3359(t, unbound, e.tenant, uuid.NewString()+uuid.NewString()).Query().Get("code") == "" {
		t.Fatal("no code in the session's own tenant")
	}
}

// twoTenants3359 makes the signed-in admin also an admin of a second tenant,
// and a super admin: the same identity-provider subject has a user row in
// each. It returns the second tenant.
func (e *env3230) twoTenants3359(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	second := dbtest.SeedTenant(t, e.admin, "user_roles", "users")
	subject, secondUser := uuid.NewString(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %q: %v", sql, err)
		}
	}
	var userID uuid.UUID
	if err := e.admin.QueryRow(ctx, `UPDATE users SET idp_issuer = 'https://idp.example', idp_subject = $2
		WHERE tenant_id = $1 AND email = $3 RETURNING id`, e.tenant, subject, email3230).Scan(&userID); err != nil {
		t.Fatalf("user: %v", err)
	}
	exec(`INSERT INTO users (id, tenant_id, email, display_name, status, time_zone, idp_issuer, idp_subject)
		VALUES ($1, $2, $3, 'Admin', 'active', '', 'https://idp.example', $4)`, secondUser, second, email3230, subject)
	exec(`INSERT INTO user_roles (tenant_id, user_id, role, granted_by) VALUES ($1, $2, 'admin', 'it-3359')`,
		second, secondUser.String())
	exec(`INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')`, userID)
	t.Cleanup(func() {
		_, _ = e.admin.Exec(context.Background(), `DELETE FROM super_admins WHERE user_id = $1`, userID)
	})
	return second
}

// codeToken3359 signs in through authorize and redeems the code.
func (e *env3230) codeToken3359(t *testing.T, clientID, tenantID string) string {
	t.Helper()
	verifier := uuid.NewString() + uuid.NewString()
	code := e.authorize3359(t, clientID, tenantID, verifier).Query().Get("code")
	if code == "" {
		t.Fatal("no code")
	}
	return e.grant(t, url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {redirect3230}, "client_id": {clientID},
	})
}

// deviceApprovedWith3359 is a command-line login approved with token.
func (e *env3230) deviceApprovedWith3359(t *testing.T, token string) string {
	t.Helper()
	status, auth := e.call(t, http.MethodPost, oauth.PathDeviceAuthorization, "",
		"application/x-www-form-urlencoded", url.Values{"client_id": {e.clientID}}.Encode())
	userCode, _ := auth["user_code"].(string)
	deviceCode, _ := auth["device_code"].(string)
	if status != http.StatusOK {
		t.Fatalf("device_authorization = %d", status)
	}
	if status, _ := e.call(t, http.MethodPost, oauth.PathDeviceApprove, token, "application/json",
		`{"user_code":"`+userCode+`"}`); status != http.StatusOK {
		t.Fatalf("device approve = %d", status)
	}
	return e.grant(t, url.Values{
		"grant_type": {oauth.GrantTypeDeviceCode}, "client_id": {e.clientID}, "device_code": {deviceCode},
	})
}

func (e *env3230) exchangeInto3359(t *testing.T, token, tenantID string) int {
	t.Helper()
	status, _ := e.exchange(t, url.Values{
		"grant_type":             {oauth.GrantTypeTokenExchange},
		"subject_token_type":     {oauth.SubjectTokenTypeJWT},
		"subject_token":          {token},
		"atlas:target_tenant_id": {tenantID},
	})
	return status
}

func TestAuthorize_BoundClientGetsACodeForItsTenant(t *testing.T) {
	e := newEnv3230(t)
	second := e.twoTenants3359(t)
	mine := uuid.MustParse(e.tenant)

	token := e.codeToken3359(t, e.clientID, "")
	// A command-line login approved with that token stays in the tenant too.
	device := e.deviceApprovedWith3359(t, token)

	for name, tok := range map[string]string{
		"code": token, "exchanged": e.switchTenant(t, token), "device": device,
	} {
		claims, err := e.signer.Verify(context.Background(), tok)
		if err != nil {
			t.Fatalf("%s: verify: %v", name, err)
		}
		if claims.CurrentTenantID != mine || !slices.Equal(claims.AvailableTenants, []uuid.UUID{mine}) ||
			len(claims.Roles) != 1 || !slices.Contains(claims.Roles[mine], "admin") || claims.SuperAdmin {
			t.Errorf("%s: tenants %v roles %v super_admin %v; want the client's tenant only",
				name, claims.AvailableTenants, claims.Roles, claims.SuperAdmin)
		}
		if got := e.exchangeInto3359(t, tok, second); got != http.StatusForbidden {
			t.Errorf("%s: exchange into the other tenant = %d; want 403", name, got)
		}
	}
}

func TestAuthorize_UnboundClientGetsEveryTenantOfThePerson(t *testing.T) {
	e := newEnv3230(t)
	second := e.twoTenants3359(t)

	token := e.codeToken3359(t, e.unboundClient3359(t), e.tenant)
	claims, err := e.signer.Verify(context.Background(), token)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(claims.AvailableTenants) != 2 || len(claims.Roles) != 2 || !claims.SuperAdmin {
		t.Errorf("tenants %v roles %v super_admin %v; want both tenants", claims.AvailableTenants, claims.Roles, claims.SuperAdmin)
	}
	if got := e.exchangeInto3359(t, token, second); got != http.StatusOK {
		t.Errorf("exchange into the other tenant = %d; want 200", got)
	}
	// A super admin approves a device, and the device is one too.
	device, err := e.signer.Verify(context.Background(), e.deviceApprovedWith3359(t, token))
	if err != nil {
		t.Fatalf("verify device token: %v", err)
	}
	if !device.SuperAdmin {
		t.Error("device token has no super_admin")
	}
}

func TestAuthorize_RevokedSessionGoesToSignIn(t *testing.T) {
	e := newEnv3230(t)
	tag, err := e.admin.Exec(context.Background(),
		`UPDATE sessions SET revoked_at = now() WHERE id = $1`, e.session.Value)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("revoke: %d rows, %v", tag.RowsAffected(), err)
	}

	loc := e.authorize3359(t, e.clientID, "", uuid.NewString()+uuid.NewString())
	if loc.Path != "/login" || loc.Query().Get("code") != "" {
		t.Fatalf("authorize redirected to %s; want sign-in and no code", loc.Path)
	}
}

func TestAuthorize_BoundClientOfATenantThePersonIsNotInGetsNoCode(t *testing.T) {
	e := newEnv3230(t)
	ctx := context.Background()
	other := dbtest.SeedTenant(t, e.admin)
	if _, err := e.admin.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $2)`, other, "it-3359-"+other); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.admin.Exec(context.Background(), `DELETE FROM oauth_clients WHERE bound_tenant_id = $1`, other)
		_, _ = e.admin.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, other)
	})
	c, _, err := oauthclient.New(e.app).IssueForTenant(ctx, "it-3359-"+uuid.NewString(), uuid.MustParse(other))
	if err != nil {
		t.Fatalf("issue client: %v", err)
	}
	if err := oauthcode.New(e.app).RegisterRedirectURI(ctx, c.ClientID, redirect3230); err != nil {
		t.Fatalf("register redirect: %v", err)
	}

	loc := e.authorize3359(t, c.ClientID, "", uuid.NewString()+uuid.NewString())
	if loc.Path != "/login" || loc.Query().Get("code") != "" {
		t.Fatalf("authorize redirected to %s; want sign-in and no code", loc.Path)
	}
}
