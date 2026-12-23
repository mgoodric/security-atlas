//go:build integration

// #3223: a person exchanges their own API key at /oauth/token for a
// short-lived access token that acts as them on /v1, capped by the key.
//
// Every request goes through the full HTTP chain (JWT middleware,
// revocation list, tenancy, module gates, OPA) over atlas_app, so RLS binds.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/test/bufconn"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const issuer3223 = "https://atlas.test"

type env3223 struct {
	inspector  *url.Userinfo
	admin, app *pgxpool.Pool
	srv        *api.Server
	keys       *apikeystore.Store
	tenant     string
	url        string
	// ahead is how far the key store's clock runs ahead of the wall clock.
	ahead atomic.Int64
}

func newEnv3223(t *testing.T) *env3223 {
	t.Helper()
	return newEnv3223With(t, 0)
}

// newEnv3223With is newEnv3223 with exchanged tokens living keyLifetime
// (zero is the real lifetime).
func newEnv3223With(t *testing.T, keyLifetime time.Duration) *env3223 {
	t.Helper()
	e := &env3223{admin: dbtest.NewMigratePool(t), app: dbtest.NewAppPool(t)}
	e.tenant = e.seedTenant(t)
	hasher, err := bearer.NewHasher([]byte("test-bearer-hash-key-at-least-32-bytes-long!!"))
	if err != nil {
		t.Fatalf("hasher: %v", err)
	}
	e.keys = apikeystore.NewStore(e.app, e.admin, hasher, time.Hour).
		WithClock(func() time.Time { return time.Now().UTC().Add(time.Duration(e.ahead.Load())) })

	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.Open: %v", err)
	}
	signer := tokensign.New(ks)

	e.srv = api.New(api.Config{RotationGrace: time.Hour, IngestService: ingest.New(e.app, anyPayload3211{})})
	e.srv.AttachDB(e.app)
	liveroletest.Attach(t, e.srv, e.app)
	e.srv.AttachJWTValidator(signer, revocation.New(e.app), issuer3223, issuer3223)
	handler := oauth.New(ks, oauth.Config{Issuer: issuer3223})
	tokens := oauth.NewTokenEndpoint(signer, nil, oauth.TokenEndpointConfig{
		Issuer: issuer3223, AuditPool: e.app, APIKeyTokenLifetime: keyLifetime,
	})
	tokens.AttachRevocationStore(revocation.New(e.app))
	handler.AttachTokenEndpoint(tokens)
	clients := oauthclient.New(e.app)
	handler.AttachIntrospectionEndpoint(oauth.NewIntrospectionEndpoint(signer, revocation.New(e.app), clients,
		oauth.IntrospectionEndpointConfig{Issuer: issuer3223}))
	client, secret, err := clients.Issue(context.Background(), "it-3223-"+uuid.NewString())
	if err != nil {
		t.Fatalf("issue client: %v", err)
	}
	e.inspector = url.UserPassword(client.ClientID, secret)
	e.srv.AttachOAuthHandler(handler)
	e.srv.AttachAPIKeyStore(e.keys)

	ts := httptest.NewServer(e.srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)
	e.url = ts.URL
	return e
}

func (e *env3223) seedTenant(t *testing.T) string {
	t.Helper()
	return dbtest.SeedTenant(t, e.admin,
		"evidence_audit_log", "evidence_records", "api_keys", "me_audit_log",
		"decision_audit_log", "user_roles", "users")
}

// person seeds a user holding roles and returns it with a sign-in token.
func (e *env3223) person(t *testing.T, tenant string, roles ...string) (uuid.UUID, string) {
	t.Helper()
	return liveroletest.Person(t, e.srv, tenant, roles...)
}

