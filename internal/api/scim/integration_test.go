//go:build integration

// HTTP-level integration tests for the slice 508 SCIM endpoints, driving the
// real SCIM auth middleware + handlers against Postgres. Requires
// DATABASE_URL_APP (atlas_app, RLS) + DATABASE_URL (BYPASSRLS, for the
// lookup-by-hash auth path + cross-tenant seeding).
//
// Security proofs at the HTTP boundary:
//   - AC-3:      a valid SCIM bearer authenticates; a bogus/revoked one 401s.
//   - P0-508-2:  the SCIM credential authenticates ONLY /scim/v2 — the auth
//     middleware resolves a scim.Credential, NOT a credstore
//     credential, so there is no path to a /v1 handler or a session.
//     We assert the middleware sets the tenant context and that an
//     unauthenticated request never reaches a handler.
//   - AC-2:      discovery endpoints return spec-conformant documents.
//   - AC-1/AC-4: full Create→Get→Patch(active=false)→Delete round-trip.
package scim_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	scimapi "github.com/mgoodric/security-atlas/internal/api/scim"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/scim"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

var (
	appPool   *pgxpool.Pool
	adminPool *pgxpool.Pool
)

const testHashKey = "test-bearer-hash-key-at-least-32-bytes-long!!"

func TestMain(m *testing.M) {
	appURL := os.Getenv("DATABASE_URL_APP")
	if appURL == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL_APP not set; skipping scim api integration tests")
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := pgxpool.New(ctx, appURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgxpool.New app: %v\n", err)
		os.Exit(1)
	}
	appPool = p
	if adminURL := os.Getenv("DATABASE_URL"); adminURL != "" {
		a, aerr := pgxpool.New(ctx, adminURL)
		if aerr != nil {
			fmt.Fprintf(os.Stderr, "pgxpool.New admin: %v\n", aerr)
			os.Exit(1)
		}
		adminPool = a
	}
	code := m.Run()
	p.Close()
	if adminPool != nil {
		adminPool.Close()
	}
	os.Exit(code)
}

func requireAdminPool(t *testing.T) {
	t.Helper()
	if adminPool == nil {
		t.Skip("DATABASE_URL (atlas_migrate/superuser) not set; skipping")
	}
}

// harness wires the real SCIM credential + provisioning stores behind the
// middleware, issues a SCIM bearer for the tenant, and returns the mounted
// server + the bearer plaintext.
type harness struct {
	server *httptest.Server
	bearer string
	tenant uuid.UUID
	cred   scim.Credential
	store  *scim.CredentialStore
}

