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

// #3304: an id that resolves to no questionnaire is still a 404.
func TestExportPDF_MissingQuestionnaireIs404(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	env := testServer(t, app, freshTenant(t, admin))

	for _, id := range []string{"00000000-0000-0000-0000-000000000001", "not-a-uuid"} {
		resp, buf := exportPDF(t, env, id)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("export of %q = %d, want 404; body=%s", id, resp.StatusCode, buf)
		}
	}
}