func (e *env3223) call(t *testing.T, method, path, token, contentType, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, e.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (e *env3223) want(t *testing.T, want int, name, method, path, token string) map[string]any {
	t.Helper()
	body := ""
	contentType := ""
	if method == http.MethodPost || method == http.MethodPatch {
		body, contentType = "{}", "application/json"
	}
	got, out := e.call(t, method, path, token, contentType, body)
	if got != want {
		t.Errorf("%s: %s %s = %d %v; want %d", name, method, path, got, out, want)
	}
	return out
}

func (e *env3223) issue(t *testing.T, session, body string) (id, key string) {
	t.Helper()
	status, out := e.call(t, http.MethodPost, "/v1/me/api-keys", session, "application/json", body)
	if status != http.StatusCreated {
		t.Fatalf("issue %s = %d %v; want 201", body, status, out)
	}
	id, _ = out["id"].(string)
	key, _ = out["bearer_token"].(string)
	return id, key
}

func (e *env3223) exchange(t *testing.T, form url.Values) (int, map[string]any) {
	t.Helper()
	return e.call(t, http.MethodPost, "/oauth/token", "", "application/x-www-form-urlencoded", form.Encode())
}

func keyForm(key string) url.Values {
	return url.Values{
		"grant_type":         {oauth.GrantTypeTokenExchange},
		"subject_token_type": {oauth.SubjectTokenTypeAPIKey},
		"subject_token":      {key},
	}
}

func (e *env3223) token(t *testing.T, key string) string {
	t.Helper()
	status, out := e.exchange(t, keyForm(key))
	tok, _ := out["access_token"].(string)
	if status != http.StatusOK || tok == "" {
		t.Fatalf("exchange = %d %v; want 200 with access_token", status, out)
	}
	return tok
}

func (e *env3223) refused(t *testing.T, name, key string) {
	t.Helper()
	status, out := e.exchange(t, keyForm(key))
	if status != http.StatusUnauthorized || out["error"] != "invalid_grant" || out["access_token"] != nil {
		t.Errorf("%s: exchange = %d %v; want 401 invalid_grant", name, status, out)
	}
}

// storeKey issues a key straight through the store, for shapes no route mints.
func (e *env3223) storeKey(t *testing.T, tenant string, in apikeystore.IssueInput) (string, string) {
	t.Helper()
	cred, key, err := e.keys.Issue(dbtest.WithTenantCtx(t, tenant), tenant, in, apikeystore.Actor{})
	if err != nil {
		t.Fatalf("store issue: %v", err)
	}
	return cred.ID, key
}

const hour3223 = `{"ttl_seconds":3600}`

func TestAPIKeyExchange3223_TokenWorksAndRawKeyDoesNot(t *testing.T) {
	e := newEnv3223(t)
	user, session := e.person(t, e.tenant, "grc_engineer")
	_, key := e.issue(t, session, `{"ttl_seconds":7200,"label":"assistant","roles":["grc_engineer"]}`)

	e.want(t, http.StatusUnauthorized, "raw key", http.MethodGet, "/v1/risks", key)

	status, out := e.exchange(t, keyForm(key))
	if status != http.StatusOK {
		t.Fatalf("exchange = %d %v", status, out)
	}
	if got := out["expires_in"]; got != float64(3600) {
		t.Errorf("expires_in = %v; want 3600", got)
	}
	tok := out["access_token"].(string)
	e.want(t, http.StatusOK, "exchanged token", http.MethodGet, "/v1/risks", tok)
	me := e.want(t, http.StatusOK, "exchanged token", http.MethodGet, "/v1/me", tok)
	if me["user_id"] != user.String() {
		t.Errorf("/v1/me user_id = %v; want the key's owner %s", me["user_id"], user)
	}

	// A key expiring sooner shortens the token.
	_, short := e.issue(t, session, `{"ttl_seconds":120}`)
	_, out = e.exchange(t, keyForm(short))
	if got, _ := out["expires_in"].(float64); got <= 0 || got > 120 {
		t.Errorf("expires_in for a 120s key = %v; want 1..120", got)
	}
}

func TestAPIKeyExchange3223_IssueRules(t *testing.T) {
	e := newEnv3223(t)
	_, viewer := e.person(t, e.tenant, "viewer")
	_, adminSession := e.person(t, e.tenant, "admin")
	_, owner := e.person(t, e.tenant, "control_owner", "grc_engineer")

	for name, c := range map[string]struct {
		session, body string
		want          int
	}{
		"role not held":  {viewer, `{"ttl_seconds":60,"roles":["admin"]}`, http.StatusForbidden},
		"unknown role":   {adminSession, `{"ttl_seconds":60,"roles":["root"]}`, http.StatusForbidden},
		"no ttl":         {viewer, `{}`, http.StatusBadRequest},
		"over 90 days":   {viewer, `{"ttl_seconds":7776001}`, http.StatusBadRequest},
		"unknown field":  {viewer, `{"ttl_seconds":60,"is_admin":true}`, http.StatusBadRequest},
		"exactly 90d ok": {viewer, `{"ttl_seconds":7776000}`, http.StatusCreated},
	} {
		if got, out := e.call(t, http.MethodPost, "/v1/me/api-keys", c.session, "application/json", c.body); got != c.want {
			t.Errorf("%s: issue = %d %v; want %d", name, got, out, c.want)
		}
	}

	for session, want := range map[string]string{adminSession: "viewer", owner: "control_owner"} {
		_, out := e.call(t, http.MethodPost, "/v1/me/api-keys", session, "application/json", hour3223)
		if roles, _ := out["roles"].([]any); len(roles) != 1 || roles[0] != want {
			t.Errorf("default roles = %v; want [%s]", out["roles"], want)
		}
	}

	_, capped := e.person(t, e.tenant, "viewer")
	var first string
	for i := range 10 {
		id, _ := e.issue(t, capped, hour3223)
		if i == 0 {
			first = id
		}
	}
	if got, _ := e.call(t, http.MethodPost, "/v1/me/api-keys", capped, "application/json", hour3223); got != http.StatusConflict {
		t.Errorf("11th key = %d; want 409", got)
	}
	e.want(t, http.StatusNoContent, "revoke own", http.MethodDelete, "/v1/me/api-keys/"+first, capped)
	e.issue(t, capped, hour3223)
}

// A command-line login's token is stamped by the device grant; it cannot
// create a key.
func TestAPIKeyExchange3223_DeviceFlowTokenCannotIssue(t *testing.T) {
	e := newEnv3223(t)
	user := liveroletest.Seed(t, e.tenant, "admin")
	claims := testjwt.OwnerFor(uuid.MustParse(e.tenant), []string{"admin"})
	claims.Subject = "user:" + user.String()
	claims.IDPIssuer = oauth.MachineIDPIssuer
	cli := e.srv.IssueTestJWT(t, claims)
	if got, out := e.call(t, http.MethodPost, "/v1/me/api-keys", cli, "application/json", hour3223); got != http.StatusForbidden {
		t.Errorf("device-flow token issue = %d %v; want 403", got, out)
	}
}

// Rotating hands the successor's secret to the caller, so a personal key is
// never rotated, by its owner or by anyone else.
func TestAPIKeyExchange3223_PersonalKeyCannotBeRotated(t *testing.T) {
	e := newEnv3223(t)
	_, owner := e.person(t, e.tenant, "admin")
	_, otherAdmin := e.person(t, e.tenant, "admin")
	id, _ := e.issue(t, owner, hour3223)
	for name, session := range map[string]string{"owner": owner, "other admin": otherAdmin} {
		got, out := e.call(t, http.MethodPost, "/v1/admin/credentials/"+id+"/rotate", session, "", "")
		if got != http.StatusForbidden || out["bearer_token"] != nil {
			t.Errorf("%s rotate = %d %v; want 403 and no secret", name, got, out["error"])
		}
	}
	// A super-admin skips the handler's ownership check; the store refuses.
	_, plain, _, err := e.keys.Rotate(dbtest.WithTenantCtx(t, e.tenant), e.tenant,
		uuid.MustParse(strings.TrimPrefix(id, "key_")), apikeystore.Actor{})
	if !errors.Is(err, apikeystore.ErrPersonalKeyNotRotatable) || plain != "" {
		t.Errorf("store rotate err = %v; want ErrPersonalKeyNotRotatable", err)
	}
}

func TestAPIKeyExchange3223_IntrospectionAfterRevoke(t *testing.T) {
	e := newEnv3223(t)
	_, session := e.person(t, e.tenant, "viewer")
	id, key := e.issue(t, session, hour3223)
	tok := e.token(t, key)
	active := func() any {
		t.Helper()
		u, err := url.Parse(e.url + "/oauth/introspect")
		if err != nil {
			t.Fatalf("url: %v", err)
		}
		u.User = e.inspector
		resp, err := http.PostForm(u.String(), url.Values{"token": {tok}})
		if err != nil {
			t.Fatalf("introspect: %v", err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode %d: %v", resp.StatusCode, err)
		}
		return out["active"]
	}
	if got := active(); got != true {
		t.Fatalf("active before revoke = %v; want true", got)
	}
	e.want(t, http.StatusNoContent, "revoke", http.MethodDelete, "/v1/me/api-keys/"+id, session)
	if got := active(); got != false {
		t.Errorf("active after revoke = %v; want false", got)
	}
}

func TestAPIKeyExchange3223_Refusals(t *testing.T) {
	e := newEnv3223(t)
	user, session := e.person(t, e.tenant, "admin")

	e.refused(t, "unknown key", "atlas_no_such_key")
	_, unbound := e.storeKey(t, e.tenant, apikeystore.IssueInput{})
	e.refused(t, "unbound key", unbound)
	_, recovery := e.storeKey(t, e.tenant, apikeystore.IssueInput{IsAdmin: true, TTL: time.Hour, Purpose: "bootstrap-recovery"})
	e.refused(t, "bootstrap-recovery key", recovery)
	_, sync := e.storeKey(t, e.tenant, apikeystore.IssueInput{Purpose: "policy-sync"})
	e.refused(t, "policy-sync key", sync)
	_, boundSync := e.storeKey(t, e.tenant, apikeystore.IssueInput{Purpose: "policy-sync", IssuedBy: &user})
	e.refused(t, "bound policy-sync key", boundSync)
	_, feed := e.storeKey(t, e.tenant, apikeystore.IssueInput{AllowedKinds: []string{"calendar.read.v1"}, IssuedBy: &user})
	e.refused(t, "calendar feed key", feed)
	_, kinds := e.storeKey(t, e.tenant, apikeystore.IssueInput{AllowedKinds: []string{kind3211}, IssuedBy: &user})
	e.refused(t, "kind-restricted key", kinds)
	_, flagged := e.storeKey(t, e.tenant, apikeystore.IssueInput{IsAdmin: true, IssuedBy: &user})
	e.refused(t, "admin-flagged key", flagged)
	_, approver := e.storeKey(t, e.tenant, apikeystore.IssueInput{IsApprover: true, IssuedBy: &user})
	e.refused(t, "approver-flagged key", approver)

	revokedID, revoked := e.issue(t, session, hour3223)
	e.want(t, http.StatusNoContent, "revoke", http.MethodDelete, "/v1/me/api-keys/"+revokedID, session)
	e.refused(t, "revoked key", revoked)

	_, expired := e.issue(t, session, `{"ttl_seconds":60}`)
	e.ahead.Store(int64(2 * time.Minute))
	e.refused(t, "expired key", expired)
	e.ahead.Store(0)

	oldID, old := e.issue(t, session, `{"ttl_seconds":86400}`)
	uid := uuid.MustParse(strings.TrimPrefix(oldID, "key_"))
	if _, err := e.admin.Exec(context.Background(), `UPDATE api_keys SET retires_at = now() - interval '1 minute' WHERE id = $1`, uid); err != nil {
		t.Fatalf("retire: %v", err)
	}
	e.refused(t, "retired key", old)

	_, orphan := e.issue(t, session, hour3223)
	if _, err := e.admin.Exec(context.Background(), `UPDATE users SET status = 'disabled' WHERE id = $1`, user); err != nil {
		t.Fatalf("disable: %v", err)
	}
	e.refused(t, "deactivated owner", orphan)
}

func TestAPIKeyExchange3223_CapAndLiveRoles(t *testing.T) {
	e := newEnv3223(t)
	user, session := e.person(t, e.tenant, "admin")
	_, capped := e.issue(t, session, `{"ttl_seconds":3600,"roles":["viewer"]}`)
	_, full := e.issue(t, session, `{"ttl_seconds":3600,"roles":["admin"]}`)
	cappedTok, fullTok := e.token(t, capped), e.token(t, full)

	// Two admin reads: one gated by the handler's requireAdmin, one by OPA.
	for _, path := range []string{"/v1/admin/credentials", "/v1/admin/users"} {
		e.want(t, http.StatusOK, "uncapped admin key", http.MethodGet, path, fullTok)
		e.want(t, http.StatusForbidden, "admin key capped to viewer", http.MethodGet, path, cappedTok)
	}
	e.want(t, http.StatusOK, "capped key still reads", http.MethodGet, "/v1/risks", cappedTok)
	e.want(t, http.StatusForbidden, "capped key cannot write", http.MethodPost, "/v1/risks", cappedTok)
	me := e.want(t, http.StatusOK, "capped me", http.MethodGet, "/v1/me", cappedTok)
	if roles, _ := me["roles"].([]any); len(roles) != 1 || roles[0] != "viewer" {
		t.Errorf("capped /v1/me roles = %v; want [viewer]", me["roles"])
	}

	if _, err := e.admin.Exec(context.Background(), `DELETE FROM user_roles WHERE user_id = $1::text`, user); err != nil {
		t.Fatalf("remove roles: %v", err)
	}
	e.want(t, http.StatusForbidden, "role removed", http.MethodGet, "/v1/admin/credentials", fullTok)
	e.want(t, http.StatusForbidden, "role removed", http.MethodGet, "/v1/risks", cappedTok)
}

func TestAPIKeyExchange3223_RevocationEndsIssuedTokens(t *testing.T) {
	e := newEnv3223(t)
	user, session := e.person(t, e.tenant, "grc_engineer")
	_, adminSession := e.person(t, e.tenant, "admin")
	live := func(name string) (string, string) {
		t.Helper()
		id, key := e.issue(t, session, hour3223)
		tok := e.token(t, key)
		e.want(t, http.StatusOK, name+" before", http.MethodGet, "/v1/me", tok)
		return id, tok
	}

	id, tok := live("self revoke")
	_, otherTok := live("untouched key")
	e.want(t, http.StatusNoContent, "self revoke", http.MethodDelete, "/v1/me/api-keys/"+id, session)
	e.want(t, http.StatusUnauthorized, "self revoke", http.MethodGet, "/v1/me", tok)
	e.want(t, http.StatusOK, "other key's token", http.MethodGet, "/v1/me", otherTok)

	id, tok = live("admin revoke")
	e.want(t, http.StatusNoContent, "admin revoke", http.MethodPost, "/v1/admin/credentials/"+id+"/revoke", adminSession)
	e.want(t, http.StatusUnauthorized, "admin revoke", http.MethodGet, "/v1/me", tok)

	id, tok = live("delete")
	if _, err := e.admin.Exec(context.Background(), `DELETE FROM api_keys WHERE id = $1`, strings.TrimPrefix(id, "key_")); err != nil {
		t.Fatalf("delete key: %v", err)
	}
	e.want(t, http.StatusUnauthorized, "deleted key", http.MethodGet, "/v1/me", tok)

	// Deactivation and tenant removal both go through users.RevokeAccess.
	_, tok = live("deactivation")
	ctx := dbtest.WithTenantCtx(t, e.tenant)
	tx, err := e.app.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		t.Fatalf("apply tenant: %v", err)
	}
	if err := users.RevokeAccess(ctx, dbx.New(tx), uuid.MustParse(e.tenant), user); err != nil {
		t.Fatalf("revoke access: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	e.want(t, http.StatusUnauthorized, "deactivated owner", http.MethodGet, "/v1/me", tok)
}

// #3268: a key capped to both audit-log roles reads the unified log for an
// owner who holds neither as a user_roles row, only admin.
func TestAPIKeyExchange3223_TwoRoleCapReadsUnifiedLog(t *testing.T) {
	e := newEnv3223(t)
	_, session := e.person(t, e.tenant, "admin")
	_, key := e.issue(t, session, `{"ttl_seconds":3600,"roles":["auditor","grc_engineer"]}`)
	tok := e.token(t, key)

	const window = "from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z"
	e.want(t, http.StatusOK, "unified log", http.MethodGet, "/v1/admin/audit-log/unified?"+window, tok)
	e.want(t, http.StatusOK, "unified export", http.MethodGet, "/v1/admin/audit-log/export?format=csv&"+window, tok)
}

func TestAPIKeyExchange3223_TokenCannotOutgrowItsKey(t *testing.T) {
	e := newEnv3223(t)
	_, session := e.person(t, e.tenant, "admin")
	id, key := e.issue(t, session, `{"ttl_seconds":3600,"roles":["admin"]}`)
	tok := e.token(t, key)

	status, out := e.exchange(t, url.Values{
		"grant_type":             {oauth.GrantTypeTokenExchange},
		"subject_token_type":     {oauth.SubjectTokenTypeJWT},
		"subject_token":          {tok},
		"atlas:target_tenant_id": {e.tenant},
	})
	if status != http.StatusUnauthorized || out["access_token"] != nil {
		t.Errorf("re-exchange = %d %v; want 401", status, out)
	}

	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/v1/me/api-keys"},
		{http.MethodDelete, "/v1/me/api-keys/" + id},
		{http.MethodPost, "/v1/admin/credentials"},
		{http.MethodPost, "/v1/admin/credentials/" + id + "/rotate"},
		{http.MethodPost, "/v1/admin/scim-credentials"},
		{http.MethodPost, "/v1/admin/install/reset-bootstrap"},
		{http.MethodPost, "/v1/admin/users/invites"},
		{http.MethodPost, "/v1/admin/users/invites/00000000-0000-0000-0000-000000000001/reissue"},
		{http.MethodPost, "/v1/admin/users/assign"},
		{http.MethodPatch, "/v1/admin/users/00000000-0000-0000-0000-000000000001/roles"},
		{http.MethodPost, "/v1/admin/group-role-mappings"},
		{http.MethodPatch, "/v1/admin/sso"},
		{http.MethodPut, "/v1/admin/llm-routing"},
		{http.MethodPatch, "/v1/admin/features/policy.enabled"},
		{http.MethodPut, "/v1/controls/imports/settings"},
		{http.MethodPatch, "/v1/tenants/00000000-0000-0000-0000-000000000001"},
		{http.MethodPost, "/v1/audit-periods/00000000-0000-0000-0000-000000000001/auditors"},
		{http.MethodDelete, "/v1/audit-periods/00000000-0000-0000-0000-000000000001/auditors/00000000-0000-0000-0000-000000000002"},
		{http.MethodPost, "/v1/calendar/subscription"},
		{http.MethodPost, "/oauth/device_authorization/approve"},
	} {
		e.want(t, http.StatusForbidden, "admin-capped key token", c.method, c.path, tok)
	}
}

func TestAPIKeyExchange3223_TenantIsolation(t *testing.T) {
	e := newEnv3223(t)
	other := e.seedTenant(t)
	_, session := e.person(t, e.tenant, "admin")
	_, otherAdmin := e.person(t, other, "admin")
	id, key := e.issue(t, session, `{"ttl_seconds":3600,"roles":["admin"]}`)
	tok := e.token(t, key)

	form := keyForm(key)
	form.Set("atlas:target_tenant_id", other)
	if status, out := e.exchange(t, form); status != http.StatusForbidden || out["access_token"] != nil {
		t.Errorf("exchange into another tenant = %d %v; want 403", status, out)
	}

	list := e.want(t, http.StatusOK, "own list", http.MethodGet, "/v1/admin/credentials", tok)
	items, _ := list["items"].([]any)
	for _, it := range items {
		if got := it.(map[string]any)["tenant_id"]; got != e.tenant {
			t.Errorf("token listed a key of tenant %v", got)
		}
	}
	otherList := e.want(t, http.StatusOK, "other list", http.MethodGet, "/v1/admin/credentials", otherAdmin)
	if items, _ := otherList["items"].([]any); len(items) != 0 {
		t.Errorf("other tenant sees %d keys; want 0", len(items))
	}
	e.want(t, http.StatusNotFound, "cross-tenant self revoke", http.MethodDelete, "/v1/me/api-keys/"+id, otherAdmin)
	e.want(t, http.StatusNotFound, "cross-tenant admin revoke", http.MethodPost, "/v1/admin/credentials/"+id+"/revoke", otherAdmin)
	e.want(t, http.StatusOK, "still live", http.MethodGet, "/v1/me", tok)

	// Another person in the same tenant cannot revoke it either.
	_, peer := e.person(t, e.tenant, "admin")
	e.want(t, http.StatusNotFound, "peer self revoke", http.MethodDelete, "/v1/me/api-keys/"+id, peer)
}

func TestAPIKeyExchange3223_GRPCRefusesPersonalKey(t *testing.T) {
	e := newEnv3223(t)
	_, session := e.person(t, e.tenant, "viewer")
	_, key := e.issue(t, session, hour3223)

	listener := bufconn.Listen(1 << 20)
	go func() { _ = e.srv.GRPC.Serve(listener) }()
	t.Cleanup(func() { e.srv.GRPC.GracefulStop(); _ = listener.Close() })
	h := &env3211{tenant: e.tenant, h: &testHarness{
		srv:    e.srv,
		dialer: func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) },
		tenant: e.tenant,
	}}
	h.requirePush(t, codes.PermissionDenied, "personal key", key)
}

