//go:build integration

// #3210: GET /v1/tenants/{id} returns the caller's own tenant, so Settings
// can show the stored Allow self-approval value. Same gates as PATCH.

package tenants_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func getTenant(t *testing.T, h http.Handler, id uuid.UUID) (int, map[string]any) {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/tenants/"+id.String(), nil))
	out := map[string]any{}
	_ = json.NewDecoder(rr.Body).Decode(&out)
	tenant, _ := out["tenant"].(map[string]any)
	return rr.Code, tenant
}

func TestGetTenant3210_AdminReadsStoredValue(t *testing.T) {
	tenantID := seedTenant(t, "Read Co "+uuid.NewString()[:8])
	h := newRoleRouter(t, tenantID, []string{"admin"}, []string{"admin"})

	code, tenant := getTenant(t, h, tenantID)
	if code != http.StatusOK || tenant["allow_self_approval"] != false {
		t.Fatalf("before: status %d tenant=%v, want 200 and false", code, tenant)
	}
	res, body := patch(t, h, "/v1/tenants/"+tenantID.String(), map[string]any{"allow_self_approval": true})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("patch: status %d body=%v", res.StatusCode, body)
	}
	code, tenant = getTenant(t, h, tenantID)
	if code != http.StatusOK || tenant["allow_self_approval"] != true {
		t.Fatalf("after: status %d tenant=%v, want 200 and true", code, tenant)
	}
}

func TestGetTenant3210_Refusals(t *testing.T) {
	own := seedTenant(t, "Own Read Org "+uuid.NewString()[:8])
	other := seedTenant(t, "Other Read Org "+uuid.NewString()[:8])

	viewer := newRoleRouter(t, own, []string{"viewer"}, []string{"viewer"})
	if code, tenant := getTenant(t, viewer, own); code != http.StatusForbidden || tenant != nil {
		t.Errorf("viewer: status %d tenant=%v, want 403 and none", code, tenant)
	}
	admin := newRoleRouter(t, own, []string{"admin"}, []string{"admin"})
	if code, tenant := getTenant(t, admin, other); code != http.StatusForbidden || tenant != nil {
		t.Errorf("cross-tenant: status %d tenant=%v, want 403 and none", code, tenant)
	}
}
