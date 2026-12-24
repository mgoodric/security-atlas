//go:build integration

package board_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	boardapi "github.com/mgoodric/security-atlas/internal/api/board"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/board"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Load, edit, approve: the approval the page sends is for what it loaded.
func TestPackApprove_RefusesContentNotShown(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	env := testServer(t, app, freshPackTenant(t, admin))
	packID := generateDraftPack(t, env, "2026-03-31")
	approve := "/v1/board-packs/" + packID + "/sections/asks/approve"

	loaded := approveBody(t, env, packID, "asks")
	resp, _ := doJSON(t, env, http.MethodPost, approve, map[string]any{})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("no hash = %d, want 409", resp.StatusCode)
	}
	resp, _ = doJSON(t, env, http.MethodPost, approve, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("no body = %d, want 409", resp.StatusCode)
	}
	resp, saved := doJSON(t, env, http.MethodPut, "/v1/board-packs/"+packID+"/sections/asks",
		map[string]any{"override_text": "Invented later edit."})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("edit = %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, env, http.MethodPost, approve, loaded)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("edited after load = %d, want 409", resp.StatusCode)
	}
	if md, _ := saved["narrative_md"].(string); contains(md, "_Section approved._") || !contains(md, "_Section not approved._") {
		t.Errorf("draft narrative labels before approval: %q", md)
	}
	hashes, _ := saved["section_hashes"].(map[string]any)
	resp, body := doJSON(t, env, http.MethodPost, approve, map[string]any{"content_hash": hashes["asks"]})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve what was shown = %d (body: %v)", resp.StatusCode, body)
	}
	if md, _ := body["narrative_md"].(string); !contains(md, "_Section approved._") {
		t.Errorf("draft narrative does not label the approved section: %q", md)
	}
}

// A signed-in person is named by their user id on the audit row of a
// withdrawn approval, as they are on the approval.
func TestPackEdit_ResetNamesThePerson(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshPackTenant(t, admin)
	env := testServer(t, app, tenant)
	packID := generateDraftPack(t, env, "2026-03-31")

	resp, body := doJSON(t, env, http.MethodPost, "/v1/board-packs/"+packID+"/sections/asks/approve", approveBody(t, env, packID, "asks"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve = %d (body: %v)", resp.StatusCode, body)
	}

	user := uuid.NewString()
	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("tenant: %v", err)
	}
	ctx = authctx.WithCredential(ctx, credstore.Credential{
		ID: "jwt:" + uuid.NewString(), UserID: "user:" + user, TenantID: tenant, IsAdmin: true,
	})
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", packID)
	rctx.URLParams.Add("key", "asks")
	ctx = context.WithValue(ctx, chi.RouteCtxKey, rctx)
	w := httptest.NewRecorder()
	boardapi.NewPack(nil, board.NewPackStore(app)).UpdateSection(w, httptest.NewRequest(http.MethodPut, "/x",
		strings.NewReader(`{"override_text":"Invented later edit."}`)).WithContext(ctx))
	if w.Code != http.StatusOK {
		t.Fatalf("edit = %d %s", w.Code, w.Body)
	}
	var actor string
	if err := admin.QueryRow(context.Background(),
		`SELECT user_id FROM decision_audit_log WHERE tenant_id = $1 AND action = 'approval_reset'`,
		tenant).Scan(&actor); err != nil {
		t.Fatalf("audit row: %v", err)
	}
	if actor != user {
		t.Fatalf("actor = %q, want %q", actor, user)
	}
}
