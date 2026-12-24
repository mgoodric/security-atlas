package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Routes whose web sign-in check is in the handler rather than in
// requireWebSignIn. The handler's own tests cover the refusal.
var webSignInInHandler = map[string]bool{
	"POST /oauth/device_authorization/approve": true,
}

// Every privileged write route says in testdata/websignin_writes.golden whether
// it takes a web sign-in ("web") or is open to a command-line login ("open"),
// and why. Privileged means: under /v1/admin/, refused to a key-derived token
// (keytoken_writes.golden, which every write route is held to), or refused by
// this gate. A new one fails here until it is classified.
func TestWebSignInDeclaresEveryPrivilegedWrite(t *testing.T) {
	t.Parallel()
	privileged, exists := map[string]bool{}, map[string]bool{}
	for _, line := range readGolden(t, "keytoken_writes.golden") {
		verdict, route, _ := strings.Cut(line, " ")
		route = strings.TrimSpace(route)
		method, path, _ := strings.Cut(route, " ")
		exists[route] = true
		if verdict == "refuse" || verdict == "refuse+web" || strings.HasPrefix(path, "/v1/admin/") || webSignInRefusal(httptest.NewRequest(method, path, nil)) != "" {
			privileged[route] = true
		}
	}

	declared := map[string]bool{}
	for _, line := range readGolden(t, "websignin_writes.golden") {
		entry, reason, _ := strings.Cut(line, "#")
		fields := strings.Fields(entry)
		if len(fields) != 3 || (fields[0] != "web" && fields[0] != "open") || strings.TrimSpace(reason) == "" {
			t.Errorf("%q: want `web|open METHOD /path # reason`", line)
			continue
		}
		verdict, route := fields[0], fields[1]+" "+fields[2]
		if declared[route] {
			t.Errorf("%s: declared twice", route)
		}
		declared[route] = true
		if !exists[route] {
			t.Errorf("%s: declared but no such route", route)
		}
		gated := webSignInRefusal(httptest.NewRequest(fields[1], fields[2], nil)) != ""
		want := verdict == "web" && !webSignInInHandler[route]
		if gated != want {
			t.Errorf("%s: gate refuses = %v; declared %q", route, gated, verdict)
		}
	}
	for route := range privileged {
		if !declared[route] {
			t.Errorf("%s: classify it in testdata/websignin_writes.golden", route)
		}
	}
}

// Reading is never gated, whatever the path.
func TestWebSignInLeavesReadsOpen(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/admin/sso", "/v1/me/sessions", "/v1/audit-periods/x/auditors"} {
		if msg := webSignInRefusal(httptest.NewRequest(http.MethodGet, path, nil)); msg != "" {
			t.Errorf("GET %s refused: %s", path, msg)
		}
	}
}
