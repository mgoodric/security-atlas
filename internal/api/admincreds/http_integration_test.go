//go:build integration

// Integration tests for the slice 034 admin credentials HTTP API. They drive
// the handlers through httptest, requiring a real Postgres reachable via
// DATABASE_URL_APP. The DB-backed apikeystore.Store is wired with the test
// hash key.
package admincreds_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/admincreds"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/tenancymw"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const testHashKey = "atlas-slice-034-test-hash-key!!1"

var (
	appPool   *pgxpool.Pool
	adminPool *pgxpool.Pool
)

func TestMain(m *testing.M) {
	url := os.Getenv("DATABASE_URL_APP")
	if url == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL_APP not set; skipping admincreds HTTP integration tests")
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := pgxpool.New(ctx, url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgxpool.New(app): %v\n", err)
		os.Exit(1)
	}
	appPool = p
	if adminURL := os.Getenv("DATABASE_URL"); adminURL != "" {
		ap, err := pgxpool.New(ctx, adminURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pgxpool.New(admin): %v\n", err)
			os.Exit(1)
		}
		adminPool = ap
	}
	code := m.Run()
	p.Close()
	if adminPool != nil {
		adminPool.Close()
	}
	os.Exit(code)
}

func newHandler(t *testing.T, tenantID uuid.UUID) (*admincreds.Handler, *apikeystore.Store, http.Handler) {
	t.Helper()
	hasher, err := bearer.NewHasher([]byte(testHashKey))
	if err != nil {
		t.Fatalf("bearer.NewHasher: %v", err)
	}
	store := apikeystore.NewStore(appPool, adminPool, hasher, 7*24*time.Hour)
	store.SetPrefix(bearer.PrefixTest)
	h := admincreds.New(store)

	r := chi.NewRouter()
	// Inject an admin credential into every request so requireAdmin passes.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := authctx.WithCredential(req.Context(), credstore.Credential{
				ID:       "key_test_admin",
				TenantID: tenantID.String(),
				IsAdmin:  true,
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	// Mirror the production middleware stack: tenancymw derives the tenant
	// from the injected credential and seeds tenancy.WithTenant on the
	// request context, which the store's ApplyTenant requires (slice 033).
	// Without it every handler that opens a tenant-scoped tx fails with
	// "tenancy: no tenant in context" — the failure these never-CI-run
	// tests had latently carried since the slice-033 contract landed.
	r.Use(tenancymw.Middleware)
	r.Post("/v1/admin/credentials", h.Issue)
	r.Get("/v1/admin/credentials", h.List)
	r.Post("/v1/admin/credentials/{id}/rotate", h.Rotate)
	r.Post("/v1/admin/credentials/{id}/revoke", h.Revoke)
	return h, store, r
}

// === ISC-34: Issue returns 201 with bearer_token exactly once ===

func TestIssueReturnsBearerExactlyOnce(t *testing.T) {
	tenantID := uuid.New()
	_, _, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)

	// Slice 051: tenant_id is no longer accepted in the request body —
	// it derives from the calling credential set by newHandler.
	body, _ := json.Marshal(admincreds.IssueRequest{})
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("Issue: want 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp admincreds.IssueResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.BearerToken == "" {
		t.Fatalf("bearer_token missing in response")
	}
	if !strings.HasPrefix(resp.BearerToken, bearer.PrefixTest) {
		t.Fatalf("bearer_token prefix mismatch: %s", resp.BearerToken)
	}
	if resp.Last4 != resp.BearerToken[len(resp.BearerToken)-4:] {
		t.Fatalf("last4 does not match bearer suffix")
	}
}

// === ISC-35: List never includes bearer_token; filters to caller's tenant ===

func TestListExcludesBearerToken(t *testing.T) {
	tenantID := uuid.New()
	_, _, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)

	// Slice 051: tenant_id is no longer accepted in the Issue body nor in
	// the List query string — both derive from the calling credential.
	body, _ := json.Marshal(admincreds.IssueRequest{})
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("Issue: want 201, got %d", w.Code)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/v1/admin/credentials", nil)
	listW := httptest.NewRecorder()
	handler.ServeHTTP(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("List: want 200, got %d: %s", listW.Code, listW.Body.String())
	}
	if strings.Contains(listW.Body.String(), "bearer_token") {
		t.Fatalf("List response leaked bearer_token: %s", listW.Body.String())
	}
}

