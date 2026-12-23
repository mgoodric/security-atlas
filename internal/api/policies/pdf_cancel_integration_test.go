//go:build integration

package policies_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/policies"
	"github.com/mgoodric/security-atlas/internal/pdfrender/pdfrendertest"
	"github.com/mgoodric/security-atlas/internal/policy"
	"github.com/mgoodric/security-atlas/internal/tenancy"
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
	pdfrendertest.AssertCancelStopsRender(t, s.server.Config.Handler, req)
}

// A tab closed before the policy was read is not a fault either.
func TestPolicyPDF_CancelledBeforeReadIsNotAnError(t *testing.T) {
	s := setup(t)
	id := createDraftPolicy(t, s, "Cancelled Early", "1", []string{"everyone"})
	ctx, err := tenancy.WithTenant(context.Background(), s.tenant)
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	ctx = authctx.WithCredential(ctx, credstore.Credential{TenantID: s.tenant})
	route := chi.NewRouteContext()
	route.URLParams.Add("id", id)
	ctx, cancel := context.WithCancel(context.WithValue(ctx, chi.RouteCtxKey, route))
	cancel()

	w := httptest.NewRecorder()
	policies.New(policy.NewStore(s.app)).PDF(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/policies/"+id+"/pdf", nil))
	if w.Code != httperr.StatusClientClosedRequest {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, httperr.StatusClientClosedRequest, w.Body.String())
	}
}
