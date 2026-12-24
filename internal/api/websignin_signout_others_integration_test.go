//go:build integration

// "Sign out other devices" ends the tokens those devices already hold, not
// only their session rows.
package api_test

import (
	"net/http"
	"testing"
)

func TestSignOutOtherDevicesEndsTheirTokens(t *testing.T) {
	e := newEnv3230(t)
	other := e.device(t)

	probe := func(token string) int {
		status, _ := e.call(t, http.MethodGet, "/v1/me/sessions", token, "application/json", "")
		return status
	}
	if got := probe(other); got != http.StatusOK {
		t.Fatalf("other device before = %d, want 200", got)
	}
	if status, out := e.call(t, http.MethodDelete, "/v1/me/sessions", e.web, "application/json", ""); status != http.StatusOK {
		t.Fatalf("sign out others = %d %v", status, out)
	}
	if got := probe(other); got != http.StatusUnauthorized {
		t.Errorf("other device after = %d, want 401", got)
	}
	if got := probe(e.web); got != http.StatusOK {
		t.Errorf("the caller's own token after = %d, want 200", got)
	}
}