// === ISC-37: Revoke returns 204; subsequent Authenticate returns 401 ===

func TestRevokeInvalidates(t *testing.T) {
	tenantID := uuid.New()
	_, store, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)

	// Slice 051: tenant derives from the calling credential.
	body, _ := json.Marshal(admincreds.IssueRequest{})
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	var resp admincreds.IssueResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	rev := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/"+resp.ID+"/revoke", nil)
	revW := httptest.NewRecorder()
	handler.ServeHTTP(revW, rev)
	if revW.Code != http.StatusNoContent {
		t.Fatalf("Revoke: want 204, got %d: %s", revW.Code, revW.Body.String())
	}

	if _, err := store.Authenticate(context.Background(), resp.BearerToken); err == nil {
		t.Fatalf("Authenticate(revoked) returned nil error; expected ErrUnknownKey")
	}
}

// === ISC-36: Rotate returns successor + predecessor_expires_at ===

func TestRotateGivesSuccessor(t *testing.T) {
	tenantID := uuid.New()
	_, _, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)

	// Slice 051: tenant derives from the calling credential.
	body, _ := json.Marshal(admincreds.IssueRequest{})
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	var orig admincreds.IssueResponse
	if err := json.Unmarshal(w.Body.Bytes(), &orig); err != nil {
		t.Fatalf("decode: %v", err)
	}

	rot := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/"+orig.ID+"/rotate", nil)
	rotW := httptest.NewRecorder()
	handler.ServeHTTP(rotW, rot)
	if rotW.Code != http.StatusOK {
		t.Fatalf("Rotate: want 200, got %d: %s", rotW.Code, rotW.Body.String())
	}
	var rotResp admincreds.RotateResponse
	if err := json.Unmarshal(rotW.Body.Bytes(), &rotResp); err != nil {
		t.Fatalf("decode rotate: %v", err)
	}
	if rotResp.BearerToken == orig.BearerToken {
		t.Fatalf("Rotate returned same bearer as predecessor")
	}
	if rotResp.PredecessorExpiresAt.IsZero() {
		t.Fatalf("predecessor_expires_at is zero")
	}
	if rotResp.ID == orig.ID {
		t.Fatalf("Rotate returned same id as predecessor")
	}
}

