//go:build integration

package policies_test

import (
	"net/http"
	"testing"

	"github.com/mgoodric/security-atlas/internal/pdfrender/pdfrendertest"
)

// Not parallel: CHROME_DEBUG_URL and the default limiter are process-wide.
func TestPolicyPDF_CancelledRequestStopsRender(t *testing.T) {
	s := setup(t)
	id := createDraftPolicy(t, s, "Cancelled", "1", []string{"everyone"})
	req, err := http.NewRequest(http.MethodGet, s.server.URL+"/v1/policies/"+id+"/pdf", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+s.adminBear)
	pdfrendertest.AssertCancelStopsRender(t, req)
}
