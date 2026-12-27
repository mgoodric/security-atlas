//go:build integration

// #3335: an SSO sign-in also signs the browser in to the web app. Run like
// the other handler integration tests in this package.
package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	oauthapi "github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/idpconfig"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/oidc"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/auth/users"
)

const webIssuer = "https://atlas.example.test"

// webHandler is the handler cmd/atlas wires when the AS is on, and the
// signer whose tokens the API accepts.
func (h harness) webHandler(t *testing.T) (*authapi.Handler, *tokensign.Signer) {
	t.Helper()
	store, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("keystore: %v", err)
	}
	signer := tokensign.New(store)
	return authapi.New(h.dbResolverAuthn(t), users.NewStoreWithAuthPool(h.app, h.admin),
		sessions.NewStore(h.app, time.Hour), false, &authapi.LocalASConfig{
			Signer:   signer,
			Resolver: oauthapi.NewDBUserResolverWithAuthPool(h.app, h.admin),
			Issuer:   webIssuer,
		}), signer
}

// browserSignIn runs login and callback as a browser does: loginQuery on the
// login, and on the callback only what the IdP sends back (no tenant_id,
// because the registered redirect URI carries none).
func browserSignIn(t *testing.T, handler *authapi.Handler, idp *fakeIdP, loginQuery url.Values,
	callbackOpts ...func(*http.Request),
) *httptest.ResponseRecorder {
	t.Helper()
	login := httptest.NewRecorder()
	handler.OIDCLogin(login, httptest.NewRequest(http.MethodGet, "/auth/oidc/login?"+loginQuery.Encode(), nil))
	if login.Code != http.StatusFound {
		t.Fatalf("login = %d: %s", login.Code, login.Body.String())
	}
	var state string
	for _, c := range login.Result().Cookies() {
		switch c.Name {
		case oidc.StateCookie:
			state = c.Value
		case oidc.NonceCookie:
			idp.nonce = c.Value
		}
	}
	req := httptest.NewRequest(http.MethodGet,
		"/auth/oidc/callback?code=test-code&state="+url.QueryEscape(state), nil)
	req.Header.Set("Accept", "text/html")
	// The callback is a navigation from the IdP's site, and must go through.
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	for _, c := range login.Result().Cookies() {
		req.AddCookie(c)
	}
	for _, opt := range callbackOpts {
		opt(req)
	}
	rec := httptest.NewRecorder()
	handler.OIDCCallback(rec, req)
	return rec
}

func TestSSOSignIn_SignsInToTheWebAppWithTheUsersRoles(t *testing.T) {
	h := newHarness(t)
	tenant, other := uuid.New(), uuid.New()
	h.insertTenant(t, tenant, "SSO Org", "sso-org", false)
	// A second tenant: nothing implies which one the callback is for.
	h.insertTenant(t, other, "Other Org", "other-org", false)
	idp := newFakeIdP(t)
	idp.emailVerified = true
	h.saveSSO(t, tenant, settingsFor(idp, "s3cret"))
	handler, signer := h.webHandler(t)
	// An existing user ends the first-install branch.
	h.insertUser(t, other, seedUser{subject: "someone-else", issuer: "https://other.example"})
	query := url.Values{
		"idp": {"primary"}, "tenant_id": {tenant.String()},
		"return_to": {"/approvals?tab=open"},
	}

	first := browserSignIn(t, handler, idp, query)
	if first.Code != http.StatusFound || first.Header().Get("Location") != "/approvals?tab=open" {
		t.Fatalf("callback = %d Location %q; %s", first.Code, first.Header().Get("Location"), first.Body.String())
	}
	var userID uuid.UUID
	if err := h.admin.QueryRow(context.Background(),
		`SELECT id FROM users WHERE tenant_id = $1 AND idp_issuer = $2 AND idp_subject <> ''`,
		tenant, idp.srv.URL).Scan(&userID); err != nil {
		t.Fatalf("signed-in user: %v", err)
	}
	if _, err := h.admin.Exec(context.Background(),
		`INSERT INTO user_roles (tenant_id, user_id, role) VALUES ($1, $2, 'admin')`,
		tenant, userID.String()); err != nil {
		t.Fatalf("grant role: %v", err)
	}

	rec := browserSignIn(t, handler, idp, query)
	cookie := cookieNamed(rec, "atlas_jwt")
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" {
		t.Fatalf("atlas_jwt cookie = %+v; %d %s", cookie, rec.Code, rec.Body.String())
	}
	claims, err := signer.Verify(context.Background(), cookie.Value)
	if err != nil {
		t.Fatalf("verify token: %v", err)
	}
	if claims.Subject != "user:"+userID.String() || claims.CurrentTenantID != tenant {
		t.Errorf("subject/tenant = %s / %s", claims.Subject, claims.CurrentTenantID)
	}
	if !claims.WebSignIn {
		t.Error("token is not a web sign-in, so approvals refuse it (#3230)")
	}
	if !slices.Contains(claims.Roles[tenant], "admin") {
		t.Errorf("roles = %v, want admin", claims.Roles)
	}
	sess := cookieNamed(rec, sessions.CookieName)
	firstSess := cookieNamed(first, sessions.CookieName)
	if sess == nil || firstSess == nil || sess.Value == firstSess.Value {
		t.Fatal("each sign-in must start a session with a fresh id")
	}
	if n := h.count(t, `SELECT COUNT(*) FROM sessions WHERE id = $1 AND sign_ins ? $2`, sess.Value, claims.ID); n != 1 {
		t.Error("the token is not recorded on the session, so ending the session would not end it")
	}
}

