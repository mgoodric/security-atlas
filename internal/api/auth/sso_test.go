package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	oauthapi "github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/oidc"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
)

// A browser is sent to the sign-in page with the fixed message; an API client
// keeps the JSON answer. The IdP's error text is in neither.
func TestOIDCCallback_IdPRefusal(t *testing.T) {
	t.Parallel()
	h := New(nil, nil, nil, false, nil)
	const path = "/auth/oidc/callback?error=access_denied&error_description=%3Cb%3Eleak&state=s"

	browser := httptest.NewRequest(http.MethodGet, path, nil)
	browser.Header.Set("Accept", "text/html,application/xhtml+xml")
	rec := httptest.NewRecorder()
	h.OIDCCallback(rec, browser)
	want := "/login?error=" + url.QueryEscape(ErrMsgSSORefused)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != want {
		t.Errorf("browser: %d Location %q, want 302 %q", rec.Code, rec.Header().Get("Location"), want)
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Error("browser: the flow cookies must still be cleared")
	}

	rec = httptest.NewRecorder()
	h.OIDCCallback(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if body := `{"error":"` + ErrMsgSSORefused + `"}` + "\n"; rec.Code != http.StatusUnauthorized || rec.Body.String() != body {
		t.Errorf("API client: %d %q, want 401 %q", rec.Code, rec.Body.String(), body)
	}
}

func TestOIDCLogin_CrossSiteGoesToTheSignInPage(t *testing.T) {
	t.Parallel()
	h := New(nil, nil, nil, false, nil)
	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/login?idp=primary", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	h.OIDCLogin(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Errorf("%d Location %q, want 302 /login", rec.Code, rec.Header().Get("Location"))
	}
	if c := rec.Result().Cookies(); len(c) != 0 {
		t.Errorf("a cross-site start set cookies: %v", c)
	}
}

// Without the AS no web token can be minted, so a browser is told before it
// goes to the IdP.
func TestOIDCLogin_NoWebTokenIsAFixedRefusal(t *testing.T) {
	t.Parallel()
	h := New(nil, nil, nil, false, nil)
	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/login?idp=primary&return_to=/approvals", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	h.OIDCLogin(rec, req)
	want := "/login?" + url.Values{"error": {ErrMsgSSOConfigUnusable}, "from": {"/approvals"}}.Encode()
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != want {
		t.Errorf("%d Location %q, want 302 %q", rec.Code, rec.Header().Get("Location"), want)
	}
}

// After FlowCookieMaxAge the browser holds none of the flow cookies, the
// tenant and return cookies included.
func TestOIDCCallback_ExpiredFlowSaysStartAgain(t *testing.T) {
	t.Parallel()
	h := New(nil, nil, nil, false, &LocalASConfig{
		Signer: tokensign.New(nil), Resolver: oauthapi.NewDBUserResolver(nil),
	})
	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=x&state=y", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	h.OIDCCallback(rec, req)
	want := "/login?error=" + url.QueryEscape(ErrMsgStateMismatch)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != want {
		t.Errorf("%d Location %q, want 302 %q", rec.Code, rec.Header().Get("Location"), want)
	}
}

func TestForBrowser_RedirectCarriesNoBody(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	forBrowser(rec, req, "/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/approvals", http.StatusFound)
	})
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/approvals" || rec.Body.Len() != 0 {
		t.Errorf("%d Location %q body %q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
}

func TestSetWebTokenCookie_Secure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		secureCookies bool
		proto         string
		want          bool
	}{{false, "", false}, {true, "", true}, {false, "https", true}} {
		h := New(nil, nil, nil, tc.secureCookies, nil)
		req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback", nil)
		req.Header.Set("X-Forwarded-Proto", tc.proto)
		rec := httptest.NewRecorder()
		h.setWebTokenCookie(rec, req, "t")
		c := rec.Result().Cookies()
		if len(c) != 1 || c[0].Secure != tc.want {
			t.Errorf("secureCookies=%t proto=%q: %+v", tc.secureCookies, tc.proto, c)
		}
	}
}

func TestSSOAvailable_WithoutProbeIsFalse(t *testing.T) {
	t.Parallel()
	h := New((*oidc.Authenticator)(nil), nil, nil, false, nil)
	if ok, err := h.SSOAvailable(t.Context()); ok || err != nil {
		t.Errorf("SSOAvailable = %v, %v", ok, err)
	}
}
