//go:build integration

// #3519: a signed-out browser at /oauth/authorize is sent to the sign-in page
// with the way back, and after a password sign-in the same request gets a
// code that redeems, all through the production router. The SSO half is in
// web/e2e/authorize-signin.spec.ts.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/sessions"
)

// browser3519 is a navigation to path, with the session cookie when there is
// one, and the redirect it is answered with.
func (e *env3230) browser3519(t *testing.T, path string, session *http.Cookie) *url.URL {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.url+path, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Accept", "text/html")
	// An app on another site starts the flow.
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if session != nil {
		req.AddCookie(session)
	}
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("GET = %d; want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("Location: %v", err)
	}
	return loc
}

// passwordSignIn3519 answers the status and the session cookie, if any.
func (e *env3230) passwordSignIn3519(t *testing.T, tenantID, password string) (int, *http.Cookie) {
	t.Helper()
	resp, err := http.Post(e.url+"/auth/local/login", "application/json", strings.NewReader(
		`{"tenant_id":"`+tenantID+`","email":"`+email3230+`","password":"`+password+`"}`))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	for _, c := range resp.Cookies() {
		if c.Name == sessions.CookieName {
			return resp.StatusCode, c
		}
	}
	return resp.StatusCode, nil
}

// signedOut3519 asserts that request, made without a usable session, goes to
// the sign-in page, and returns the way back it carries.
func (e *env3230) signedOut3519(t *testing.T, request url.Values, session *http.Cookie) *url.URL {
	t.Helper()
	loc := e.browser3519(t, "/oauth/authorize?"+request.Encode(), session)
	if loc.Host != "" || loc.Path != "/login" {
		t.Fatalf("authorize redirected to %s%s; want the sign-in page", loc.Host, loc.Path)
	}
	back, err := url.Parse(loc.Query().Get("from"))
	if err != nil || back.Host != "" || back.Path != "/oauth/authorize" {
		t.Fatalf("from is not this install's authorize (path %q, %v)", back.Path, err)
	}
	for name, want := range request {
		if got := back.Query().Get(name); got != want[0] {
			t.Errorf("way back %s = %q; want %q", name, got, want[0])
		}
	}
	if got := back.Query().Get("tenant_id"); got != e.tenant {
		t.Errorf("way back tenant_id = %q; want the request's tenant", got)
	}
	return back
}

func request3519(clientID, tenantID, verifier string) url.Values {
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect3230},
		"state": {"s3519&x=y z"}, "code_challenge": {challenge3230(verifier)}, "code_challenge_method": {"S256"},
	}
	if tenantID != "" {
		q.Set("tenant_id", tenantID)
	}
	return q
}

func TestAuthorize_SignedOutSignsInAndGetsACode(t *testing.T) {
	e := newEnv3230(t)
	unbound := e.unboundClient3359(t)
	for name, tc := range map[string]struct{ clientID, tenantID string }{
		"multi-tenant, tenant_id named":   {unbound, e.tenant},
		"multi-tenant, client's tenant":   {e.clientID, ""},
		"single-tenant, tenant_id absent": {unbound, ""},
	} {
		t.Run(name, func(t *testing.T) {
			verifier := uuid.NewString() + uuid.NewString()
			back := e.signedOut3519(t, request3519(tc.clientID, tc.tenantID, verifier), nil)

			tenant := back.Query().Get("tenant_id")
			if status, c := e.passwordSignIn3519(t, tenant, uuid.NewString()); status != http.StatusUnauthorized || c != nil {
				t.Fatalf("wrong password = %d; want 401 and no session", status)
			}
			status, session := e.passwordSignIn3519(t, tenant, password3230)
			if status != http.StatusOK || session == nil {
				t.Fatalf("sign-in = %d; want 200 with a session", status)
			}

			loc := e.browser3519(t, back.String(), session)
			code := loc.Query().Get("code")
			if loc.Host != "web.example" || code == "" || loc.Query().Get("state") != "s3519&x=y z" {
				t.Fatalf("authorize redirected to %s%s; want the client with a code", loc.Host, loc.Path)
			}
			token := e.grant(t, url.Values{
				"grant_type": {"authorization_code"}, "code": {code},
				"code_verifier": {verifier}, "redirect_uri": {redirect3230}, "client_id": {tc.clientID},
			})
			if status, _ := e.call(t, http.MethodGet, "/v1/me", token, "", ""); status != http.StatusOK {
				t.Errorf("GET /v1/me = %d; want 200", status)
			}
		})
	}
}

func TestAuthorize_ExpiredSignInGoesToTheSignInPage(t *testing.T) {
	e := newEnv3230(t)
	if _, err := e.admin.Exec(context.Background(),
		`UPDATE sessions SET expires_at = now() - interval '1 minute' WHERE tenant_id = $1`, e.tenant); err != nil {
		t.Fatalf("expire: %v", err)
	}
	verifier := uuid.NewString() + uuid.NewString()
	back := e.signedOut3519(t, request3519(e.clientID, "", verifier), e.session)

	_, session := e.passwordSignIn3519(t, e.tenant, password3230)
	if session == nil {
		t.Fatal("no session")
	}
	if e.browser3519(t, back.String(), session).Query().Get("code") == "" {
		t.Fatal("no code after signing in again")
	}
}

// A client bound to a tenant cannot be taken to another by changing the
// organisation on the sign-in page: it gets a refusal, not a loop.
func TestAuthorize_BoundClientInAnotherTenantIsRefused(t *testing.T) {
	e := newEnv3230(t)
	q := request3519(e.clientID, uuid.NewString(), uuid.NewString()+uuid.NewString())
	req, err := http.NewRequest(http.MethodGet, e.url+"/oauth/authorize?"+q.Encode(), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("authorize = %d; want 400", resp.StatusCode)
	}
}

// What came back is checked again from scratch.
func TestAuthorize_WayBackIsValidatedAgain(t *testing.T) {
	e := newEnv3230(t)
	q := request3519(e.clientID, "", uuid.NewString()+uuid.NewString())
	q.Set("redirect_uri", "https://unregistered.example/cb")
	req, err := http.NewRequest(http.MethodGet, e.url+"/oauth/authorize?"+q.Encode(), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.AddCookie(e.session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("authorize = %d; want 400", resp.StatusCode)
	}
}
