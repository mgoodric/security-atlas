//go:build integration

// #3519: the way back to /oauth/authorize through an SSO sign-in that is
// refused once, or that took too long.
package auth_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSSOSignIn_AuthorizeWayBackSurvivesARefusal(t *testing.T) {
	h := newHarness(t)
	tenant, other := uuid.New(), uuid.New()
	h.insertTenant(t, tenant, "SSO Org", "sso-org", false)
	h.insertTenant(t, other, "Other Org", "other-org", false)
	idp := newFakeIdP(t)
	idp.emailVerified = true
	h.saveSSO(t, tenant, settingsFor(idp, "s3cret"))
	handler, _ := h.webHandler(t)
	h.insertUser(t, other, seedUser{subject: "someone-else", issuer: "https://other.example"})

	way := "/oauth/authorize?client_id=c&response_type=code&state=a+b&tenant_id=" + tenant.String()
	query := url.Values{"idp": {"primary"}, "tenant_id": {tenant.String()}, "return_to": {way}}

	login := httptest.NewRecorder()
	handler.OIDCLogin(login, httptest.NewRequest(http.MethodGet, "/auth/oidc/login?"+query.Encode(), nil))
	// The person cancels at the identity provider.
	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?error=access_denied", nil)
	req.Header.Set("Accept", "text/html")
	for _, c := range login.Result().Cookies() {
		req.AddCookie(c)
	}
	refused := httptest.NewRecorder()
	handler.OIDCCallback(refused, req)
	loc, err := url.Parse(refused.Header().Get("Location"))
	if err != nil || refused.Code != http.StatusFound || loc.Path != "/login" {
		t.Fatalf("refused = %d %s", refused.Code, refused.Header().Get("Location"))
	}
	if got := loc.Query().Get("from"); got != way {
		t.Fatalf("from = %q; want the authorize request", got)
	}

	// The second attempt, from that page, lands on it.
	query.Set("return_to", loc.Query().Get("from"))
	rec := browserSignIn(t, handler, idp, query)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != way {
		t.Fatalf("callback = %d Location %q", rec.Code, rec.Header().Get("Location"))
	}
}

// The return cookie expires with the other flow cookies, so a sign-in that
// took too long has no way back left: the person starts again from the app.
func TestSSOSignIn_AnExpiredFlowHasNoWayBack(t *testing.T) {
	h := newHarness(t)
	handler, _ := h.webHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=c&state=s", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	handler.OIDCCallback(rec, req)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusFound || loc.Path != "/login" {
		t.Fatalf("= %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if !strings.Contains(loc.Query().Get("error"), "took too long") || loc.Query().Has("from") {
		t.Fatalf("error/from = %q %q", loc.Query().Get("error"), loc.Query().Get("from"))
	}
}

func TestSSOSignIn_AuthorizeWayBackFollowsTheChosenTenant(t *testing.T) {
	h := newHarness(t)
	tenant, other := uuid.New(), uuid.New()
	h.insertTenant(t, tenant, "SSO Org", "sso-org", false)
	h.insertTenant(t, other, "Other Org", "other-org", false)
	idp := newFakeIdP(t)
	idp.emailVerified = true
	h.saveSSO(t, tenant, settingsFor(idp, "s3cret"))
	handler, _ := h.webHandler(t)
	h.insertUser(t, other, seedUser{subject: "someone-else", issuer: "https://other.example"})

	// The request named one organisation; the person entered another.
	way := "/oauth/authorize?client_id=c&tenant_id="
	rec := browserSignIn(t, handler, idp, url.Values{
		"idp": {"primary"}, "tenant_id": {tenant.String()}, "return_to": {way + other.String()},
	})
	if want := way + tenant.String(); rec.Code != http.StatusFound || rec.Header().Get("Location") != want {
		t.Fatalf("callback = %d Location %q; want %q", rec.Code, rec.Header().Get("Location"), want)
	}
}
