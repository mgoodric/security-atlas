//go:build integration

// security-atlas#1739 — a control bundle uploaded with an OAuth client's
// client_credentials token lands in the tenant the client is bound to and
// is visible there; a client bound to no tenant is refused instead of
// writing into the all-zeros tenant.
//
// The whole path is real: oauthclient.Store over Postgres, the token
// endpoint at POST /oauth/token, jwtmw + tenancymw on the full router,
// the upload handler, and the list handler read back as a user of the
// tenant.
package controls_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/api/tenancymw"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

const oauthTenantIssuer = "https://atlas.test/1739"

type oauthTenantSetup struct {
	server  *httptest.Server
	clients *oauthclient.Store
	signer  *tokensign.Signer
	admin   *pgxpool.Pool
}

// setupOAuthTenantHTTP wires the full router with the OAuth token endpoint
// and the JWT validator sharing one signer, so a client_credentials token
// minted at /oauth/token authenticates /v1/*.
func setupOAuthTenantHTTP(t *testing.T) oauthTenantSetup {
	t.Helper()
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	reg := bootRegistry(t, admin)
	seedSCFAnchor(t, admin, "IAC-37", "IAC")

	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.Open: %v", err)
	}
	signer := tokensign.New(ks)
	clients := oauthclient.New(app)

	srv := api.New(api.Config{RotationGrace: time.Hour, SchemaRegistry: reg})
	srv.AttachDB(app)
	liveroletest.Attach(t, srv, app)
	srv.AttachJWTValidator(signer, nil, oauthTenantIssuer, oauthTenantIssuer)
	oh := oauth.New(ks, oauth.Config{Issuer: oauthTenantIssuer})
	oh.AttachTokenEndpoint(oauth.NewTokenEndpoint(signer, clients, oauth.TokenEndpointConfig{
		Issuer:        oauthTenantIssuer,
		RatePerMinute: 600,
	}))
	srv.AttachOAuthHandler(oh)

	h := srv.HTTPHandlerForTests()
	if h == nil {
		t.Fatal("HTTPHandlerForTests nil")
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return oauthTenantSetup{server: ts, clients: clients, signer: signer, admin: admin}
}

// seedBoundTenant inserts a tenants row (oauth_clients.bound_tenant_id is a
// foreign key to it) and cleans up the tenant's controls, its clients and
// the row itself.
func seedBoundTenant(t *testing.T, admin *pgxpool.Pool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ctx := context.Background()
	if _, err := admin.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $2)`,
		id, "oauth-1739-"+id.String()[:8]); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, stmt := range []string{
			`DELETE FROM controls WHERE tenant_id = $1`,
			`DELETE FROM oauth_clients WHERE bound_tenant_id = $1`,
			`DELETE FROM tenants WHERE id = $1`,
		} {
			if _, err := admin.Exec(ctx, stmt, id); err != nil {
				t.Logf("cleanup %s: %v", stmt, err)
			}
		}
	})
	return id
}

func clientCredentialsToken(t *testing.T, s oauthTenantSetup, clientID, secret string) string {
	t.Helper()
	form := url.Values{}
	form.Set("grant_type", oauth.GrantTypeClientCredentials)
	form.Set("client_id", clientID)
	form.Set("client_secret", secret)
	resp, err := http.Post(s.server.URL+"/oauth/token", "application/x-www-form-urlencoded",
		strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("POST /oauth/token: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/oauth/token: status %d body %s", resp.StatusCode, raw)
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.AccessToken == "" {
		t.Fatalf("/oauth/token: no access_token in %s (%v)", raw, err)
	}
	return out.AccessToken
}

func uploadManualBundle(t *testing.T, s oauthTenantSetup, token, bundleID string) (int, []byte) {
	t.Helper()
	yaml := `bundle_schema_version: "1"
