//go:build integration

package walkthroughs_test

import (
	"net/http"
	"testing"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/pdfrender/pdfrendertest"
)

// Not parallel: CHROME_DEBUG_URL and the default limiter are process-wide.
func TestExport_CancelledRequestStopsRender(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	id := seedWalkthrough(t, app, tenant, seedControl(t, admin, tenant))
	env := testServer(t, app, tenant)

	req, err := http.NewRequest(http.MethodGet, env.server.URL+exportPDFPath(id), nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.bearer)
	pdfrendertest.AssertCancelStopsRender(t, env.server.Config.Handler, req)
}
