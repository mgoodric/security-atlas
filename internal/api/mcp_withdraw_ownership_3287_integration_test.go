//go:build integration

// #3287: a proposal filed with a token exchanged from an API key, or with a
// tenant-switched token, belongs to the person, not to the token. A raw API
// key is not accepted on /v1, so exchange is how a key files.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"net/http"
	"testing"
)

func TestWithdrawOwnership3287_FollowsThePersonAcrossTokens(t *testing.T) {
	e := newEnv3230(t)
	withdraw := func(token, id string) (int, map[string]any) {
		return e.call(t, http.MethodPost, "/v1/mcp/write-proposals/"+id+"/withdraw", token, "application/json", "")
	}
	_, stranger := e.person(t, e.tenant, "grc_engineer")
	_, raw := e.issue(t, e.web, `{"ttl_seconds":3600,"roles":["grc_engineer"]}`)
	if status, out := e.call(t, http.MethodPost, "/v1/mcp/write-proposals", raw, "application/json",
		`{"tool_name":"create_risk","tool_input":{"title":"t","category":"operational"},"ai_model_name":"m","ai_model_version":"v"}`); status != http.StatusUnauthorized {
		t.Fatalf("file with a raw API key = %d %v; want 401", status, out)
	}
	key, switched := e.keyToken(t, "grc_engineer"), e.switchTenant(t, e.web)

	for name, tc := range map[string]struct{ filer, withdrawer string }{
		"filed with a key, withdrawn signed in":        {key, e.web},
		"filed signed in, withdrawn with a key":        {e.web, key},
		"filed with a key, withdrawn with another key": {key, e.keyToken(t, "grc_engineer")},
		"filed switched, withdrawn with a key":         {switched, key},
		"filed signed in, withdrawn switched":          {e.web, switched},
	} {
		id := e.file(t, tc.filer)
		if status, out := withdraw(stranger, id); status != http.StatusForbidden {
			t.Errorf("%s: another person withdraws = %d %v; want 403", name, status, out)
		}
		if status, out := withdraw(tc.withdrawer, id); status != http.StatusOK || e.state(t, id) != "withdrawn" {
			t.Errorf("%s: withdraw = %d %v; want 200", name, status, out)
		}
	}
}
