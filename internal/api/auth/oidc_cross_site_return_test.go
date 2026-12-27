package auth_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
)

// #3519: a sign-in another site starts goes to the sign-in page, which keeps
// the way back only when it is this install's own /oauth/authorize.
func TestOIDCLogin_CrossSiteKeepsOnlyTheAuthorizeWayBack(t *testing.T) {
	const way = "/oauth/authorize?client_id=c&state=s"
	handler := authapi.New(nil, nil, nil, false, nil)
	for name, tc := range map[string]struct{ returnTo, from string }{
		"authorize":              {way, way},
		"none":                   {"", ""},
		"another page":           {"/dashboard", ""},
		"no query":               {"/oauth/authorize", ""},
		"longer path":            {"/oauth/authorizex?a=1", ""},
		"below it":               {"/oauth/authorize/../x?a=1", ""},
		"encoded path":           {"/oauth%2Fauthorize?a=1", ""},
		"encoded letter":         {"/oauth/%61uthorize?a=1", ""},
		"absolute":               {"https://evil.example/oauth/authorize?a=1", ""},
		"scheme-relative":        {"//evil.example/oauth/authorize?a=1", ""},
		"backslash":              {`/\evil.example/oauth/authorize?a=1`, ""},
		"backslash in query":     {`/oauth/authorize?a=\`, ""},
		"control character":      {"/oauth/authorize?a=\r\n", ""},
		"tab before the slash":   {"/\t/evil.example?a=1", ""},
		"script scheme":          {"javascript:alert(1)", ""},
		"dot segment to host":    {"/.//evil.example", ""},
		"query holds a full URL": {way + "&redirect_uri=https://app.example/cb", way + "&redirect_uri=https://app.example/cb"},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet,
				"/auth/oidc/login?"+url.Values{"return_to": {tc.returnTo}}.Encode(), nil)
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			rec := httptest.NewRecorder()
			handler.OIDCLogin(rec, req)

			loc, err := url.Parse(rec.Header().Get("Location"))
			if err != nil {
				t.Fatalf("Location: %v", err)
			}
			if rec.Code != http.StatusFound || loc.Host != "" || loc.Path != "/login" {
				t.Fatalf("= %d %s; want 302 /login", rec.Code, loc)
			}
			if got := loc.Query().Get("from"); got != tc.from {
				t.Fatalf("from = %q; want %q", got, tc.from)
			}
		})
	}
}

// #3519: the way back follows the organisation the sign-in form sent. Without
// a wired AS the flow is refused, and the refusal shows the path it kept.
func TestOIDCLogin_TheWayBackFollowsTheFormsTenant(t *testing.T) {
	const (
		a   = "00000000-0000-0000-0000-00000000000a"
		b   = "00000000-0000-0000-0000-00000000000b"
		way = "/oauth/authorize?client_id=c&tenant_id=" + a
	)
	handler := authapi.New(nil, nil, nil, false, nil)
	for name, tc := range map[string]struct {
		form url.Values
		from string
	}{
		"changed":   {url.Values{"tenant_id": {b}}, "/oauth/authorize?client_id=c&tenant_id=" + b},
		"cleared":   {url.Values{"tenant_id": {""}}, "/oauth/authorize?client_id=c"},
		"unchanged": {url.Values{"tenant_id": {a}}, way},
		// #3524: authorize refuses these after sign-in, so they are dropped.
		"not a UUID": {url.Values{"tenant_id": {"acme"}}, "/oauth/authorize?client_id=c"},
		"nil UUID":   {url.Values{"tenant_id": {"00000000-0000-0000-0000-000000000000"}}, "/oauth/authorize?client_id=c"},
		"no field":   {url.Values{}, way},
	} {
		t.Run(name, func(t *testing.T) {
			tc.form.Set("return_to", way)
			req := httptest.NewRequest(http.MethodGet, "/auth/oidc/login?"+tc.form.Encode(), nil)
			req.Header.Set("Accept", "text/html")
			rec := httptest.NewRecorder()
			handler.OIDCLogin(rec, req)

			loc, err := url.Parse(rec.Header().Get("Location"))
			if err != nil || loc.Path != "/login" {
				t.Fatalf("Location = %q", rec.Header().Get("Location"))
			}
			if got := loc.Query().Get("from"); got != tc.from {
				t.Fatalf("from = %q; want %q", got, tc.from)
			}
		})
	}
}
