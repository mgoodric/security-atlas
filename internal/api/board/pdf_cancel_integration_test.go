//go:build integration

package board_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	apiboard "github.com/mgoodric/security-atlas/internal/api/board"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	board "github.com/mgoodric/security-atlas/internal/board"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/pdfrender/pdfrendertest"
)

// Not parallel: CHROME_DEBUG_URL and the default limiter are process-wide.
func TestPackPDF_CancelledRequestStopsRender(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	env := testServer(t, app, freshPackTenant(t, admin))
	packID := generateDraftPack(t, env, "2026-03-31")

	req, err := http.NewRequest(http.MethodGet, env.server.URL+"/v1/board-packs/"+packID+"/pdf", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.bearer)
	pdfrendertest.AssertCancelStopsRender(t, env.server.Config.Handler, req)
}

// A tab closed before the pack was read is not a fault either.
func TestPackPDF_CancelledBeforeReadIsNotAnError(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshPackTenant(t, admin)
	id := generateDraftPack(t, testServer(t, app, tenant), "2026-03-31")

	route := chi.NewRouteContext()
	route.URLParams.Add("id", id)
	ctx, cancel := context.WithCancel(context.WithValue(ctxFor(t, tenant), chi.RouteCtxKey, route))
	cancel()

	w := httptest.NewRecorder()
	apiboard.NewPack(nil, board.NewPackStore(app)).PDF(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/board-packs/"+id+"/pdf", nil))
	if w.Code != httperr.StatusClientClosedRequest {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, httperr.StatusClientClosedRequest, w.Body.String())
	}
}

// Not parallel, for the same reason.
func TestBriefPDF_CancelledRequestStopsRender(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	env := testServer(t, app, freshTenant(t, admin))
	resp, body := doJSON(t, env, http.MethodPost, "/v1/board-briefs",
		map[string]string{"period_end": "2026-04-30"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("generate brief = %d; body=%v", resp.StatusCode, body)
	}
	id, _ := body["id"].(string)

	req, err := http.NewRequest(http.MethodGet, env.server.URL+"/v1/board-briefs/"+id+"/pdf", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.bearer)
	pdfrendertest.AssertCancelStopsRender(t, env.server.Config.Handler, req)
}