// #3391: the list marks a rotated-out key, so the UI can withhold Rotate from
// it even when its successor is no longer listed.
func TestList_RetiresAtOnRotatedKeyOnly(t *testing.T) {
	tenantID := uuid.New()
	_, _, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)
	do := func(method, path, body string) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code >= http.StatusMultipleChoices {
			t.Fatalf("%s %s = %d: %s", method, path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	var orig admincreds.IssueResponse
	if err := json.Unmarshal(do(http.MethodPost, "/v1/admin/credentials", `{"ttl_seconds":3600}`), &orig); err != nil {
		t.Fatalf("decode issue: %v", err)
	}
	var successor admincreds.RotateResponse
	if err := json.Unmarshal(do(http.MethodPost, "/v1/admin/credentials/"+orig.ID+"/rotate", ""), &successor); err != nil {
		t.Fatalf("decode rotate: %v", err)
	}
	do(http.MethodPost, "/v1/admin/credentials/"+successor.ID+"/revoke", "")

	var list admincreds.ListResponse
	if err := json.Unmarshal(do(http.MethodGet, "/v1/admin/credentials", ""), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].ID != orig.ID {
		t.Fatalf("items = %+v; want only the predecessor", list.Items)
	}
	if list.Items[0].RetiresAt == nil || !list.Items[0].RetiresAt.After(time.Now()) {
		t.Fatalf("retires_at = %v; want a time in the grace window", list.Items[0].RetiresAt)
	}
}

// #2384: a label given at mint is trimmed, stored, listed back and kept by
// the rotate successor; a key minted without one lists none.
func TestIssue_LabelListsAndSurvivesRotate(t *testing.T) {
	tenantID := uuid.New()
	_, _, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)

	issue := func(label string) admincreds.IssueResponse {
		t.Helper()
		body, _ := json.Marshal(admincreds.IssueRequest{Label: label})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body)))
		if w.Code != http.StatusCreated {
			t.Fatalf("Issue(%q): want 201, got %d: %s", label, w.Code, w.Body.String())
		}
		var resp admincreds.IssueResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp
	}
	labelled := issue("  CI deploy  ")
	if labelled.Label != "CI deploy" {
		t.Fatalf("issue label = %q, want trimmed %q", labelled.Label, "CI deploy")
	}
	plain := issue("")

	rotW := httptest.NewRecorder()
	handler.ServeHTTP(rotW, httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/"+labelled.ID+"/rotate", nil))
	if rotW.Code != http.StatusOK {
		t.Fatalf("Rotate: want 200, got %d: %s", rotW.Code, rotW.Body.String())
	}
	var rot admincreds.RotateResponse
	if err := json.Unmarshal(rotW.Body.Bytes(), &rot); err != nil {
		t.Fatalf("decode rotate: %v", err)
	}

	listW := httptest.NewRecorder()
	handler.ServeHTTP(listW, httptest.NewRequest(http.MethodGet, "/v1/admin/credentials", nil))
	var list admincreds.ListResponse
	if err := json.Unmarshal(listW.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	labels := map[string]string{}
	for _, it := range list.Items {
		labels[it.ID] = it.Label
	}
	want := map[string]string{labelled.ID: "CI deploy", rot.ID: "CI deploy", plain.ID: ""}
	for id, w := range want {
		got, ok := labels[id]
		if !ok {
			t.Errorf("%s missing from list %v", id, labels)
		} else if got != w {
			t.Errorf("%s label = %q, want %q", id, got, w)
		}
	}
}

// === Slice 051: tenant must derive from credential, not request ===

// TestIssue_RejectsCrossTenantInRequestBody asserts the Issue handler refuses
// any caller-supplied tenant_id in the JSON body. Tenant is derived strictly
// from the calling credential (slice 033 D1: "tenancy.Middleware sets
// app.current_tenant strictly from cred.TenantID; no handler-level overrides").
//
// The fixture injects an admin credential bound to tenantA. The request body
// names a different tenantB. Pre-fix: handler honored req.TenantID and wrote
// a tenant-B row under a tenant-B GUC — RLS could not catch this because the
// handler was internally consistent. Post-fix: handler returns 400 before any
// store call.
func TestIssue_RejectsCrossTenantInRequestBody(t *testing.T) {
	tenantA := uuid.New()
	tenantB := uuid.New() // attacker target — must NEVER reach the store
	_, _, handler := newHandler(t, tenantA)
	defer cleanupTenant(tenantA)
	defer cleanupTenant(tenantB)

	body, _ := json.Marshal(admincreds.IssueRequest{TenantID: tenantB.String()})
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("Issue(cross-tenant body): want 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "tenant_id is not accepted") {
		t.Fatalf("Issue(cross-tenant body): expected rejection message, got %s", w.Body.String())
	}
}

// TestList_DoesNotPermitCrossTenantQuery asserts the List handler refuses any
// caller-supplied ?tenant_id query parameter. Same threat model as
// TestIssue_RejectsCrossTenantInRequestBody but on the read path.
func TestList_DoesNotPermitCrossTenantQuery(t *testing.T) {
	tenantA := uuid.New()
	tenantB := uuid.New()
	_, _, handler := newHandler(t, tenantA)
	defer cleanupTenant(tenantA)

	req := httptest.NewRequest(http.MethodGet, "/v1/admin/credentials?tenant_id="+tenantB.String(), nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("List(cross-tenant query): want 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "tenant_id query parameter is not accepted") {
		t.Fatalf("List(cross-tenant query): expected rejection message, got %s", w.Body.String())
	}
}

// === ISC-9 (proxy): non-admin caller gets 403 from Issue ===

func TestIssueRequiresAdmin(t *testing.T) {
	tenantID := uuid.New()
	hasher, _ := bearer.NewHasher([]byte(testHashKey))
	store := apikeystore.NewStore(appPool, adminPool, hasher, 0)
	h := admincreds.New(store)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			// Non-admin credential.
			ctx := authctx.WithCredential(req.Context(), credstore.Credential{
				ID:       "key_non_admin",
				TenantID: tenantID.String(),
				IsAdmin:  false,
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Post("/v1/admin/credentials", h.Issue)

	// Slice 051: tenant derives from the calling credential.
	body, _ := json.Marshal(admincreds.IssueRequest{})
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("Issue(non-admin): want 403, got %d", w.Code)
	}
}

func cleanupTenant(tenantID uuid.UUID) {
	if adminPool == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = adminPool.Exec(ctx, "DELETE FROM api_keys WHERE tenant_id = $1", tenantID)
}

// #1953: ?minted_by lists the live keys a user minted, with minted_by and
// expires_at, and leaves out revoked keys and keys minted by anyone else.
// Listing revokes nothing.
func TestList_MintedByFiltersLiveKeys(t *testing.T) {
	tenantID := uuid.New()
	_, store, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)

	ctx, err := tenancy.WithTenant(context.Background(), tenantID.String())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	minter, other := uuid.New(), uuid.New()
	issue := func(in apikeystore.IssueInput) credstore.Credential {
		t.Helper()
		c, _, err := store.Issue(ctx, tenantID.String(), in, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("Issue: %v", err)
		}
		return c
	}
	live := issue(apikeystore.IssueInput{MintedBy: &minter, TTL: time.Hour})
	revoked := issue(apikeystore.IssueInput{MintedBy: &minter})
	_ = issue(apikeystore.IssueInput{MintedBy: &other})
	_ = issue(apikeystore.IssueInput{})
	revUUID, _ := uuid.Parse(strings.TrimPrefix(revoked.ID, "key_"))
	if err := store.Revoke(ctx, tenantID.String(), revUUID, apikeystore.Actor{}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	list := func() admincreds.ListResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/credentials?minted_by="+minter.String(), nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("List: want 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp admincreds.ListResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp
	}
	resp := list()
	if len(resp.Items) != 1 || resp.Items[0].ID != live.ID {
		t.Fatalf("minted_by list = %+v; want only %s", resp.Items, live.ID)
	}
	if got := resp.Items[0]; got.MintedBy != minter.String() || got.ExpiresAt == nil {
		t.Fatalf("item minted_by=%q expires_at=%v; want %s and a deadline", got.MintedBy, got.ExpiresAt, minter)
	}
	// Listing is read-only: the key is still listed on a second read.
	if again := list(); len(again.Items) != 1 {
		t.Fatalf("second list = %d items; want 1", len(again.Items))
	}
}

// #1953 review: a rotated-out predecessor is live inside its grace window
// and gone from ?minted_by once retires_at passes, as apikeystore's
// keyLive treats it. Both successors inherit minted_by (#1947 D7).
func TestList_MintedByDropsKeysPastRotationGrace(t *testing.T) {
	tenantID := uuid.New()
	_, longStore, handler := newHandler(t, tenantID) // 7-day grace
	defer cleanupTenant(tenantID)
	hasher, err := bearer.NewHasher([]byte(testHashKey))
	if err != nil {
		t.Fatalf("bearer.NewHasher: %v", err)
	}
	shortStore := apikeystore.NewStore(appPool, adminPool, hasher, 50*time.Millisecond)
	shortStore.SetPrefix(bearer.PrefixTest)

	ctx, err := tenancy.WithTenant(context.Background(), tenantID.String())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	minter := uuid.New()
	rotate := func(store *apikeystore.Store) (pred, succ string) {
		t.Helper()
		c, _, err := store.Issue(ctx, tenantID.String(), apikeystore.IssueInput{MintedBy: &minter}, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("Issue: %v", err)
		}
		id, _ := uuid.Parse(strings.TrimPrefix(c.ID, "key_"))
		s, _, _, err := store.Rotate(ctx, tenantID.String(), id, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("Rotate: %v", err)
		}
		return c.ID, s.ID
	}
	inGrace, inGraceSucc := rotate(longStore)
	pastGrace, pastGraceSucc := rotate(shortStore)
	time.Sleep(200 * time.Millisecond) // let the 50ms grace run out

	req := httptest.NewRequest(http.MethodGet, "/v1/admin/credentials?minted_by="+minter.String(), nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("List: want 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp admincreds.ListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := map[string]bool{}
	for _, it := range resp.Items {
		got[it.ID] = true
	}
	for _, id := range []string{inGrace, inGraceSucc, pastGraceSucc} {
		if !got[id] {
			t.Errorf("%s missing from minted_by list %v", id, got)
		}
	}
	if got[pastGrace] {
		t.Errorf("%s is past its rotation grace but was listed as live", pastGrace)
	}
	if len(resp.Items) != 3 {
		t.Errorf("minted_by list = %d items; want 3", len(resp.Items))
	}
}

// #2656: an unbound key labelled admin, with a TTL, a scope and kinds, is a
// tenant admin by its label. It mints and rotates only keys no wider than
// itself, against the real store. Revoke is not bound: it grants nothing.
func TestKeyCallerMintBound2656(t *testing.T) {
	tenantID := uuid.New()
	_, store, _ := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)
	ctx, err := tenancy.WithTenant(context.Background(), tenantID.String())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	const prod = `{"op":"eq","dim":"environment","value":"prod"}`
	kinds := []string{"sast.scan_result"}
	issue := func(in apikeystore.IssueInput) credstore.Credential {
		t.Helper()
		c, _, err := store.Issue(ctx, tenantID.String(), in, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("Issue: %v", err)
		}
		return c
	}
	caller := issue(apikeystore.IssueInput{
		OwnerRoles: []string{"admin"}, TTL: time.Hour, ScopePredicate: prod, AllowedKinds: kinds,
	})
	if caller.UserID != caller.ID {
		t.Fatalf("caller key is bound (UserID %q); want an unbound key", caller.UserID)
	}

	h := admincreds.New(store)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(authctx.WithCredential(req.Context(), caller)))
		})
	})
	r.Use(tenancymw.Middleware)
	r.Post("/v1/admin/credentials", h.Issue)
	r.Post("/v1/admin/credentials/{id}/rotate", h.Rotate)
	r.Post("/v1/admin/credentials/{id}/revoke", h.Revoke)
	do := func(path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf []byte
		if body != nil {
			buf, _ = json.Marshal(body)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(buf)))
		return w
	}

	for name, req := range map[string]admincreds.IssueRequest{
		"never expires":     {TTLSeconds: 0, ScopePredicate: prod, AllowedKinds: kinds},
		"outlives caller":   {TTLSeconds: 7200, ScopePredicate: prod, AllowedKinds: kinds},
		"unrestricted":      {TTLSeconds: 60, AllowedKinds: kinds},
		"every kind":        {TTLSeconds: 60, ScopePredicate: prod},
		"another kind":      {TTLSeconds: 60, ScopePredicate: prod, AllowedKinds: []string{"access_review.completion"}},
		"other environment": {TTLSeconds: 60, ScopePredicate: `{"op":"eq","dim":"environment","value":"staging"}`, AllowedKinds: kinds},
	} {
		if w := do("/v1/admin/credentials", req); w.Code != http.StatusForbidden {
			t.Errorf("issue %s: want 403, got %d: %s", name, w.Code, w.Body.String())
		}
	}
	narrower := admincreds.IssueRequest{
		TTLSeconds:     60,
		ScopePredicate: `{"op":"and","args":[` + prod + `,{"op":"eq","dim":"cloud_account","value":"aws:1"}]}`,
		AllowedKinds:   kinds,
	}
	if w := do("/v1/admin/credentials", narrower); w.Code != http.StatusCreated {
		t.Fatalf("issue a narrower key: want 201, got %d: %s", w.Code, w.Body.String())
	}

	wide := issue(apikeystore.IssueInput{})
	if w := do("/v1/admin/credentials/"+wide.ID+"/rotate", nil); w.Code != http.StatusForbidden {
		t.Errorf("rotate an unbounded key: want 403, got %d: %s", w.Code, w.Body.String())
	}
	within := issue(apikeystore.IssueInput{TTL: time.Minute, ScopePredicate: prod, AllowedKinds: kinds})
	if w := do("/v1/admin/credentials/"+within.ID+"/rotate", nil); w.Code != http.StatusOK {
		t.Errorf("rotate a key within the caller: want 200, got %d: %s", w.Code, w.Body.String())
	}
	if w := do("/v1/admin/credentials/"+wide.ID+"/revoke", nil); w.Code != http.StatusNoContent {
		t.Errorf("revoke an unbounded key: want 204, got %d: %s", w.Code, w.Body.String())
	}
}

