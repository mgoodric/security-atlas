//go:build integration

package questionnaires_test

import (
	"net/http"
	"testing"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/pdfrender/pdfrendertest"
)

// Not parallel: CHROME_DEBUG_URL and the default limiter are process-wide.
func TestExportPDF_CancelledRequestStopsRender(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	env := testServer(t, app, freshTenant(t, admin))
	_, body := doJSON(t, env, http.MethodPost, "/v1/questionnaires",
		map[string]any{"name": "cancel test"})
	id, _ := body["id"].(string)

	req, err := http.NewRequest(http.MethodPost, env.server.URL+"/v1/questionnaires/"+id+"/export-pdf", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.bearer)
	pdfrendertest.AssertCancelStopsRender(t, env.server.Config.Handler, req)
}
