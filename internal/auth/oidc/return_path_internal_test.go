package oidc

import (
	"strings"
	"testing"
)

// The vectors of web/lib/safe-redirect.test.ts; this side falls back to "/".
func TestSafeReturnPath(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"/dashboard", "/approvals?tab=open&q=a%20b", "/oauth/authorize?state=x#f", "/"} {
		if got := SafeReturnPath(ok); got != ok {
			t.Errorf("SafeReturnPath(%q) = %q, want it kept", ok, got)
		}
	}
	for _, bad := range []string{
		"", "dashboard", "https://evil.example", "//evil.example", `/\evil.example`,
		"javascript:alert(1)", "data:text/html,x", "/\t/evil.example", "/\n/evil.example",
		"/a\x7f", "/.//evil.example", `/./\evil.example`, `/a/../\evil.example`, `/#/../\evil.example`, "/a/..//evil.example", "/%2e//evil.example",
		"/" + strings.Repeat("a", maxReturnPathLen),
	} {
		if got := SafeReturnPath(bad); got != "/" {
			t.Errorf("SafeReturnPath(%q) = %q, want /", bad, got)
		}
	}
}