func TestSSOSignIn_WebTokenIsSecureBehindTLS(t *testing.T) {
	h := newHarness(t)
	tenant := uuid.New()
	h.insertTenant(t, tenant, "SSO Org", "sso-org", false)
	idp := newFakeIdP(t)
	idp.emailVerified = true
	h.saveSSO(t, tenant, settingsFor(idp, "s3cret"))
	handler, _ := h.webHandler(t)
	query := url.Values{"idp": {"primary"}, "tenant_id": {tenant.String()}}

	// Secure cookies on is covered by TestSetWebTokenCookie_Secure.
	rec := browserSignIn(t, handler, idp, query, func(r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "https")
	})
	if c := cookieNamed(rec, "atlas_jwt"); c == nil || !c.Secure {
		t.Errorf("atlas_jwt behind TLS = %+v; %d %s", c, rec.Code, rec.Body.String())
	}
}

// #3285: the session row and the token take the user's session version, or a
// later password reset could not tell this sign-in from an older one.
func TestSSOSignIn_SessionCarriesTheUsersSessionVersion(t *testing.T) {
	h := newHarness(t)
	tenant := uuid.New()
	h.insertTenant(t, tenant, "SSO Org", "sso-org", false)
	idp := newFakeIdP(t)
	idp.emailVerified = true
	h.saveSSO(t, tenant, settingsFor(idp, uuid.NewString()))
	handler, signer := h.webHandler(t)
	query := url.Values{"idp": {"primary"}, "tenant_id": {tenant.String()}}

	browserSignIn(t, handler, idp, query)
	var userID uuid.UUID
	if err := h.admin.QueryRow(context.Background(),
		`SELECT id FROM users WHERE tenant_id = $1 AND idp_issuer = $2`, tenant, idp.srv.URL).Scan(&userID); err != nil {
		t.Fatalf("signed-in user: %v", err)
	}
	const version = 4
	if _, err := h.admin.Exec(context.Background(),
		`INSERT INTO user_session_cutoffs (user_id, not_before, version) VALUES ($1, 'epoch', $2)`, userID, version); err != nil {
		t.Fatalf("raise session version: %v", err)
	}
	t.Cleanup(func() {
		_, _ = h.admin.Exec(context.Background(), `DELETE FROM user_session_cutoffs WHERE user_id = $1`, userID)
	})

	rec := browserSignIn(t, handler, idp, query)
	sess, cookie := cookieNamed(rec, sessions.CookieName), cookieNamed(rec, "atlas_jwt")
	if sess == nil || cookie == nil {
		t.Fatalf("callback = %d; want a session and a token", rec.Code)
	}
	if n := h.count(t, `SELECT COUNT(*) FROM sessions WHERE id = $1 AND session_version = $2`, sess.Value, version); n != 1 {
		t.Error("the session row does not carry the user's session version")
	}
	claims, err := signer.Verify(context.Background(), cookie.Value)
	if err != nil {
		t.Fatalf("verify token: %v", err)
	}
	if claims.SessionVersion != version {
		t.Errorf("token session version = %d, want %d", claims.SessionVersion, version)
	}
}

