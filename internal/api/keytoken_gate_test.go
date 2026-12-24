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

// approvalsOpenToKeys are the approvals a key may still make, on purpose
// (#3329 decisions log, "Deliberate limit").
var approvalsOpenToKeys = map[string]bool{
	"PATCH /v1/exceptions/{id}/approve":        true,
	"PATCH /v1/framework-scopes/{id}/approve":  true,
	"PATCH /v1/policies/{id}/approve":          true,
	"PATCH /v1/risks/{id}/acceptance/approve":  true,
	"POST /oauth/device_authorization/approve": true, // refused to keys above
}

// mappingWritesOpenToKeys are the writes under /v1/mapping-overlays a key may
// still make: they refuse a proposal and change no mapping.
var mappingWritesOpenToKeys = map[string]bool{
	"POST /v1/mapping-overlays/remap-proposals/{id}/reject":      true,
	"POST /v1/mapping-overlays/remap-proposals/{id}/keep-legacy": true,
}

// Every write route says whether a key-derived token may make it, in
// testdata/keytoken_writes.golden. A new route fails here until it is added:
// "refuse" if it hands out a secret or changes who can sign in, what they may
// do or tenant policy (and then keytoken_gate.go must match it); "web" if it
// approves something or changes a control mapping, which takes a web sign-in
// (and then websignin_gate.go must match it); "refuse+web" if both gates
// refuse it; else "allow".
func TestKeyTokenGateDeclaresEveryWrite(t *testing.T) {
	declared := map[string]string{}
	for _, line := range readGolden(t, "keytoken_writes.golden") {
		verdict, route, _ := strings.Cut(line, " ")
		if verdict != "allow" && verdict != "refuse" && verdict != "web" && verdict != "refuse+web" {
			t.Fatalf("%q: want allow, refuse, web or refuse+web", line)
		}
		declared[strings.TrimSpace(route)] = verdict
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
		verdict, ok2 := declared[route]
		if !ok2 {
			t.Errorf("%s: declare it in testdata/keytoken_writes.golden", route)
			continue
		}
		req := httptest.NewRequest(method, path, nil)
		req = req.WithContext(jwtmw.WithClaimsForTest(req.Context(), key))
		w := httptest.NewRecorder()
		refuseKeyTokenMinting(ok).ServeHTTP(w, req)
		if got := w.Code == http.StatusForbidden; got != (verdict == "refuse" || verdict == "refuse+web") {
			t.Errorf("%s: key gate refuses = %v; declared %s", route, got, verdict)
		}
		w = httptest.NewRecorder()
		requireWebSignIn(ok).ServeHTTP(w, req)
		webGated := verdict == "web" || verdict == "refuse+web"
		if got := w.Code == http.StatusForbidden; got != webGated {
			t.Errorf("%s: web sign-in gate refuses = %v; declared %s", route, got, verdict)
		}
		// These two checks go by name. A new approval or mapping write called
		// something else, outside /v1/mapping-overlays, still passes as
		// "allow": whoever declares it has to ask whether it is a person's call.
		if (strings.Contains(route, "approve") || strings.Contains(route, "confirm")) &&
			!webGated && !approvalsOpenToKeys[route] {
			t.Errorf("%s: an approval takes a web sign-in; declare it web, or add it to approvalsOpenToKeys and say why in the decisions log", route)
		}
		if strings.Contains(route, " /v1/mapping-overlays") && !webGated && !mappingWritesOpenToKeys[route] {
			t.Errorf("%s: a mapping write takes a web sign-in; declare it web, or add it to mappingWritesOpenToKeys and say why", route)
		}
	}
	for route := range declared {
		if !seen[route] {
			t.Errorf("%s: declared but no such route", route)
		}
	}
}

// The gate matches the path chi routes on, so an encoded slash in a parameter
// does not step around it, and a path the router would not serve is left to
// the router.
func TestWebSignInRoutesMatchAsTheRouterDoes(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]bool{
		"/v1/board-packs/a/sections/b/approve":               true,
		"/v1/board-packs/a%2Fb/sections/c/approve":           true,
		"/v1/controls/checklist/sections/a:approve":          true,
		"/v1/mapping-overlays":                               true,
		"/v1/mapping-overlays/a%2Fretire/retire":             true,
		"/v1/mcp/write-proposals/a/withdraw":                 false,
		"/v1/controls/imports/a/rows/b/reject":               false,
		"/v1/mapping-overlays/remap-proposals/a/keep-legacy": false,
		"/v1/controls/remap-proposals/a/b/approve":           false,
	} {
		if got := webSignInOnly(httptest.NewRequest(http.MethodPost, path, nil)); got != want {
			t.Errorf("%s: %v; want %v", path, got, want)
		}
	}
}
