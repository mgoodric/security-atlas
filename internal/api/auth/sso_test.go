package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/mgoodric/security-atlas/internal/auth/oidc"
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

func TestSSOAvailable_WithoutProbeIsFalse(t *testing.T) {
	t.Parallel()
	h := New((*oidc.Authenticator)(nil), nil, nil, false, nil)
	if ok, err := h.SSOAvailable(t.Context()); ok || err != nil {
		t.Errorf("SSOAvailable = %v, %v", ok, err)
	}
}
