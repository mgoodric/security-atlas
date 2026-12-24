//go:build integration

// Changing who has access, or how people sign in, takes a web sign-in:
// otherwise a command-line login could make itself one.
package api_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

var accountWrites = []struct{ method, path, body string }{
	{http.MethodPost, "/v1/admin/users/invites", `{"display_name":"N","email":"n@example.invalid","role":"viewer"}`},
	{http.MethodPost, "/v1/admin/users/invites/" + uuid.Nil.String() + "/reissue", `{}`},
	{http.MethodPut, "/v1/admin/users/invites/settings", `{"enabled":true}`},
	{http.MethodPost, "/v1/admin/users/" + uuid.Nil.String() + "/password-reset", `{}`},
	{http.MethodPatch, "/v1/admin/sso", `{}`},
	{http.MethodDelete, "/v1/admin/sso", ``},
	{http.MethodPost, "/v1/admin/scim-credentials", `{}`},
	{http.MethodPost, "/v1/admin/super-admins", `{}`},
	{http.MethodDelete, "/v1/admin/super-admins/" + uuid.Nil.String(), ``},
	{http.MethodPut, "/v1/admin/users/" + uuid.Nil.String() + "/module-access", `{"modules":null}`},
	{http.MethodPost, "/v1/audit-periods/" + uuid.Nil.String() + "/auditors", `{}`},
	{http.MethodDelete, "/v1/audit-periods/" + uuid.Nil.String() + "/auditors/" + uuid.Nil.String(), ``},
	{http.MethodPost, "/v1/admin/users/assign", `{}`},
	{http.MethodPost, "/v1/admin/users/revoke", `{}`},
	{http.MethodPatch, "/v1/admin/users/" + uuid.Nil.String() + "/roles", `{}`},
	{http.MethodPost, "/v1/admin/group-role-mappings", `{}`},
	{http.MethodDelete, "/v1/admin/group-role-mappings/" + uuid.Nil.String(), ``},
	{http.MethodPut, "/v1/admin/llm-routing", `{}`},
	{http.MethodDelete, "/v1/me/sessions", ``},
	{http.MethodDelete, "/v1/me/sessions/unknown", ``},
}

// Machine keys and the recovery route stay open to a command-line login: the
// recovery route is how an operator locked out of the web app gets back in.
var openToCommandLine = []struct{ method, path, body string }{
	{http.MethodPost, "/v1/admin/credentials", `{}`},
	{http.MethodPost, "/v1/admin/credentials/key_" + uuid.Nil.String() + "/rotate", `{}`},
	{http.MethodPost, "/v1/admin/install/reset-bootstrap", `{}`},
	{http.MethodDelete, "/v1/admin/llm-routing", ``},
}

func TestMachineKeysAndRecoveryNeedNoWebSignIn(t *testing.T) {
	e := newEnv3230(t)
	token := e.device(t)
	for _, w := range openToCommandLine {
		if _, out := e.call(t, w.method, w.path, token, "application/json", w.body); out["code"] == "web_sign_in_required" {
			t.Errorf("%s %s refused: %v", w.method, w.path, out)
		}
	}
}

func TestAccountWritesNeedAWebSignIn(t *testing.T) {
	e := newEnv3230(t)
	for name, token := range map[string]string{
		"command-line login":                  e.device(t),
		"command-line login, tenant switched": e.switchTenant(t, e.device(t)),
	} {
		for _, w := range accountWrites {
			status, out := e.call(t, w.method, w.path, token, "application/json", w.body)
			if status != http.StatusForbidden || out["code"] != "web_sign_in_required" {
				t.Errorf("%s: %s %s = %d %v; want 403 web_sign_in_required", name, w.method, w.path, status, out)
			}
		}
	}
	for _, w := range accountWrites {
		if w.method == http.MethodDelete && w.path == "/v1/me/sessions" {
			continue // ends the other sign-ins above; covered on its own
		}
		if _, out := e.call(t, w.method, w.path, e.web, "application/json", w.body); out["code"] == "web_sign_in_required" {
			t.Errorf("web sign-in: %s %s refused: %v", w.method, w.path, out)
		}
	}
}