func TestAPIKeyExchange3223_FailuresAreRateLimited(t *testing.T) {
	e := newEnv3223(t)
	for i := range oauth.APIKeyExchangeRatePerMin {
		if status, _ := e.exchange(t, keyForm("atlas_guess")); status != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d; want 401", i+1, status)
		}
	}
	if status, _ := e.exchange(t, keyForm("atlas_guess")); status != http.StatusTooManyRequests {
		t.Errorf("attempt past the limit = %d; want 429", status)
	}
}

func TestAPIKeyExchange3223_Audit(t *testing.T) {
	e := newEnv3223(t)
	user, session := e.person(t, e.tenant, "viewer")
	id, key := e.issue(t, session, hour3223)
	tok := e.token(t, key)
	e.want(t, http.StatusNoContent, "revoke", http.MethodDelete, "/v1/me/api-keys/"+id, session)

	rows, err := e.admin.Query(context.Background(),
		`SELECT action, user_id, before::text || after::text FROM me_audit_log
		  WHERE tenant_id = $1 AND action LIKE 'api_key_%' ORDER BY occurred_at`, e.tenant)
	if err != nil {
		t.Fatalf("query audit: %v", err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action, blob string
		var actor uuid.UUID
		if err := rows.Scan(&action, &actor, &blob); err != nil {
			t.Fatalf("scan: %v", err)
		}
		actions = append(actions, action)
		if actor != user {
			t.Errorf("%s: actor = %s; want %s", action, actor, user)
		}
		if strings.Contains(blob, key) || strings.Contains(blob, tok) {
			t.Errorf("%s: audit row carries the key or the token", action)
		}
	}
	if got, want := strings.Join(actions, ","), "api_key_issue,api_key_exchange,api_key_revoke"; got != want {
		t.Errorf("audit actions = %s; want %s", got, want)
	}
}