bundle_id: ` + bundleID + `
title: "Quarterly access review (1739)"
implementation_type: manual_attested
scf_anchor_id: IAC-37
scf_release: ` + scfReleaseOf(t, s.admin, "IAC-37") + `
owner_role: ` + ownerRole + `
freshness_class: quarterly
manual_evidence_schema:
  type: object
  required: [reviewer]
  properties:
    reviewer:
      type: string
      minLength: 1
`
	body, _ := json.Marshal(map[string]string{"manifest_yaml": yaml})
	req, _ := http.NewRequestWithContext(context.Background(),
		http.MethodPost, s.server.URL+"/v1/controls:upload-bundle", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func countControlsByBundle(t *testing.T, admin *pgxpool.Pool, bundleID string, tenant uuid.UUID) int {
	t.Helper()
	var n int
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM controls WHERE bundle_id = $1 AND tenant_id = $2`, bundleID, tenant,
	).Scan(&n); err != nil {
		t.Fatalf("count controls: %v", err)
	}
	return n
}

func TestOAuthClientUpload_LandsInBoundTenantAndIsVisible(t *testing.T) {
	s := setupOAuthTenantHTTP(t)
	tenant := seedBoundTenant(t, s.admin)
	ctx := context.Background()

	client, secret, err := s.clients.IssueForTenant(ctx, "it-1739-bound-"+uuid.NewString()[:8], tenant)
	if err != nil {
		t.Fatalf("IssueForTenant: %v", err)
	}
	grantClientRole(t, s.admin, tenant, client.ClientID, "admin")
	token := clientCredentialsToken(t, s, client.ClientID, secret)

	claims, err := s.signer.Verify(ctx, token)
	if err != nil {
		t.Fatalf("verify minted token: %v", err)
	}
	if claims.CurrentTenantID != tenant {
		t.Fatalf("token current_tenant_id = %s, want the bound tenant %s", claims.CurrentTenantID, tenant)
	}

	bundleID := "it_1739_bound_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	code, raw := uploadManualBundle(t, s, token, bundleID)
	if code != http.StatusCreated {
		t.Fatalf("upload: status %d body %s", code, raw)
	}

	if n := countControlsByBundle(t, s.admin, bundleID, tenant); n != 1 {
		t.Errorf("controls in the bound tenant = %d, want 1", n)
	}
	if n := countControlsByBundle(t, s.admin, bundleID, uuid.Nil); n != 0 {
		t.Errorf("controls in the all-zeros tenant = %d, want 0", n)
	}

	// The tenant's user sees the control through the API.
	// #3016: a seeded person with a live admin grant, on the real engine.
	userClaims := testjwt.OwnerFor(tenant, []string{"admin"})
	userClaims.Subject = "user:" + liveroletest.Seed(t, tenant.String(), "admin").String()
	userToken := testjwt.MustMint(t, s.signer, oauthTenantIssuer, oauthTenantIssuer, userClaims)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.server.URL+"/v1/controls?limit=500", nil)
	req.Header.Set("Authorization", "Bearer "+userToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/controls: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	listRaw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/controls: status %d body %s", resp.StatusCode, listRaw)
	}
	if !bytes.Contains(listRaw, []byte(bundleID)) {
		t.Errorf("GET /v1/controls as the tenant's user does not list bundle %s: %s", bundleID, listRaw)
	}
}

func TestOAuthClientUpload_UnboundClientIsRefused(t *testing.T) {
	s := setupOAuthTenantHTTP(t)
	ctx := context.Background()

	client, secret, err := s.clients.Issue(ctx, "it-1739-unbound-"+uuid.NewString()[:8])
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.admin.Exec(context.Background(), `DELETE FROM oauth_clients WHERE id = $1`, client.ID)
	})
	token := clientCredentialsToken(t, s, client.ClientID, secret)

	bundleID := "it_1739_unbound_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	code, raw := uploadManualBundle(t, s, token, bundleID)
	if code != http.StatusForbidden {
		t.Fatalf("upload with an unbound client: status %d body %s, want 403", code, raw)
	}
	var body map[string]string
	if err := json.Unmarshal(raw, &body); err != nil || body["error"] != "tenant_unbound" {
		t.Errorf("refusal body = %s, want error tenant_unbound", raw)
	}
	if !strings.Contains(body["message"], "bind-client") {
		t.Errorf("refusal message %q does not name atlas-cli oauth bind-client", body["message"])
	}
	if body["message"] != tenancymw.UnboundWriteMessage {
		t.Errorf("message = %q, want tenancymw.UnboundWriteMessage", body["message"])
	}

	var n int
	if err := s.admin.QueryRow(ctx, `SELECT count(*) FROM controls WHERE bundle_id = $1`, bundleID).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("a refused upload persisted %d control row(s)", n)
	}
}

