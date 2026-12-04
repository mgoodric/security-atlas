//go:build integration

// #3162: owner_roles is settable over the gRPC AdminCredentialsService.Issue
// (what `atlas-cli credentials issue --owner-roles` calls) as well as over
// POST /v1/admin/credentials. These tests mint through each path against a
// real Postgres, authenticate the bearer the way a request would, and read
// the roles the platform derives for it.
package admincreds_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/mgoodric/security-atlas/gen/proto/admin/v1"
	"github.com/mgoodric/security-atlas/internal/api/admin"
	"github.com/mgoodric/security-atlas/internal/api/admincreds"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/tenancymw"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/authz"
)

// grpcIssue mints through the gRPC service as an admin credential of tenant
// and returns the bearer.
func grpcIssue(t *testing.T, tenant uuid.UUID, ownerRoles []string) string {
	t.Helper()
	hasher, err := bearer.NewHasher([]byte(testHashKey))
	if err != nil {
		t.Fatalf("NewHasher: %v", err)
	}
	store := credstore.New(time.Minute)
	if _, err := store.AttachPersistence(apikeystore.NewPersister(appPool, adminPool, hasher)); err != nil {
		t.Fatalf("AttachPersistence: %v", err)
	}
	ctx := authctx.WithCredential(context.Background(), credstore.Credential{
		ID: "key_grpc-caller", TenantID: tenant.String(), IsAdmin: true,
	})
	resp, err := admin.New(store).Issue(ctx, &adminv1.IssueRequest{OwnerRoles: ownerRoles})
	if err != nil {
		t.Fatalf("grpc Issue(%v): %v", ownerRoles, err)
	}
	return resp.GetBearerToken()
}

// httpIssue mints through POST /v1/admin/credentials as an admin credential
// and returns the bearer.
func httpIssue(t *testing.T, tenant uuid.UUID, ownerRoles []string) string {
	t.Helper()
	_, _, handler := newHandler(t, tenant)
	body, _ := json.Marshal(admincreds.IssueRequest{OwnerRoles: ownerRoles})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body)))
	if w.Code != http.StatusCreated {
		t.Fatalf("http Issue(%v): %d %s", ownerRoles, w.Code, w.Body.String())
	}
	var resp admincreds.IssueResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp.BearerToken
}

// derivedRoles reloads the keys from Postgres into a fresh credstore (as a
// restart would), authenticates the bearer, and returns the roles authz
// derives for the credential.
func derivedRoles(t *testing.T, token string) []authz.Role {
	t.Helper()
	hasher, err := bearer.NewHasher([]byte(testHashKey))
	if err != nil {
		t.Fatalf("NewHasher: %v", err)
	}
	store := credstore.New(time.Minute)
	if _, err := store.AttachPersistence(apikeystore.NewPersister(appPool, adminPool, hasher)); err != nil {
		t.Fatalf("AttachPersistence: %v", err)
	}
	cred, err := store.Authenticate(token)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/controls", nil)
	req = req.WithContext(authctx.WithCredential(req.Context(), cred))
	return authz.BuildInput(req, nil).User.Roles
}

func TestOwnerRoles3162_GRPCViewerDerivesOnlyViewer(t *testing.T) {
	tenant := uuid.New()
	defer cleanupTenant(tenant)

	got := derivedRoles(t, grpcIssue(t, tenant, []string{"viewer"}))
	if !slices.Equal(got, []authz.Role{authz.RoleViewer}) {
		t.Fatalf("a key minted with owner_roles=[viewer] derives %v; want [viewer]", got)
	}
	// A bare key still holds grc_engineer, so the label is what changed it.
	if bare := derivedRoles(t, grpcIssue(t, tenant, nil)); !slices.Equal(bare, []authz.Role{authz.RoleGRCEngineer}) {
		t.Fatalf("a bare key derives %v; want [grc_engineer]", bare)
	}
}

// TestOwnerRoles3162_GRPCAndHTTPAgree mints the same input through both
// paths and compares what each derives.
func TestOwnerRoles3162_GRPCAndHTTPAgree(t *testing.T) {
	tenant := uuid.New()
	defer cleanupTenant(tenant)

	for _, in := range [][]string{
		{"viewer"},
		{"control_owner"},
		{"auditor", "viewer"},
		{"security-lead"}, // free text: both paths accept it and derive the same
		nil,
	} {
		g := derivedRoles(t, grpcIssue(t, tenant, in))
		h := derivedRoles(t, httpIssue(t, tenant, in))
		if !slices.Equal(g, h) {
			t.Errorf("owner_roles=%v: gRPC derives %v, HTTP derives %v", in, g, h)
		}
	}
}

// TestOwnerRoles3162_MintGuard pins the guard both paths share. A tenant
// admin over HTTP cannot mint is_admin; a caller that is not an admin
// credential never reaches the gRPC mint at all.
func TestOwnerRoles3162_MintGuard(t *testing.T) {
	tenant := uuid.New()
	defer cleanupTenant(tenant)

	// HTTP, as a tenant admin by live role (not an admin credential).
	hasher, err := bearer.NewHasher([]byte(testHashKey))
	if err != nil {
		t.Fatalf("NewHasher: %v", err)
	}
	store := apikeystore.NewStore(appPool, adminPool, hasher, 7*24*time.Hour)
	h := admincreds.New(store)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := authctx.WithCredential(req.Context(), credstore.Credential{
				ID: "jwt:tenant-admin", TenantID: tenant.String(), UserID: uuid.NewString(),
				TenantRoles: []string{"admin"},
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Use(tenancymw.Middleware)
	r.Post("/v1/admin/credentials", h.Issue)
	body, _ := json.Marshal(admincreds.IssueRequest{IsAdmin: true})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/admin/credentials", bytes.NewReader(body)))
	if w.Code != http.StatusForbidden || !bytes.Contains(w.Body.Bytes(), []byte("a tenant admin cannot mint an is_admin key")) {
		t.Fatalf("tenant admin minting is_admin: %d %s; want 403 with the mint-guard text", w.Code, w.Body.String())
	}

	// gRPC, as a credential that is not an admin credential.
	gstore := credstore.New(time.Minute)
	ctx := authctx.WithCredential(context.Background(), credstore.Credential{
		ID: "jwt:tenant-admin", TenantID: tenant.String(), TenantRoles: []string{"admin"},
	})
	_, err = admin.New(gstore).Issue(ctx, &adminv1.IssueRequest{OwnerRoles: []string{"admin"}})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("gRPC Issue by a non-admin credential: %v; want PermissionDenied", err)
	}
}
