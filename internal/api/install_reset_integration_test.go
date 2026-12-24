//go:build integration

// #2121: first-login recovery end to end on a single-tenant install. The
// operator holds only ATLAS_BOOTSTRAP_TOKEN (an admin API key, not a JWT)
// and a user has already signed in. /v1 accepts only JWTs, so the HTTP
// reset-bootstrap endpoint refuses that token with 401; the gRPC
// AdminCredentialsService.ResetBootstrap, where API keys authenticate,
// performs the reset against the real platform_status row.
//
// The single-tenant gate counts every row in `tenants`, so the test needs
// an install with exactly one tenant. It used to TRUNCATE tenants and users
// CASCADE on the shared database; it now reads and writes empty copies of
// the two tables through dbtest.NewShadowMigratePool (#3096), as
// internal/platform's TenantCount test does. Every tenants read on this
// path goes through the Status write pool, which is the shadow pool.
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	adminv1 "github.com/mgoodric/security-atlas/gen/proto/admin/v1"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/platform"
)

const recoveryEnvToken = "FAKE_ATLAS_BOOTSTRAP_TOKEN_for_2121_not_a_secret"

func resetPlatformStatus(t *testing.T, admin *pgxpool.Pool) {
	t.Helper()
	if _, err := admin.Exec(context.Background(),
		`UPDATE platform_status SET first_signin_at = NULL, bootstrap_token_consumed_at = NULL`); err != nil {
		t.Fatalf("reset platform_status: %v", err)
	}
}

func adminCall(token string) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+token)
}