// A refused browser sign-in starts no session of either kind, and goes to the
// sign-in page with the path the person was headed for.
func TestSSOSignIn_RefusalSetsNoSession(t *testing.T) {
	for name, refuse := range map[string]func(t *testing.T, h harness, tenant uuid.UUID, s *ssoSettings){
		"refused email domain": func(_ *testing.T, _ harness, _ uuid.UUID, s *ssoSettings) {
			s.AllowedEmailDomains = []string{"elsewhere.example"}
		},
		"deactivated account": func(*testing.T, harness, uuid.UUID, *ssoSettings) {},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			tenant := uuid.New()
			h.insertTenant(t, tenant, "SSO Org", "sso-org", false)
			idp := newFakeIdP(t)
			idp.emailVerified = true
			settings := settingsFor(idp, "s3cret")
			refuse(t, h, tenant, &settings)
			h.saveSSO(t, tenant, settings)
			handler, _ := h.webHandler(t)
			query := url.Values{
				"idp": {"primary"}, "tenant_id": {tenant.String()}, "return_to": {"/approvals"},
			}
			if name == "deactivated account" {
				browserSignIn(t, handler, idp, query)
				tag, err := h.admin.Exec(context.Background(),
					`UPDATE users SET status = 'disabled', active = false WHERE tenant_id = $1`, tenant)
				if err != nil || tag.RowsAffected() == 0 {
					t.Fatalf("deactivate: %v rows, %v", tag.RowsAffected(), err)
				}
			}

			rec := browserSignIn(t, handler, idp, query)
			loc, err := url.Parse(rec.Header().Get("Location"))
			if err != nil || rec.Code != http.StatusFound || loc.Path != "/login" ||
				loc.Query().Get("error") == "" || loc.Query().Get("from") != "/approvals" {
				t.Errorf("callback = %d Location %q", rec.Code, rec.Header().Get("Location"))
			}
			for _, cookie := range []string{"atlas_jwt", sessions.CookieName} {
				if c := cookieNamed(rec, cookie); c != nil {
					t.Errorf("%s set on a refused sign-in", cookie)
				}
			}
		})
	}
}

func TestSSOSignIn_ReturnAddressStaysInTheApp(t *testing.T) {
	h := newHarness(t)
	tenant := uuid.New()
	h.insertTenant(t, tenant, "SSO Org", "sso-org", false)
	idp := newFakeIdP(t)
	idp.emailVerified = true
	h.saveSSO(t, tenant, settingsFor(idp, "s3cret"))
	handler, _ := h.webHandler(t)
	for _, hostile := range []string{"https://evil.example/x", "//evil.example", `/\evil.example`, "/\t/evil.example",
		`/./\evil.example`, `/a/../\evil.example`, `/#/../\evil.example`} {
		rec := browserSignIn(t, handler, idp, url.Values{
			"idp": {"primary"}, "tenant_id": {tenant.String()}, "return_to": {hostile},
		})
		if got := rec.Header().Get("Location"); got != "/" {
			t.Errorf("return_to %q: Location = %q, want /; %d %s", hostile, got, rec.Code, rec.Body.String())
		}
	}
}

func TestAnyConfigured(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	tenant := uuid.New()
	h.insertTenant(t, tenant, "SSO Org", "sso-org", false)
	if _, err := h.admin.Exec(ctx, `DELETE FROM oidc_idp_configs`); err != nil {
		t.Fatal(err)
	}
	if found, err := idpconfig.AnyConfigured(ctx, h.admin); err != nil || found {
		t.Fatalf("no config: %v, %v", found, err)
	}
	h.saveSSO(t, tenant, settingsFor(newFakeIdP(t), "s3cret"))
	if found, err := idpconfig.AnyConfigured(ctx, h.admin); err != nil || !found {
		t.Fatalf("saved config: %v, %v", found, err)
	}
}
