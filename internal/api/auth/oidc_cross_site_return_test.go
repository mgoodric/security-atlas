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
