package main

import (
	"strings"
	"testing"
)

func TestUploadRoleHint(t *testing.T) {
	resetControlsAuth(t)
	forbidden := []byte(`{"error":"forbidden"}`)
	if got := uploadRoleHint(403, forbidden); got != "" {
		t.Errorf("without --client-id: hint = %q, want none", got)
	}
	controlsAuth.clientID, controlsAuth.useOAuth = "example-client", true
	if got := uploadRoleHint(403, forbidden); !strings.Contains(got, "oauth grant-role example-client admin") {
		t.Errorf("hint = %q", got)
	}
	for _, other := range []string{`{"error":"tenant_unbound"}`, "not json"} {
		if got := uploadRoleHint(403, []byte(other)); got != "" {
			t.Errorf("%s: hint = %q, want none", other, got)
		}
	}
	if got := uploadRoleHint(400, forbidden); got != "" {
		t.Errorf("HTTP 400: hint = %q, want none", got)
	}
}
