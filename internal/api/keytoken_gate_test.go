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
		"key token mints":             {key, http.MethodPost, "/v1/admin/credentials", http.StatusForbidden},
		"key token approves":          {key, http.MethodPost, "/oauth/device_authorization/approve", http.StatusForbidden},
		"key token reads":             {key, http.MethodGet, "/v1/admin/credentials", http.StatusOK},
		"key token sets password":     {key, http.MethodPost, "/v1/me/password", http.StatusForbidden},
		"key token issues reset":      {key, http.MethodPost, "/v1/admin/users/x/password-reset", http.StatusForbidden},
		"key token switches a module": {key, http.MethodPatch, "/v1/admin/features/x", http.StatusForbidden},
		"key token reads features":    {key, http.MethodGet, "/v1/admin/features", http.StatusOK},
		"key token sets import LLM":   {key, http.MethodPut, "/v1/controls/imports/settings", http.StatusForbidden},
		"key token reads import LLM":  {key, http.MethodGet, "/v1/controls/imports/settings", http.StatusOK},
		"key token imports controls":  {key, http.MethodPost, "/v1/controls/imports", http.StatusOK},
		"key token writes a risk":     {key, http.MethodPost, "/v1/risks", http.StatusOK},
		"session mints":               {&jwt.AtlasClaims{}, http.MethodPost, "/v1/admin/credentials", http.StatusOK},
		"no claims":                   {nil, http.MethodPost, "/v1/admin/credentials", http.StatusOK},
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

// Every write route says whether a key-derived token may make it, in
// testdata/keytoken_writes.golden. A new route fails here until it is added:
// "refuse" if it hands out a secret or changes who can sign in, what they may
// do or tenant policy (and then keytoken_gate.go must match it), else "allow".
func TestKeyTokenGateDeclaresEveryWrite(t *testing.T) {
	declared := map[string]bool{}
	for _, line := range readGolden(t, "keytoken_writes.golden") {
		verdict, route, _ := strings.Cut(line, " ")
		if verdict != "allow" && verdict != "refuse" {
			t.Fatalf("%q: want allow or refuse", line)
		}
		declared[strings.TrimSpace(route)] = verdict == "refuse"
	}
	t.Setenv("ATLAS_TEST_MODE", "1")
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	key := &jwt.AtlasClaims{APIKey: &jwt.APIKeyClaim{ID: "key_1"}}
	seen := map[string]bool{}
	for _, route := range walkRoutes(t, routeWalkServer(t)) {
		method, path, _ := strings.Cut(route, " ")
		if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
			continue
		}
		seen[route] = true
		refused, ok2 := declared[route]
		if !ok2 {
			t.Errorf("%s: declare it in testdata/keytoken_writes.golden", route)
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