// #3016: the harness runs the real engine. A tenant's live viewer is
// refused the upload by it, with its own "forbidden" body, and nothing is
// written.
func TestOAuthClientUpload_ViewerRefusedByAuthz(t *testing.T) {
	s := setupOAuthTenantHTTP(t)
	tenant := seedBoundTenant(t, s.admin)
	claims := testjwt.OwnerFor(tenant, []string{"viewer"})
	claims.Subject = "user:" + liveroletest.Seed(t, tenant.String(), "viewer").String()
	token := testjwt.MustMint(t, s.signer, oauthTenantIssuer, oauthTenantIssuer, claims)

	bundleID := "it_3016_viewer_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	code, raw := uploadManualBundle(t, s, token, bundleID)
	if code != http.StatusForbidden || !bytes.Contains(raw, []byte(`"error":"forbidden"`)) {
		t.Fatalf("viewer upload: status %d body %s, want 403 forbidden", code, raw)
	}
	if n := countControlsByBundle(t, s.admin, bundleID, tenant); n != 0 {
		t.Errorf("a refused upload persisted %d control row(s)", n)
	}
}

func grantClientRole(t *testing.T, admin *pgxpool.Pool, tenant uuid.UUID, clientID, role string) {
	t.Helper()
	if err := oauthclient.New(dbtest.NewAppPool(t)).GrantRole(context.Background(), tenant, clientID, role); err != nil {
		t.Fatalf("grant client role: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM user_roles WHERE tenant_id = $1`, tenant)
	})
}

// Uploading a control bundle takes the tenant admin role, for a client's
// token as for a person.
func TestOAuthClientUpload_RequiresAdminRole(t *testing.T) {
	s := setupOAuthTenantHTTP(t)
	for _, tc := range []struct {
		role string
		want int
	}{
		{"", http.StatusForbidden},
		{"viewer", http.StatusForbidden},
		{"control_owner", http.StatusForbidden},
		{"grc_engineer", http.StatusForbidden},
		{"admin", http.StatusCreated},
	} {
		t.Run("role="+tc.role, func(t *testing.T) {
			tenant := seedBoundTenant(t, s.admin)
			client, secret, err := s.clients.IssueForTenant(context.Background(), "it-role-"+uuid.NewString()[:8], tenant)
			if err != nil {
				t.Fatalf("IssueForTenant: %v", err)
			}
			if tc.role != "" {
				grantClientRole(t, s.admin, tenant, client.ClientID, tc.role)
			}
			bundleID := "it_role_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
			code, raw := uploadManualBundle(t, s, clientCredentialsToken(t, s, client.ClientID, secret), bundleID)
			if code != tc.want {
				t.Fatalf("upload: status %d body %s, want %d", code, raw, tc.want)
			}
			wantRows := 0
			if tc.want == http.StatusCreated {
				wantRows = 1
			}
			if n := countControlsByBundle(t, s.admin, bundleID, tenant); n != wantRows {
				t.Errorf("control rows = %d, want %d", n, wantRows)
			}
		})
	}
}

