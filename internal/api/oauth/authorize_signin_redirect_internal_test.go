package oauth

import (
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// #3519: the way back the sign-in page is given is only ever this install's
// own authorize request.
func TestDefaultLoginRedirect_OnlyCarriesAuthorize(t *testing.T) {
	tenant := uuid.New()
	for name, tc := range map[string]struct {
		returnTo string
		carried  bool
	}{
		"the request":                    {"/oauth/authorize?state=a", true},
		"host in the request is dropped": {"https://evil.example/oauth/authorize?state=a", true},
		"encoded values stay encoded":    {"/oauth/authorize?state=%5C%0d%0A%2F%2F", true},
		"too long to carry":              {"/oauth/authorize?state=" + strings.Repeat("a", 2100), false},
		"not a URL":                      {"/oauth/authorize?state=a\x7f", false},
	} {
		t.Run(name, func(t *testing.T) {
			loc, err := url.Parse(defaultLoginRedirect(tc.returnTo, tenant))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if loc.Host != "" || loc.Scheme != "" || loc.Path != "/login" {
				t.Fatalf("redirect to %s; want /login", loc)
			}
			from := loc.Query().Get("from")
			if !tc.carried {
				if from != "" {
					t.Fatalf("from = %q; want none", from)
				}
				return
			}
			if !IsAuthorizeReturn(from) {
				t.Fatalf("from = %q; want the authorize path", from)
			}
			back, err := url.Parse(from)
			if err != nil || back.Query().Get("tenant_id") != tenant.String() {
				t.Fatalf("from = %q; want tenant_id added", from)
			}
		})
	}
}

func TestDefaultLoginRedirect_KeepsTheRequestsTenant(t *testing.T) {
	named := uuid.NewString()
	loc, err := url.Parse(defaultLoginRedirect("/oauth/authorize?tenant_id="+named, uuid.New()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if want := "/oauth/authorize?tenant_id=" + named; loc.Query().Get("from") != want {
		t.Fatalf("from = %q; want %q", loc.Query().Get("from"), want)
	}
}