func TestFirstLoginRecovery_SingleTenantEndToEnd(t *testing.T) {
	ctx := context.Background()
	app := dbtest.NewAppPool(t)
	admin := dbtest.NewShadowMigratePool(t, "tenants", "users")

	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })
	tenant := uuid.New()
	if _, err := admin.Exec(ctx,
		`INSERT INTO tenants (id, name, is_bootstrap_tenant) VALUES ($1, 'Default Tenant', TRUE)`, tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	status_ := platform.NewStatus(app, admin)
	// A user has signed in, so the bootstrap token file is gone and the
	// reset needs --force.
	if _, err := status_.MarkFirstSignin(ctx, time.Now()); err != nil {
		t.Fatalf("MarkFirstSignin: %v", err)
	}

	// The server as cmd/atlas wires it for this path.
	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.Open: %v", err)
	}
	srv := New(Config{})
	srv.AttachDB(app)
	srv.AttachJWTValidator(tokensign.New(ks), nil, "https://atlas.test", "https://atlas.test")
	srv.AttachPlatformResetter(status_)
	tokenPath := filepath.Join(t.TempDir(), "bootstrap-token")
	srv.AttachBootstrapTokenPath(tokenPath)
	if _, err := srv.IssueBootstrapFixedAdminCredential(tenant.String(), recoveryEnvToken); err != nil {
		t.Fatalf("IssueBootstrapFixedAdminCredential: %v", err)
	}

	// The reported failure: over HTTP the bootstrap token is a 401.
	httpSrv := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(httpSrv.Close)
	req, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/v1/admin/install/reset-bootstrap", strings.NewReader(`{"force":true}`))
	req.Header.Set("Authorization", "Bearer "+recoveryEnvToken)
	req.Header.Set("Content-Type", "application/json")
	httpResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST reset-bootstrap: %v", err)
	}
	_ = httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("HTTP reset with the bootstrap API key = %d; /v1 is JWT-only, want 401", httpResp.StatusCode)
	}

	// The recovery path: gRPC, with the same token.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.GRPC.Serve(lis) }()
	t.Cleanup(srv.GRPC.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := adminv1.NewAdminCredentialsServiceClient(conn)

	// Without --force the foot-gun gate refuses, and the marker stays.
	if _, err := client.ResetBootstrap(adminCall(recoveryEnvToken), &adminv1.ResetBootstrapRequest{}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("reset without force: err = %v; want FailedPrecondition", err)
	}
	if first, _ := status_.IsFirstInstall(ctx); first {
		t.Fatalf("a refused reset cleared first_signin_at")
	}

	resp, err := client.ResetBootstrap(adminCall(recoveryEnvToken), &adminv1.ResetBootstrapRequest{Force: true})
	if err != nil {
		t.Fatalf("ResetBootstrap: %v", err)
	}
	if resp.GetTenantId() != tenant.String() || !resp.GetFileWritten() {
		t.Fatalf("response = %v; want tenant %s and the file written", resp, tenant)
	}
	if first, err := status_.IsFirstInstall(ctx); err != nil || !first {
		t.Fatalf("IsFirstInstall after reset = %v, %v; want true", first, err)
	}
	file, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read bootstrap-token file: %v", err)
	}
	if strings.TrimSpace(string(file)) != resp.GetBearerToken() {
		t.Fatalf("bootstrap-token file does not hold the returned bearer")
	}

	// The recovered key is a live admin key for the tenant: it lists the
	// tenant's keys, and its own handle is among them.
	list, err := client.List(adminCall(resp.GetBearerToken()), &adminv1.ListRequest{})
	if err != nil {
		t.Fatalf("List with the recovered key: %v", err)
	}
	found := false
	for _, h := range list.GetHandles() {
		found = found || h.GetId() == resp.GetCredentialId()
	}
	if !found {
		t.Fatalf("recovered key %s not listed for its tenant", resp.GetCredentialId())
	}
	cred, err := srv.credStore.Authenticate(resp.GetBearerToken())
	if err != nil || !cred.IsAdmin {
		t.Fatalf("recovered key = %+v, %v; want an admin key", cred, err)
	}

	// A second tenant makes the install multi-tenant: an admin key may no
	// longer reset over either transport.
	if _, err := admin.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, 'second')`, uuid.New()); err != nil {
		t.Fatalf("seed second tenant: %v", err)
	}
	if _, err := client.ResetBootstrap(adminCall(recoveryEnvToken), &adminv1.ResetBootstrapRequest{Force: true}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("reset on a multi-tenant install: err = %v; want PermissionDenied", err)
	}
}

// #3375: neither key an operator may hold opens a web session. /login posts
// the pasted bearer to mark-first-signin and every page reads /v1/me; with
// the issuer set both answer 401 to the bootstrap key and to a recovery key.
// gRPC takes both keys, and a JWT is taken over HTTP, so the 401 is about
// the key's kind and not a dead key or an unwired route.
func TestBootstrapAndRecoveryKeys_UnauthorizedOverHTTP(t *testing.T) {
	ctx := context.Background()
	app := dbtest.NewAppPool(t)
	admin := dbtest.NewShadowMigratePool(t, "tenants", "users")

	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })
	tenant := uuid.New()
	if _, err := admin.Exec(ctx,
		`INSERT INTO tenants (id, name, is_bootstrap_tenant) VALUES ($1, 'Default Tenant', TRUE)`, tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.Open: %v", err)
	}
	signer := tokensign.New(ks)
	status_ := platform.NewStatus(app, admin)
	srv := New(Config{})
	srv.AttachDB(app)
	srv.AttachJWTValidator(signer, nil, "https://atlas.test", "https://atlas.test")
	srv.AttachPlatformStatus(status_)
	srv.AttachPlatformResetter(status_)
	srv.AttachBootstrapTokenPath(filepath.Join(t.TempDir(), "bootstrap-token"))
	if _, err := srv.IssueBootstrapFixedAdminCredential(tenant.String(), recoveryEnvToken); err != nil {
		t.Fatalf("IssueBootstrapFixedAdminCredential: %v", err)
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.GRPC.Serve(lis) }()
	t.Cleanup(srv.GRPC.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := adminv1.NewAdminCredentialsServiceClient(conn)
	recovery, err := client.ResetBootstrap(adminCall(recoveryEnvToken), &adminv1.ResetBootstrapRequest{Force: true})
	if err != nil {
		t.Fatalf("ResetBootstrap: %v", err)
	}

	handler := srv.HTTPHandlerForTests()
	call := func(method, path, bearer string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr.Code
	}
	for name, key := range map[string]string{"bootstrap": recoveryEnvToken, "recovery": recovery.GetBearerToken()} {
		if _, err := client.List(adminCall(key), &adminv1.ListRequest{}); err != nil {
			t.Errorf("%s key over gRPC: %v; want accepted", name, err)
		}
		if got := call(http.MethodPost, "/v1/install/mark-first-signin", key); got != http.StatusUnauthorized {
			t.Errorf("%s key: mark-first-signin = %d, want 401", name, got)
		}
		if got := call(http.MethodGet, "/v1/me", key); got != http.StatusUnauthorized {
			t.Errorf("%s key: /v1/me = %d, want 401", name, got)
		}
	}
	if first, err := status_.IsFirstInstall(ctx); err != nil || !first {
		t.Fatalf("IsFirstInstall after refused keys = %v, %v; want true", first, err)
	}

	now := time.Now()
	token, err := signer.Sign(ctx, jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: "https://atlas.test", Subject: "user:" + uuid.NewString(), Audience: []string{"https://atlas.test"},
			ExpiresAt: now.Add(time.Hour).Unix(), IssuedAt: now.Unix(), NotBefore: now.Unix(), ID: uuid.NewString(),
		},
		CurrentTenantID:  tenant,
		AvailableTenants: []uuid.UUID{tenant},
		SuperAdmin:       true,
	})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if got := call(http.MethodPost, "/v1/install/mark-first-signin", token); got != http.StatusOK {
		t.Fatalf("super_admin JWT: mark-first-signin = %d, want 200", got)
	}
}

// After a real reset, an ordinary user's sign-in leaves the recovery key, its
// file and the marker alone; an admin's sign-in ends all three.
func TestFirstSignin_OrdinaryUserAfterRealReset(t *testing.T) {
	ctx := context.Background()
	app := dbtest.NewAppPool(t)
	admin := dbtest.NewShadowMigratePool(t, "tenants", "users")

	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })
	tenant, viewer, adminUser := uuid.New(), uuid.New(), uuid.New()
	if _, err := admin.Exec(ctx,
		`INSERT INTO tenants (id, name, is_bootstrap_tenant) VALUES ($1, 'Default Tenant', TRUE)`, tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	for id, role := range map[uuid.UUID]string{viewer: "viewer", adminUser: "admin"} {
		if _, err := admin.Exec(ctx,
			`INSERT INTO users (id, tenant_id, email, display_name) VALUES ($1, $2, $3, 'Sample')`,
			id, tenant, role+"@example.test"); err != nil {
			t.Fatalf("seed user: %v", err)
		}
		if _, err := admin.Exec(ctx,
			`INSERT INTO user_roles (tenant_id, user_id, role) VALUES ($1, $2, $3)`,
			tenant, id.String(), role); err != nil {
			t.Fatalf("seed role: %v", err)
		}
	}
	status_ := platform.NewStatus(app, admin)
	if _, err := status_.MarkFirstSignin(ctx, time.Now()); err != nil {
		t.Fatalf("MarkFirstSignin: %v", err)
	}
	srv := New(Config{})
	srv.AttachPlatformStatus(status_)
	srv.AttachPlatformResetter(status_)
	tokenPath := filepath.Join(t.TempDir(), "bootstrap-token")
	srv.AttachBootstrapTokenPath(tokenPath)
	if _, err := srv.IssueBootstrapFixedAdminCredential(tenant.String(), recoveryEnvToken); err != nil {
		t.Fatalf("IssueBootstrapFixedAdminCredential: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.GRPC.Serve(lis) }()
	t.Cleanup(srv.GRPC.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	resp, err := adminv1.NewAdminCredentialsServiceClient(conn).
		ResetBootstrap(adminCall(recoveryEnvToken), &adminv1.ResetBootstrapRequest{Force: true})
	if err != nil {
		t.Fatalf("ResetBootstrap: %v", err)
	}

	check := func(who string, ended bool) {
		t.Helper()
		srv.signInCleanup.Wait()
		first, err := status_.IsFirstInstall(ctx)
		if err != nil {
			t.Fatalf("IsFirstInstall: %v", err)
		}
		_, statErr := os.Stat(tokenPath)
		_, authErr := srv.credStore.Authenticate(resp.GetBearerToken())
		if first == ended || os.IsNotExist(statErr) != ended || (authErr != nil) != ended {
			t.Fatalf("after %s: first_install=%t file err=%v key err=%v; want ended=%t", who, first, statErr, authErr, ended)
		}
	}
	srv.endFirstInstallOnSignIn(ctx, viewer, tenant)
	check("a viewer", false)
	srv.endFirstInstallOnSignIn(ctx, adminUser, tenant)
	check("an admin", true)
}