// A person holding only control_owner may not stage a sheet either.
func TestControlOwnerPersonImport_IsRefused(t *testing.T) {
	s := setupOAuthTenantHTTP(t)
	tenant := seedBoundTenant(t, s.admin)
	claims := testjwt.OwnerFor(tenant, []string{"control_owner"})
	claims.Subject = "user:" + liveroletest.Seed(t, tenant.String(), "control_owner").String()
	token := testjwt.MustMint(t, s.signer, oauthTenantIssuer, oauthTenantIssuer, claims)
	for _, path := range []string{"/v1/controls/imports/preview", "/v1/controls/imports"} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, s.server.URL+path, strings.NewReader(""))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s: status %d, want 403", path, resp.StatusCode)
		}
	}
}

// A revoke takes effect on a token already issued.
func TestOAuthClientUpload_RevokedRoleIsRefused(t *testing.T) {
	s := setupOAuthTenantHTTP(t)
	tenant := seedBoundTenant(t, s.admin)
	ctx := context.Background()
	client, secret, err := s.clients.IssueForTenant(ctx, "it-revoke-"+uuid.NewString()[:8], tenant)
	if err != nil {
		t.Fatalf("IssueForTenant: %v", err)
	}
	grantClientRole(t, s.admin, tenant, client.ClientID, "admin")
	token := clientCredentialsToken(t, s, client.ClientID, secret)
	if err := s.clients.RevokeRole(ctx, tenant, client.ClientID, "admin"); err != nil {
		t.Fatalf("RevokeRole: %v", err)
	}
	code, raw := uploadManualBundle(t, s, token, "it_revoked_"+strings.ReplaceAll(uuid.NewString()[:8], "-", ""))
	if code != http.StatusForbidden {
		t.Fatalf("upload after revoke: status %d body %s, want 403", code, raw)
	}
}

// Staging a control sheet takes admin or grc_engineer, for a client's token
// as for a person.
func TestOAuthClientImport_RequiresControlWriteRole(t *testing.T) {
	s := setupOAuthTenantHTTP(t)
	for _, tc := range []struct {
		role    string
		allowed bool
	}{
		{"", false},
		{"viewer", false},
		{"control_owner", false},
		{"grc_engineer", true},
		{"admin", true},
	} {
		t.Run("role="+tc.role, func(t *testing.T) {
			tenant := seedBoundTenant(t, s.admin)
			t.Cleanup(func() {
				for _, table := range []string{"control_import_rows", "control_import_batches"} {
					if _, err := s.admin.Exec(context.Background(), `DELETE FROM `+table+` WHERE tenant_id = $1`, tenant); err != nil {
						t.Logf("cleanup %s: %v", table, err)
					}
				}
			})
			client, secret, err := s.clients.IssueForTenant(context.Background(), "it-imp-"+uuid.NewString()[:8], tenant)
			if err != nil {
				t.Fatalf("IssueForTenant: %v", err)
			}
			if tc.role != "" {
				grantClientRole(t, s.admin, tenant, client.ClientID, tc.role)
			}
			token := clientCredentialsToken(t, s, client.ClientID, secret)
			for _, path := range []string{"/v1/controls/imports/preview", "/v1/controls/imports"} {
				var body bytes.Buffer
				mp := multipart.NewWriter(&body)
				part, err := mp.CreateFormFile("file", "sheet.csv")
				if err != nil {
					t.Fatalf("form file: %v", err)
				}
				_, _ = part.Write([]byte("id,title,description\nEX-1,Example control,Invented text\n"))
				_ = mp.WriteField("framework", "soc2")
				_ = mp.Close()
				req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, s.server.URL+path, &body)
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", mp.FormDataContentType())
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatalf("POST %s: %v", path, err)
				}
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if refused := resp.StatusCode == http.StatusForbidden; refused == tc.allowed {
					t.Errorf("POST %s: status %d body %s, allowed want %v", path, resp.StatusCode, raw, tc.allowed)
				}
				// Past the role check, the create is refused for the
				// framework this database has not loaded.
				if tc.allowed && resp.StatusCode != http.StatusOK && path == "/v1/controls/imports/preview" {
					t.Errorf("POST %s: status %d body %s", path, resp.StatusCode, raw)
				}
			}
		})
	}
}