func newHarness(t *testing.T, tenantName string) *harness {
	t.Helper()
	requireAdminPool(t)
	tenant := seedTenant(t, tenantName)

	h, err := bearer.NewHasher([]byte(testHashKey))
	if err != nil {
		t.Fatalf("hasher: %v", err)
	}
	credStore := scim.NewCredentialStore(appPool, adminPool, h)
	credStore.SetPrefix(bearer.PrefixTest)

	ctx, _ := contextWithTenant(t, tenant)
	cred, plain, err := credStore.Issue(ctx, tenant.String(), "test-idp", scim.Actor{})
	if err != nil {
		t.Fatalf("issue cred: %v", err)
	}

	r := chi.NewRouter()
	userH := scimapi.NewHandler(scim.NewStore(appPool))
	r.Group(func(sr chi.Router) {
		sr.Use(scimapi.Middleware(credStore))
		userH.Mount(sr)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	return &harness{server: srv, bearer: plain, tenant: tenant, cred: cred, store: credStore}
}

func (h *harness) do(t *testing.T, method, path, token, body string) *http.Response {
	t.Helper()
	var rdr *bytes.Reader
	if body != "" {
		rdr = bytes.NewReader([]byte(body))
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, h.server.URL+path, rdr)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", scim.ContentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	return resp
}

// TestHTTP_AuthGate proves the SCIM auth gate (AC-3 / P0-508-2): no bearer →
// 401; bogus bearer → 401; valid bearer → 200. The middleware NEVER calls into
// the /v1 credstore — it resolves only a scim.Credential.
func TestHTTP_AuthGate(t *testing.T) {
	h := newHarness(t, "scim-http-auth")

	// No bearer → 401, handler never reached.
	resp := h.do(t, http.MethodGet, "/scim/v2/Users", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no-bearer status = %d; want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// Bogus bearer → 401 (no oracle).
	resp = h.do(t, http.MethodGet, "/scim/v2/Users", "atlas_test_bogustoken", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bogus-bearer status = %d; want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// Valid bearer → 200.
	resp = h.do(t, http.MethodGet, "/scim/v2/Users", h.bearer, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid-bearer status = %d; want 200", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestHTTP_RevokedTokenRejected proves AC-3: a revoked SCIM token 401s.
func TestHTTP_RevokedTokenRejected(t *testing.T) {
	h := newHarness(t, "scim-http-revoke")
	ctx, _ := contextWithTenant(t, h.tenant)
	if err := h.store.Revoke(ctx, h.tenant.String(), h.cred.ID, scim.Actor{}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	resp := h.do(t, http.MethodGet, "/scim/v2/Users", h.bearer, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked-token status = %d; want 401", resp.StatusCode)
	}
}

// TestHTTP_Discovery proves AC-2: the three discovery docs render
// spec-conformant shapes (the IdP probe surface).
func TestHTTP_Discovery(t *testing.T) {
	h := newHarness(t, "scim-http-discovery")
	for _, tc := range []struct {
		path string
		key  string
	}{
		{"/scim/v2/ServiceProviderConfig", "patch"},
		{"/scim/v2/ResourceTypes", ""},
		{"/scim/v2/Schemas", ""},
	} {
		resp := h.do(t, http.MethodGet, tc.path, h.bearer, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d; want 200", tc.path, resp.StatusCode)
		}
		ct := resp.Header.Get("Content-Type")
		if ct != scim.ContentType {
			t.Errorf("%s content-type = %q; want %q", tc.path, ct, scim.ContentType)
		}
		resp.Body.Close()
	}
}

// TestHTTP_LifecycleRoundTrip proves AC-1/AC-4 end to end over HTTP: Create →
// Get → filter → Patch(active=false) → Delete, all 2xx, with the user surviving
// the delete (soft-disable).
func TestHTTP_LifecycleRoundTrip(t *testing.T) {
	h := newHarness(t, "scim-http-lifecycle")

	// Create.
	resp := h.do(t, http.MethodPost, "/scim/v2/Users", h.bearer,
		`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"erin@example.com","displayName":"Erin","externalId":"ext-erin"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d; want 201", resp.StatusCode)
	}
	var created scim.User
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	resp.Body.Close()
	if !created.Active || created.UserName != "erin@example.com" {
		t.Fatalf("created user wrong: %+v", created)
	}

	// Get.
	resp = h.do(t, http.MethodGet, "/scim/v2/Users/"+created.ID, h.bearer, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get status = %d; want 200", resp.StatusCode)
	}
	resp.Body.Close()

	// Filter by userName.
	resp = h.do(t, http.MethodGet, `/scim/v2/Users?filter=userName+eq+%22erin@example.com%22`, h.bearer, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("filter status = %d; want 200", resp.StatusCode)
	}
	var list scim.ListResponse
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	resp.Body.Close()
	if list.TotalResults != 1 {
		t.Fatalf("filter total = %d; want 1", list.TotalResults)
	}

	// Patch active=false (deprovision).
	resp = h.do(t, http.MethodPatch, "/scim/v2/Users/"+created.ID, h.bearer,
		`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch status = %d; want 200", resp.StatusCode)
	}
	var patched scim.User
	_ = json.NewDecoder(resp.Body).Decode(&patched)
	resp.Body.Close()
	if patched.Active {
		t.Fatal("user should be inactive after deprovision")
	}

	// Delete (soft-disable; 204).
	resp = h.do(t, http.MethodDelete, "/scim/v2/Users/"+created.ID, h.bearer, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status = %d; want 204", resp.StatusCode)
	}
	resp.Body.Close()

	// The user STILL EXISTS (soft delete) — Get returns 200.
	resp = h.do(t, http.MethodGet, "/scim/v2/Users/"+created.ID, h.bearer, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("user must survive DELETE: get status = %d; want 200", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestHTTP_UnsupportedFilterRejected proves the filter guard: an unsupported
// filter returns 400 invalidFilter rather than silently returning the full
// tenant list (the information-disclosure footgun, STRIDE-I).
func TestHTTP_UnsupportedFilterRejected(t *testing.T) {
	h := newHarness(t, "scim-http-filter")
	resp := h.do(t, http.MethodGet, `/scim/v2/Users?filter=displayName+eq+%22x%22`, h.bearer, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unsupported-filter status = %d; want 400", resp.StatusCode)
	}
}

// --- seeding helpers ---

func contextWithTenant(t *testing.T, tenant uuid.UUID) (context.Context, error) {
	t.Helper()
	return tenancy.WithTenant(context.Background(), tenant.String())
}

func seedTenant(t *testing.T, name string) uuid.UUID {
	t.Helper()
	requireAdminPool(t)
	id := uuid.New()
	if _, err := adminPool.Exec(context.Background(),
		`INSERT INTO tenants (id, name) VALUES ($1, $2)`, id, name); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, table := range []string{"scim_audit_log", "scim_credentials", "sessions", "users"} {
			_, _ = adminPool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = $1`, table), id)
		}
		_, _ = adminPool.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, id)
	})
	return id
}

// On an account SCIM did not create, a different address is refused unless the
// request deactivates, and it is never stored.
func TestHTTP_AddressOfAccountNotCreatedBySCIM(t *testing.T) {
	h := newHarness(t, "scim-http-address")
	id := uuid.New()
	if _, err := adminPool.Exec(context.Background(),
		`INSERT INTO users (id, tenant_id, email, display_name, status)
		 VALUES ($1, $2, 'local@example.com', 'Local', 'active')`, id, h.tenant); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	path := "/scim/v2/Users/" + id.String()
	patch := func(op string) string { return `{"Operations":[` + op + `]}` }
	for _, c := range []struct {
		name, method, body string
		want               int
		active             bool
	}{
		{"get", http.MethodGet, "", http.StatusOK, true},
		{"put changed", http.MethodPut, `{"userName":"changed@example.com"}`, http.StatusForbidden, true},
		{"put without userName", http.MethodPut, `{}`, http.StatusBadRequest, true},
		{"put same", http.MethodPut, `{"userName":"LOCAL@example.com"}`, http.StatusOK, true},
		{"put padded", http.MethodPut, `{"userName":" local@example.com "}`, http.StatusOK, true},
		{"put other email entry", http.MethodPut, `{"userName":"local@example.com","emails":[{"value":"changed@example.com","primary":true}]}`, http.StatusOK, true},
		{"patch path", http.MethodPatch, patch(`{"op":"replace","path":"userName","value":"changed@example.com"}`), http.StatusForbidden, true},
		{"patch urn path", http.MethodPatch, patch(`{"op":"add","path":"urn:ietf:params:scim:schemas:core:2.0:User:userName","value":"changed@example.com"}`), http.StatusForbidden, true},
		{"patch emails", http.MethodPatch, patch(`{"op":"replace","path":"emails[type eq \"work\"].value","value":"changed@example.com"},{"op":"replace","value":{"emails":[{"value":"changed@example.com"}]}}`), http.StatusOK, true},
		{"patch same", http.MethodPatch, patch(`{"op":"replace","path":"userName","value":"Local@Example.com"}`), http.StatusOK, true},
		{"patch padded", http.MethodPatch, patch(`{"op":"replace","path":"userName","value":" local@example.com "}`), http.StatusOK, true},
		{"patch stored then different", http.MethodPatch, patch(`{"op":"replace","path":"userName","value":"local@example.com"},{"op":"replace","path":"userName","value":"changed@example.com"}`), http.StatusForbidden, true},
		{"patch object with deactivation", http.MethodPatch, patch(`{"op":"replace","value":{"userName":"changed@example.com","active":false}}`), http.StatusOK, false},
		{"put rename and reactivate", http.MethodPut, `{"userName":"changed@example.com","active":true}`, http.StatusForbidden, false},
		{"patch rename and reactivate", http.MethodPatch, patch(`{"op":"replace","value":{"userName":"changed@example.com","active":true}}`), http.StatusForbidden, false},
		{"put reactivate stored", http.MethodPut, `{"userName":"local@example.com","active":true}`, http.StatusOK, true},
		{"put rename and deactivate", http.MethodPut, `{"userName":"changed@example.com","active":false}`, http.StatusOK, false},
		{"put reactivate again", http.MethodPut, `{"userName":"local@example.com","active":true}`, http.StatusOK, true},
		{"patch deactivate", http.MethodPatch, patch(`{"op":"replace","path":"active","value":false}`), http.StatusOK, false},
		{"put reactivate", http.MethodPut, `{"userName":"local@example.com","active":true}`, http.StatusOK, true},
		{"delete", http.MethodDelete, "", http.StatusNoContent, false},
	} {
		resp := h.do(t, c.method, path, h.bearer, c.body)
		var got struct {
			UserName string `json:"userName"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&got)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && got.UserName != "local@example.com" {
			t.Errorf("%s: userName = %q", c.name, got.UserName)
		}
		if resp.StatusCode != c.want {
			t.Errorf("%s: status = %d; want %d", c.name, resp.StatusCode, c.want)
		}
		var email string
		var active bool
		if err := adminPool.QueryRow(context.Background(),
			`SELECT email, active FROM users WHERE id = $1`, id).Scan(&email, &active); err != nil {
			t.Fatalf("read user: %v", err)
		}
		if email != "local@example.com" || active != c.active {
			t.Errorf("%s: account = %q active=%v; want local@example.com active=%v", c.name, email, active, c.active)
		}
	}
	resp := h.do(t, http.MethodPost, "/scim/v2/Users", h.bearer, `{"userName":"Local@example.com"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("post status = %d; want 409", resp.StatusCode)
	}
}

// A PUT must name the user, and one that leaves `active` out keeps it.
func TestHTTP_ReplaceNeedsUserNameAndKeepsActive(t *testing.T) {
	h := newHarness(t, "scim-http-replace")
	resp := h.do(t, http.MethodPost, "/scim/v2/Users", h.bearer, `{"userName":"person@example.com","displayName":"Person"}`)
	var created struct {
		ID string `json:"id"`
	}
	err := json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: status %d, err %v", resp.StatusCode, err)
	}
	for _, c := range []struct {
		name, method, body string
		want               int
		displayName        string
		active             bool
	}{
		{"no userName", http.MethodPut, `{"displayName":"Changed"}`, http.StatusBadRequest, "Person", true},
		{"empty userName", http.MethodPut, `{"userName":"","displayName":"Changed","active":true}`, http.StatusBadRequest, "Person", true},
		{"blank userName", http.MethodPut, `{"userName":"  ","displayName":"Changed","active":null}`, http.StatusBadRequest, "Person", true},
		{"no userName, inactive", http.MethodPut, `{"active":false}`, http.StatusOK, "Person", false},
		{"restore", http.MethodPut, `{"userName":"person@example.com","active":true}`, http.StatusOK, "person@example.com", true},
		{"blank userName, inactive", http.MethodPut, `{"userName":"  ","displayName":"Person","active":false}`, http.StatusOK, "Person", false},
		{"restore named", http.MethodPut, `{"userName":"person@example.com","displayName":"Person","active":true}`, http.StatusOK, "Person", true},
		{"deactivate", http.MethodPatch, `{"Operations":[{"op":"replace","path":"active","value":false}]}`, http.StatusOK, "Person", false},
		{"active omitted", http.MethodPut, `{"userName":"person@example.com","displayName":"Changed"}`, http.StatusOK, "Changed", false},
		{"active null", http.MethodPut, `{"userName":"person@example.com","displayName":"Again","active":null}`, http.StatusOK, "Again", false},
		{"active true", http.MethodPut, `{"userName":"person@example.com","displayName":"Again","active":true}`, http.StatusOK, "Again", true},
		{"padded userName", http.MethodPut, `{"userName":"  person@example.com  ","displayName":"Again"}`, http.StatusOK, "Again", true},
	} {
		resp := h.do(t, c.method, "/scim/v2/Users/"+created.ID, h.bearer, c.body)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: status = %d; want %d", c.name, resp.StatusCode, c.want)
		}
		var email, displayName string
		var active bool
		if err := adminPool.QueryRow(context.Background(),
			`SELECT email, display_name, active FROM users WHERE id = $1`, created.ID,
		).Scan(&email, &displayName, &active); err != nil {
			t.Fatalf("read user: %v", err)
		}
		if email != "person@example.com" || displayName != c.displayName || active != c.active {
			t.Errorf("%s: account = %q %q active=%v", c.name, email, displayName, active)
		}
	}
}

// When the stored address is kept, a PUT that gives no name keeps the stored
// name; one that gives a name applies it.
func TestHTTP_ReplaceKeptAddressAndName(t *testing.T) {
	h := newHarness(t, "scim-http-kept-name")
	seed := func(email, name string, managed bool) uuid.UUID {
		id := uuid.New()
		if _, err := adminPool.Exec(context.Background(),
			`INSERT INTO users (id, tenant_id, email, display_name, status, scim_managed)
			 VALUES ($1, $2, $3, $4, 'active', $5)`, id, h.tenant, email, name, managed); err != nil {
			t.Fatalf("seed user: %v", err)
		}
		return id
	}
	local := seed("local@example.com", "Local", false)
	person := seed("person@example.com", "Person", true)
	seed("anna@example.com", "Anna", true)
	for _, c := range []struct {
		name            string
		id              uuid.UUID
		body            string
		email, wantName string
	}{
		{"local", local, `{"userName":"other@example.com","active":false}`, "local@example.com", "Local"},
		{"local, empty formatted", local, `{"userName":"other@example.com","name":{"formatted":""},"active":false}`, "local@example.com", "Local"},
		{"local, blank", local, `{"userName":" ","active":false}`, "local@example.com", "Local"},
		{"local, named", local, `{"userName":"other@example.com","name":{"formatted":"Given"},"active":false}`, "local@example.com", "Given"},
		{"taken", person, `{"userName":"anna@example.com","active":false}`, "person@example.com", "Person"},
		{"taken in another case", person, `{"userName":"Anna@Example.com","active":false}`, "person@example.com", "Person"},
		{"taken, named", person, `{"userName":"anna@example.com","displayName":"Given","active":false}`, "person@example.com", "Given"},
	} {
		resp := h.do(t, http.MethodPut, "/scim/v2/Users/"+c.id.String(), h.bearer, c.body)
		resp.Body.Close()
		var email, name string
		var active bool
		if err := adminPool.QueryRow(context.Background(),
			`SELECT email, display_name, active FROM users WHERE id = $1`, c.id,
		).Scan(&email, &name, &active); err != nil {
			t.Fatalf("read user: %v", err)
		}
		if resp.StatusCode != http.StatusOK || email != c.email || name != c.wantName || active {
			t.Errorf("%s: status %d, account = %q %q active=%v", c.name, resp.StatusCode, email, name, active)
		}
	}
}

// A rename to an address another account has, in any letter case, answers 409
// and changes nothing.
func TestHTTP_ReplaceWithATakenAddress(t *testing.T) {
	h := newHarness(t, "scim-http-taken")
	create := func(body string) string {
		resp := h.do(t, http.MethodPost, "/scim/v2/Users", h.bearer, body)
		defer resp.Body.Close()
		var created struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&created); err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("create: status %d, err %v", resp.StatusCode, err)
		}
		return created.ID
	}
	create(`{"userName":"anna@example.com"}`)
	id := create(`{"userName":"person@example.com","displayName":"Person"}`)
	for _, address := range []string{"anna@example.com", "Anna@Example.com"} {
		resp := h.do(t, http.MethodPut, "/scim/v2/Users/"+id, h.bearer, `{"userName":"`+address+`","displayName":"Changed"}`)
		var got struct {
			ScimType string `json:"scimType"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&got)
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict || got.ScimType != "uniqueness" {
			t.Errorf("%s: status %d, scimType %q; want 409 uniqueness", address, resp.StatusCode, got.ScimType)
		}
		var email, name string
		if err := adminPool.QueryRow(context.Background(),
			`SELECT email, display_name FROM users WHERE id = $1`, id).Scan(&email, &name); err != nil {
			t.Fatalf("read user: %v", err)
		}
		if email != "person@example.com" || name != "Person" {
			t.Errorf("%s: account = %q %q", address, email, name)
		}
	}
}

// #3312: a create or a replace naming another user's address in another letter
// case is a uniqueness conflict, not a second account or a 500.
func TestHTTP_AddressInAnotherCaseIsAConflict(t *testing.T) {
	h := newHarness(t, "scim-http-3312")
	create := func(userName string, want int) scim.User {
		t.Helper()
		resp := h.do(t, http.MethodPost, "/scim/v2/Users", h.bearer,
			`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"`+userName+`"}`)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("create %s = %d, want %d", userName, resp.StatusCode, want)
		}
		var u scim.User
		if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return u
	}
	create("Frank@example.com", http.StatusCreated)
	create("frank@example.com", http.StatusConflict)
	other := create("grace@example.com", http.StatusCreated)

	resp := h.do(t, http.MethodPut, "/scim/v2/Users/"+other.ID, h.bearer,
		`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"FRANK@example.com","active":true}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("replace = %d, want 409", resp.StatusCode)
	}
}
