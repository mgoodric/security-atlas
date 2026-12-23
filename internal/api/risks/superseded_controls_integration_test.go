//go:build integration

// Issue #3254: GET /v1/risks/{id} names the linked controls a new version has
// replaced, and the current version, until the link moves to it.

package risks_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestGetRisk_SupersededControls(t *testing.T) {
	env := newControlLinkEnv(t)
	id := env.newRisk(t)
	v1, v2, v3 := seedControl(t, env.admin, env.tenant), seedControl(t, env.admin, env.tenant), seedControl(t, env.admin, env.tenant)
	env.link(t, id, v1, http.StatusOK)

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := env.admin.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	superseded := func() []any {
		t.Helper()
		code, body := env.do(t, http.MethodGet, "/v1/risks/"+id, env.ownerJWT, nil)
		if code != http.StatusOK {
			t.Fatalf("get risk: %d %v", code, body)
		}
		got, _ := body["risk"].(map[string]any)["superseded_controls"].([]any)
		return got
	}
	if got := superseded(); len(got) != 0 {
		t.Fatalf("active link listed as superseded: %v", got)
	}

	// A chain v1 -> v2 -> v3 of one bundle: the head is v3, not v2.
	var bundle string
	if err := env.admin.QueryRow(context.Background(),
		`SELECT bundle_id FROM controls WHERE id = $1`, v1).Scan(&bundle); err != nil {
		t.Fatalf("bundle id: %v", err)
	}
	for _, s := range []struct{ old, next uuid.UUID }{{v1, v2}, {v2, v3}} {
		exec(`UPDATE controls SET superseded_by = $1 WHERE id = $2`, s.next, s.old)
		exec(`UPDATE controls SET bundle_id = $1 WHERE id = $2`, bundle, s.next)
	}

	got := superseded()
	if len(got) != 1 {
		t.Fatalf("superseded = %v, want one", got)
	}
	row := got[0].(map[string]any)
	if row["control_id"] != v1.String() || row["current_control_id"] != v3.String() || row["title"] == "" {
		t.Fatalf("row = %v, want %s -> %s with a title", row, v1, v3)
	}

	exec(`UPDATE risk_control_links SET control_id = $1 WHERE tenant_id = $2 AND control_id = $3`, v3, env.tenant, v1)
	if got := superseded(); len(got) != 0 {
		t.Fatalf("superseded after the link moved = %v, want none", got)
	}
}