// A rotate returns the new secret, so no admin, super admins included, may
// rotate another user's key, or a calendar feed token.
func TestRotate_AdminCredentialKeepsTheOwnerCheck(t *testing.T) {
	tenantID := uuid.New()
	_, store, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)
	ctx, err := tenancy.WithTenant(context.Background(), tenantID.String())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	owner := uuid.New()
	for name, tc := range map[string]struct {
		in   apikeystore.IssueInput
		want int
	}{
		"another user's key":  {apikeystore.IssueInput{IssuedBy: &owner}, http.StatusForbidden},
		"calendar feed token": {apikeystore.IssueInput{AllowedKinds: []string{credstore.KindCalendarRead}}, http.StatusForbidden},
		// The owner check answers ahead of the calendar one.
		"another user's calendar feed token": {apikeystore.IssueInput{IssuedBy: &owner, AllowedKinds: []string{credstore.KindCalendarRead}}, http.StatusForbidden},
		"machine key":                        {apikeystore.IssueInput{}, http.StatusOK},
	} {
		c, _, err := store.Issue(ctx, tenantID.String(), tc.in, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("%s: Issue: %v", name, err)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/"+c.ID+"/rotate", nil))
		if w.Code != tc.want {
			t.Errorf("%s: rotate = %d %s; want %d", name, w.Code, w.Body.String(), tc.want)
		}
		if tc.want != http.StatusOK && strings.Contains(w.Body.String(), "bearer_token") {
			t.Errorf("%s: a refused rotate returned a secret", name)
		}
		if tc.in.IssuedBy != nil && !strings.Contains(w.Body.String(), apikeystore.ErrOtherUsersKey.Error()) {
			t.Errorf("%s: rotate = %s; want the owner refusal", name, w.Body.String())
		}
	}
}

