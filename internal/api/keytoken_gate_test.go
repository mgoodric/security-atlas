package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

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

// The route walk sees only what routeWalkServer mounts, so a route behind a
// dependency it leaves unwired would be declared nowhere (#3268). The same
// declarations are therefore held against docs/openapi.yaml, which the
// openapi-drift check keeps level with the registrations in the source. SCIM
// is the exception: the spec does not carry it.
func TestKeyTokenDeclarationsMatchOpenAPI(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	// The two files may name a path parameter differently.
	param := regexp.MustCompile(`\{[^}]*\}`)
	key := func(method, path string) string { return method + " " + param.ReplaceAllString(path, "{}") }

	declared := map[string]string{}
	for _, line := range readGolden(t, "keytoken_writes.golden") {
		_, route, _ := strings.Cut(line, " ")
		method, path, _ := strings.Cut(strings.TrimSpace(route), " ")
		if !strings.HasPrefix(path, "/scim/") {
			declared[key(method, path)] = method + " " + path
		}
	}
	specified := map[string]bool{}
	for path, ops := range spec.Paths {
		for op := range ops {
			switch method := strings.ToUpper(op); method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				specified[key(method, path)] = true
				if _, ok := declared[key(method, path)]; !ok {
					t.Errorf("%s %s: in openapi.yaml; declare it in testdata/keytoken_writes.golden and mount it in routeWalkServer", method, path)
				}
			}
		}
	}
	for k, route := range declared {
		if !specified[k] {
			t.Errorf("%s: declared but not in openapi.yaml", route)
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
