//go:build integration

// #3530: the super admin list shows the grants that ended. Both causes are
// written by the handlers that end a grant.
package adminusers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/adminsuperadmins"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/tenancymw"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

func superAdminsRouter3530(tenant, actor uuid.UUID, super bool) http.Handler {
	h := adminsuperadmins.New(appPool).SetAuthPool(adminPool)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := jwtmw.WithClaimsForTest(req.Context(), &jwt.AtlasClaims{
				RegisteredClaims: jwt.RegisteredClaims{Subject: actor.String()},
				CurrentTenantID:  tenant,
				AvailableTenants: []uuid.UUID{tenant},
				SuperAdmin:       super,
			})
			ctx = authctx.WithCredential(ctx, credstore.Credential{
				ID: "jwt:test", TenantID: tenant.String(), UserID: actor.String(), IsAdmin: true,
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Use(tenancymw.Middleware)
	r.Get("/v1/admin/super-admins", h.List)
	r.Delete("/v1/admin/super-admins/{user_id}", h.Demote)
	return r
}

func TestEndedGrants_BothCausesListedForSuperAdminsOnly_3530(t *testing.T) {
	skipIfNoAdminPool(t)
	isolateSuperAdmins(t)
	reader := seedTenant478(t, "test-3530-reader")
	other := seedTenant478(t, "test-3530-hidden-organisation")
	super := member3288(t, reader, "viewer")
	seedSuperAdmin(t, super)
	demoted := member3288(t, reader, "viewer")
	seedSuperAdmin(t, demoted)
	// Both the holder and the admin who removes them are in an organisation
	// the reading super admin is not working in.
	otherAdmin := member3288(t, other, "admin")
	removed := member3288(t, other, "viewer")
	seedSuperAdmin(t, removed)

	list := superAdminsRouter3530(reader, super, true)
	if rr := doJSON(t, list, http.MethodDelete, "/v1/admin/super-admins/"+demoted.String(), nil); rr.Code != http.StatusNoContent {
		t.Fatalf("demote = %d %s, want 204", rr.Code, rr.Body)
	}
	if rr := doJSON(t, newTenantAdminRouter478(t, other, otherAdmin), http.MethodPost,
		"/v1/admin/users/revoke", revokeBody(removed, other, true)); rr.Code != http.StatusOK {
		t.Fatalf("remove = %d %s, want 200", rr.Code, rr.Body)
	}

	rr := doJSON(t, list, http.MethodGet, "/v1/admin/super-admins", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list = %d %s, want 200", rr.Code, rr.Body)
	}
	var out struct {
		Ended []map[string]any `json:"ended"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byUser := map[string]map[string]any{}
	for _, e := range out.Ended {
		byUser[e["user_id"].(string)] = e
	}
	for id, cause := range map[uuid.UUID]string{demoted: "demoted", removed: "membership_removed"} {
		e, ok := byUser[id.String()]
		if !ok {
			t.Fatalf("ended grant of %s not listed: %s", id, rr.Body)
		}
		if e["cause"] != cause {
			t.Errorf("cause = %v, want %s", e["cause"], cause)
		}
		if e["display_name"] != "Last Admin Member" || e["ended_at"] == nil {
			t.Errorf("row = %v, want the name and the time", e)
		}
	}

	var email string
	if err := adminPool.QueryRow(context.Background(),
		`SELECT email FROM users WHERE id = $1`, removed).Scan(&email); err != nil {
		t.Fatalf("read email: %v", err)
	}
	for what, secret := range map[string]string{
		"the other organisation's id":   other.String(),
		"the other organisation's name": "hidden-organisation",
		"the removing admin":            otherAdmin.String(),
		"the removed person's email":    email,
	} {
		if strings.Contains(rr.Body.String(), secret) {
			t.Errorf("response carries %s: %s", what, rr.Body)
		}
	}

	// A tenant admin who is not a super_admin, and the former holder, get
	// neither list.
	for _, caller := range []uuid.UUID{otherAdmin, demoted} {
		rr := doJSON(t, superAdminsRouter3530(reader, caller, false), http.MethodGet, "/v1/admin/super-admins", nil)
		if rr.Code != http.StatusForbidden || strings.Contains(rr.Body.String(), "ended") {
			t.Errorf("non super_admin list = %d %s, want 403 with no list", rr.Code, rr.Body)
		}
	}
}
