package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

func TestRefuseKeyTokenMinting(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	key := &jwt.AtlasClaims{APIKey: &jwt.APIKeyClaim{ID: "key_1"}}
	for name, c := range map[string]struct {
		claims       *jwt.AtlasClaims
		method, path string
		want         int
	}{
		"key token mints":         {key, http.MethodPost, "/v1/admin/credentials", http.StatusForbidden},
		"key token approves":      {key, http.MethodPost, "/oauth/device_authorization/approve", http.StatusForbidden},
		"key token reads":         {key, http.MethodGet, "/v1/admin/credentials", http.StatusOK},
		"key token writes a risk": {key, http.MethodPost, "/v1/risks", http.StatusOK},
		"session mints":           {&jwt.AtlasClaims{}, http.MethodPost, "/v1/admin/credentials", http.StatusOK},
		"no claims":               {nil, http.MethodPost, "/v1/admin/credentials", http.StatusOK},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		if c.claims != nil {
			req = req.WithContext(jwtmw.WithClaimsForTest(req.Context(), c.claims))
		}
		w := httptest.NewRecorder()
		refuseKeyTokenMinting(ok).ServeHTTP(w, req)
		if w.Code != c.want {
			t.Errorf("%s: %d; want %d", name, w.Code, c.want)
		}
	}
}

// Every /v1/admin write says whether a key-derived token may make it (true:
// refused). A new route fails here until it is declared. Refuse one that
// hands out a secret or changes who can sign in or what they may do.
func TestKeyTokenGateDeclaresEveryAdminWrite(t *testing.T) {
	declared := map[string]bool{
		"DELETE /v1/admin/group-role-mappings/{id}":                       true,
		"DELETE /v1/admin/llm-routing":                                    false,
		"DELETE /v1/admin/scim-credentials/{id}":                          true,
		"DELETE /v1/admin/sso":                                            true,
		"DELETE /v1/admin/super-admins/{user_id}":                         true,
		"PATCH /v1/admin/features/{key}":                                  false,
		"PATCH /v1/admin/sso":                                             true,
		"PATCH /v1/admin/users/{id}/roles":                                true,
		"POST /v1/admin/authz-bundle/reload":                              false,
		"POST /v1/admin/credentials":                                      true,
		"POST /v1/admin/credentials/{id}/revoke":                          true,
		"POST /v1/admin/credentials/{id}/rotate":                          true,
		"POST /v1/admin/crosswalk-edge-remap-proposals/approve-unchanged": false,
		"POST /v1/admin/crosswalk-edge-remap-proposals/{id}/approve":      false,
		"POST /v1/admin/crosswalk-edge-remap-proposals/{id}/keep-legacy":  false,
		"POST /v1/admin/crosswalk-edge-remap-proposals/{id}/reject":       false,
		"POST /v1/admin/crosswalk-edges/{id}/tier":                        false,
		"POST /v1/admin/demo/seed":                                        false,
		"POST /v1/admin/demo/teardown":                                    false,
		"POST /v1/admin/framework-versions/migrations/{id}/decision":      false,
		"POST /v1/admin/framework-versions/migrations:suggest":            false,
		"POST /v1/admin/framework-versions/{id}/promote":                  false,
		"POST /v1/admin/framework-versions/{id}/revert":                   false,
		"POST /v1/admin/group-role-mappings":                              true,
		"POST /v1/admin/install/reset-bootstrap":                          true,
		"POST /v1/admin/policies/import":                                  false,
		"POST /v1/admin/scim-credentials":                                 true,
		"POST /v1/admin/sso/preflight":                                    true,
		"POST /v1/admin/super-admins":                                     true,
		"POST /v1/admin/tenants":                                          true,
		"POST /v1/admin/users/assign":                                     true,
		"POST /v1/admin/users/invites":                                    true,
		"POST /v1/admin/users/invites/{id}/cancel":                        true,
		"POST /v1/admin/users/invites/{id}/reissue":                       true,
		"POST /v1/admin/users/revoke":                                     true,
		"PUT /v1/admin/llm-routing":                                       false,
		"PUT /v1/admin/users/invites/settings":                            true,
		"PUT /v1/admin/users/{id}/module-access":                          true,
	}
	t.Setenv("ATLAS_TEST_MODE", "1")
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	key := &jwt.AtlasClaims{APIKey: &jwt.APIKeyClaim{ID: "key_1"}}
	seen := map[string]bool{}
	for _, route := range walkRoutes(t, routeWalkServer(t)) {
		method, path, _ := strings.Cut(route, " ")
		if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions ||
			!strings.HasPrefix(path, "/v1/admin/") {
			continue
		}
		seen[route] = true
		refused, ok2 := declared[route]
		if !ok2 {
			t.Errorf("%s: declare whether a key-derived token may make this write", route)
			continue
		}
		req := httptest.NewRequest(method, path, nil)
		req = req.WithContext(jwtmw.WithClaimsForTest(req.Context(), key))
		w := httptest.NewRecorder()
		refuseKeyTokenMinting(ok).ServeHTTP(w, req)
		if got := w.Code == http.StatusForbidden; got != refused {
			t.Errorf("%s: gate refuses = %v; declared %v", route, got, refused)
		}
	}
	for route := range declared {
		if !seen[route] {
			t.Errorf("%s: declared but no such route", route)
		}
	}
}