// The same for a super admin signed in as a person: their own key rotates,
// another user's does not.
func TestRotate_SuperAdminUserRotatesOnlyTheirOwnKey(t *testing.T) {
	tenantID, self, other := uuid.New(), uuid.New(), uuid.New()
	_, store, _ := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)
	ctx, err := tenancy.WithTenant(context.Background(), tenantID.String())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(authctx.WithCredential(req.Context(), credstore.Credential{
				ID: "jwt:super", UserID: self.String(), TenantID: tenantID.String(), IsAdmin: true,
			})))
		})
	})
	r.Use(tenancymw.Middleware)
	r.Post("/v1/admin/credentials/{id}/rotate", admincreds.New(store).Rotate)
	for owner, want := range map[uuid.UUID]int{self: http.StatusOK, other: http.StatusForbidden} {
		c, _, err := store.Issue(ctx, tenantID.String(), apikeystore.IssueInput{IssuedBy: &owner}, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("Issue: %v", err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/"+c.ID+"/rotate", nil))
		if w.Code != want {
			t.Errorf("owner is self=%v: rotate = %d %s; want %d", owner == self, w.Code, w.Body.String(), want)
		}
	}
}

// The calendar feed reads only the credstore's memory, which a rotate through
// api_keys does not reach, so HTTP refuses it with the gRPC message (#3336).
func TestRotateRefusesCalendarToken(t *testing.T) {
	tenantID := uuid.New()
	_, store, handler := newHandler(t, tenantID)
	defer cleanupTenant(tenantID)
	ctx, err := tenancy.WithTenant(context.Background(), tenantID.String())
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}

	do := func(id, verb string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/"+id+"/"+verb, nil))
		return w
	}
	for _, kinds := range [][]string{
		{credstore.KindCalendarRead},
		{credstore.KindCalendarRead, "sast.scan_result.v1"},
	} {
		c, _, err := store.Issue(ctx, tenantID.String(), apikeystore.IssueInput{AllowedKinds: kinds}, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		w := do(c.ID, "rotate")
		var body struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		const want = "a calendar feed token cannot be rotated; revoke it and subscribe to the calendar again"
		if w.Code != http.StatusForbidden || body.Error != want {
			t.Fatalf("rotate kinds %v = %d %s; want 403 %q", kinds, w.Code, w.Body.String(), want)
		}
		var changed int
		if err := adminPool.QueryRow(context.Background(),
			`SELECT count(*) FROM api_keys WHERE tenant_id = $1 AND (rotated_from IS NOT NULL OR retires_at IS NOT NULL)`,
			tenantID).Scan(&changed); err != nil {
			t.Fatalf("read api_keys: %v", err)
		}
		if changed != 0 {
			t.Errorf("refused rotate of kinds %v changed %d rows", kinds, changed)
		}
		if w := do(c.ID, "revoke"); w.Code != http.StatusNoContent {
			t.Errorf("revoke a calendar token: want 204, got %d: %s", w.Code, w.Body.String())
		}
	}
}
