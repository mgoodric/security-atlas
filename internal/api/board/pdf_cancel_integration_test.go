//go:build integration

package board_test

import (
	"net/http"
	"testing"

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
	pdfrendertest.AssertCancelStopsRender(t, req)
}
