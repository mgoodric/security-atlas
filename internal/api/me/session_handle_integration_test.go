//go:build integration

// The session ID is the atlas_session cookie value. A token of the user must
// not be able to read it back and replay it.
package me_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestSessionsNeverExposeTheCookieValue(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenantID, userID := seedTenantAndUser(t, admin, "handle@example.com", "Handle")
	secret := seedSession(t, admin, tenantID, userID)
	env := testServerForUser(t, app, tenantID, userID, false)

	resp, body := do(t, env, http.MethodGet, "/v1/me/sessions", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list = %d %v", resp.StatusCode, body)
	}
	wire, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), secret) || strings.Contains(string(wire), secret[len(secret)-4:]) {
		t.Errorf("list shows the cookie value or its end: %s", wire)
	}
	rows, _ := body["sessions"].([]any)
	if len(rows) != 1 {
		t.Fatalf("sessions = %v, want 1", body)
	}
	handle, _ := rows[0].(map[string]any)["id"].(string)

	if resp, body := do(t, env, http.MethodDelete, "/v1/me/sessions/"+handle, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke by listed id = %d %v", resp.StatusCode, body)
	}
	var revoked bool
	if err := admin.QueryRow(context.Background(),
		`SELECT revoked_at IS NOT NULL FROM sessions WHERE id = $1`, secret).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("session revoked = %v, %v; want true", revoked, err)
	}

	var logged string
	if err := admin.QueryRow(context.Background(),
		`SELECT coalesce(string_agg(row_to_json(l)::text, ' '), '') FROM me_audit_log l WHERE tenant_id = $1`,
		tenantID).Scan(&logged); err != nil {
		t.Fatalf("audit log: %v", err)
	}
	if logged == "" || strings.Contains(logged, secret) {
		t.Errorf("audit log is empty or holds the cookie value: %s", logged)
	}
}
