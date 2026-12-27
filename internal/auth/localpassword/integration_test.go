//go:build integration

// #3226: local password change and reset against real Postgres with RLS. Every
// request goes through the production router: jwtmw with the revocation store,
// tenancy, authz (the embedded rego bundle with DB-backed roles), the real
// handlers, token exchange and introspection. The app pool is atlas_app.
//
// Run with: go test -tags=integration ./internal/auth/localpassword/...
package localpassword_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const (
	issuer  = "https://atlas.example.test"
	oldPass = "correct horse battery staple"
	newPass = "an entirely different passphrase"
)

var app, admin *pgxpool.Pool

func TestMain(m *testing.M) {
	appURL, adminURL := os.Getenv("DATABASE_URL_APP"), os.Getenv("DATABASE_URL")
	if appURL == "" || adminURL == "" {
		os.Stderr.WriteString("DATABASE_URL_APP / DATABASE_URL not set; skipping localpassword integration tests\n")
		os.Exit(0)
	}
	var err error
	if app, err = pgxpool.New(context.Background(), appURL); err != nil {
		panic(err)
	}
	if admin, err = pgxpool.New(context.Background(), adminURL); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

type stack struct {
	signer  *tokensign.Signer
	handler http.Handler
	store   *localpassword.Store
	// inspector authenticates introspection calls.
	clientID, clientSecret string
	nextIP                 *atomic.Int32
	// between runs once, inside the next sign-in or token mint, after its
	// checks and before its token is signed (#3285).
	between *atomic.Pointer[func()]
}

// fire runs the armed between hook, if any.
func fire(between *atomic.Pointer[func()]) {
	if f := between.Swap(nil); f != nil {
		(*f)()
	}
}

type hookedResolver struct {
	oauth.UserResolver
	between *atomic.Pointer[func()]
}

func (h hookedResolver) ResolveForOAuth(ctx context.Context, userID, tenantID uuid.UUID) (oauth.UserIdentity, error) {
	fire(h.between)
	return h.UserResolver.ResolveForOAuth(ctx, userID, tenantID)
}

func hasher(t *testing.T) *bearer.Hasher {
	t.Helper()
	h, err := bearer.NewHasher([]byte("test-bearer-hash-key-32-bytes-ok!!"))
	if err != nil {
		t.Fatalf("NewHasher: %v", err)
	}
	return h
}

// newStack builds a server. Each call has its own rate limiters.
func newStack(t *testing.T) stack {
	t.Helper()
	return newStackWith(t, nil)
}

// newStackWith is newStack with the store's super-admin guard replaced; nil
// keeps the real one.
func newStackWith(t *testing.T, guard localpassword.SuperAdmins) stack {
	t.Helper()
	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore: %v", err)
	}
	signer := tokensign.New(ks)
	engine, err := authz.NewEngine(context.Background(), authz.NewDBRolesResolver(app))
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	revoked := revocation.New(app)
	clients := oauthclient.New(app)
	client, secret, err := clients.Issue(context.Background(), "it-3226-"+uuid.NewString()[:8])
	if err != nil {
		t.Fatalf("issue client: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM oauth_clients WHERE client_id = $1`, client.ClientID)
	})

	tokens := oauth.NewTokenEndpoint(signer, clients, oauth.TokenEndpointConfig{Issuer: issuer, RatePerMinute: 600})
	tokens.AttachRevocationStore(revoked)
	as := oauth.New(ks, oauth.Config{Issuer: issuer})
	as.AttachTokenEndpoint(tokens)
	between := &atomic.Pointer[func()]{}
	// Token exchange and device approval ask this between their checks and
	// the mint. Nobody in these tests is a super admin through it.
	confirm := superadmin.CheckerFunc(func(context.Context, uuid.UUID) (bool, error) {
		fire(between)
		return false, nil
	})
	tokens.AttachSuperAdminChecker(confirm)
	resolver := hookedResolver{oauth.NewDBUserResolverWithAuthPool(app, admin), between}
	codes := oauthcode.New(app)
	tokens.AttachAuthCodeStore(codes)
	as.AttachAuthorizeEndpoint(oauth.NewAuthorizeEndpoint(oauth.AuthorizeEndpointConfig{
		Codes: codes, Clients: clients, Sessions: sessions.NewStore(app, time.Hour), Users: resolver, Issuer: issuer,
	}))
	devices := oauth.NewDeviceCodeStore(app)
	tokens.AttachDeviceCodeStore(devices)
	as.AttachDeviceAuthorizationEndpoint(oauth.NewDeviceAuthorizationEndpoint(clients, devices,
		oauth.DeviceAuthorizationConfig{Issuer: issuer, PublicURL: issuer}))
	as.AttachDeviceApprovalEndpoint(oauth.NewDeviceApprovalEndpoint(devices,
		oauth.DeviceApprovalConfig{SuperAdmins: confirm, Roles: authz.NewDBRolesResolver(app)}))
	as.AttachIntrospectionEndpoint(oauth.NewIntrospectionEndpoint(signer, revoked, clients,
		oauth.IntrospectionEndpointConfig{Issuer: issuer}))

	if guard == nil {
		guard = superadmin.NewDBChecker(admin)
	}
	store := localpassword.NewStore(app, hasher(t), guard)
	srv := api.New(api.Config{})
	srv.AttachDB(app)
	srv.AttachAuthPool(admin)
	keyHasher := hasher(t)
	srv.AttachAPIKeyStore(apikeystore.NewStore(app, admin, keyHasher, 0))
	// As cmd/atlas wires it, so a calendar feed token reaches api_keys.
	if _, err := srv.AttachCredstorePersistence(apikeystore.NewPersister(app, admin, keyHasher)); err != nil {
		t.Fatalf("credstore persistence: %v", err)
	}
	srv.AttachAuthz(engine, nil)
	srv.AttachJWTValidator(signer, revoked, issuer, issuer)
	srv.AttachOAuthHandler(as)
	srv.AttachAuthHandler(authapi.New(nil, users.NewStore(app), sessions.NewStore(app, time.Hour), false,
		&authapi.LocalASConfig{Signer: signer, Resolver: resolver, Issuer: issuer}))
	srv.AttachLocalPasswords(store)
	return stack{
		signer: signer, handler: srv.HTTPHandlerForTests(), store: store,
		clientID: client.ClientID, clientSecret: secret, nextIP: &atomic.Int32{}, between: between,
	}
}

func exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func str(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := admin.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	return s
}

func seedTenant(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	exec(t, `INSERT INTO tenants (id, name) VALUES ($1, $2)`, id, "test-3226-"+id.String()[:8])
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = admin.Exec(ctx, `DELETE FROM user_session_cutoffs WHERE user_id IN (SELECT id FROM users WHERE tenant_id = $1)`, id)
		_, _ = admin.Exec(ctx, `DELETE FROM super_admins WHERE user_id IN (SELECT id FROM users WHERE tenant_id = $1)`, id)
		for _, table := range []string{"local_password_resets", "sessions", "local_credentials", "user_roles", "me_audit_log", "users"} {
			_, _ = admin.Exec(ctx, `DELETE FROM `+table+` WHERE tenant_id = $1`, id)
		}
		_, _ = admin.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, id)
	})
	return id
}

type person struct {
	id     uuid.UUID
	tenant uuid.UUID
	role   authz.Role
	email  string
}

func member(t *testing.T, tenant uuid.UUID, role authz.Role) person {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	email := uuid.NewString() + "@example.test"
	u, err := users.NewStore(app).CreateLocal(ctx, users.CreateLocalInput{
		TenantID: tenant, Email: email, DisplayName: "M", Password: oldPass,
	})
	if err != nil {
		t.Fatalf("CreateLocal: %v", err)
	}
	exec(t, `INSERT INTO user_roles (tenant_id, user_id, role) VALUES ($1, $2, $3)`, tenant, u.ID.String(), string(role))
	return person{id: u.ID, tenant: tenant, role: role, email: email}
}

// token signs one more session for p.
func (s stack) token(t *testing.T, p person, mutate ...func(*jwt.AtlasClaims)) string {
	t.Helper()
	now := time.Now()
	claims := jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer, Subject: "user:" + p.id.String(), Audience: []string{issuer},
			ExpiresAt: now.Add(time.Hour).Unix(), IssuedAt: now.Unix(), NotBefore: now.Unix(), ID: uuid.NewString(),
		},
		IDPIssuer:        "local",
		CurrentTenantID:  p.tenant,
		AvailableTenants: []uuid.UUID{p.tenant},
		Roles:            map[uuid.UUID][]string{p.tenant: {string(p.role)}},
		WebSignIn:        true,
	}
	// As a real sign-in does.
	version, err := revocation.New(app).SessionVersion(context.Background(), p.id)
	if err != nil {
		t.Fatalf("SessionVersion: %v", err)
	}
	claims.SessionVersion = version
	for _, m := range mutate {
		m(&claims)
	}
	tok, err := s.signer.Sign(context.Background(), claims)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return tok
}

func (s stack) send(req *http.Request) *httptest.ResponseRecorder {
	// A fresh source IP per request, so only the per-user limit applies
	// unless a test pins one.
	n := s.nextIP.Add(1)
	req.RemoteAddr = net.JoinHostPort("10.1.0."+strconv.Itoa(int(n)%250+1), "40000")
	rr := httptest.NewRecorder()
	s.handler.ServeHTTP(rr, req)
	return rr
}

func (s stack) do(bearerToken, method, path string, body any) *httptest.ResponseRecorder {
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(buf))
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}
	return s.send(req)
}

func (s stack) form(path string, v url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return s.send(req)
}

func (s stack) change(bearerToken, current, next string) *httptest.ResponseRecorder {
	return s.do(bearerToken, http.MethodPost, "/v1/me/password",
		map[string]string{"current_password": current, "new_password": next})
}

func (s stack) reset(token, pass string) *httptest.ResponseRecorder {
	return s.do("", http.MethodPost, "/auth/local/reset", map[string]string{"token": token, "password": pass})
}

func (s stack) login(p person, pass string) int {
	return s.do("", http.MethodPost, "/auth/local/login",
		map[string]string{"tenant_id": p.tenant.String(), "email": p.email, "password": pass}).Code
}

func (s stack) me(bearerToken string) int {
	return s.do(bearerToken, http.MethodGet, "/v1/me", nil).Code
}

func (s stack) exchange(bearerToken string, tenant uuid.UUID) *httptest.ResponseRecorder {
	return s.form("/oauth/token", url.Values{
		"grant_type":             {oauth.GrantTypeTokenExchange},
		"subject_token":          {bearerToken},
		"subject_token_type":     {oauth.SubjectTokenTypeJWT},
		"atlas:target_tenant_id": {tenant.String()},
	})
}

func (s stack) active(t *testing.T, bearerToken string) bool {
	t.Helper()
	rr := s.form("/oauth/introspect", url.Values{
		"token": {bearerToken}, "client_id": {s.clientID}, "client_secret": {s.clientSecret},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("introspect = %d %s", rr.Code, rr.Body.String())
	}
	var out struct {
		Active bool `json:"active"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out.Active
}

type issued struct {
	Token string `json:"token"`
}

func (s stack) issue(bearerToken string, target uuid.UUID) *httptest.ResponseRecorder {
	return s.do(bearerToken, http.MethodPost, "/v1/admin/users/"+target.String()+"/password-reset", nil)
}

func (s stack) link(t *testing.T, bearerToken string, target uuid.UUID) string {
	t.Helper()
	rr := s.issue(bearerToken, target)
	if rr.Code != http.StatusCreated {
		t.Fatalf("issue = %d %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var out issued
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out.Token
}

func expect(t *testing.T, what string, rr *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rr.Code != want {
		t.Fatalf("%s = %d %s, want %d", what, rr.Code, rr.Body.String(), want)
	}
}

func audits(t *testing.T, tenant uuid.UUID, action string) string {
	t.Helper()
	return str(t, `SELECT count(*)::text FROM me_audit_log WHERE tenant_id = $1 AND action = $2`, tenant, action)
}

func TestChangeKeepsThisSessionAndEndsTheOthers(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	mine, other := s.token(t, p), s.token(t, p)

	// A DB session row and a device code approved before the change.
	sess := "it3226-" + uuid.NewString()
	exec(t, `INSERT INTO sessions (id, tenant_id, user_id, expires_at) VALUES ($1, $2, $3, now() + interval '1 hour')`,
		sess, tenant, p.id)
	device := "it3226-" + uuid.NewString()
	exec(t, `INSERT INTO oauth_device_codes (device_code, user_code, client_id, expires_at, approved_at, approved_by_user_id)
		VALUES ($1, $2, 'cli', now() + interval '5 minutes', now(), $3)`, device, device[:20], p.id)
	t.Cleanup(func() { exec(t, `DELETE FROM oauth_device_codes WHERE device_code = $1`, device) })

	var profile struct {
		Has bool `json:"has_local_password"`
	}
	rr := s.do(mine, http.MethodGet, "/v1/me", nil)
	expect(t, "GET /v1/me", rr, http.StatusOK)
	if err := json.Unmarshal(rr.Body.Bytes(), &profile); err != nil || !profile.Has {
		t.Fatalf("has_local_password = %v (%v) body %s", profile.Has, err, rr.Body.String())
	}

	expect(t, "wrong current", s.change(mine, "not the password at all", newPass), http.StatusForbidden)
	expect(t, "weak new", s.change(mine, oldPass, "short"), http.StatusUnprocessableEntity)
	if got := s.me(other); got != http.StatusOK {
		t.Fatalf("a refused change ended a session: %d", got)
	}
	expect(t, "change", s.change(mine, oldPass, newPass), http.StatusNoContent)

	if got := s.me(mine); got != http.StatusOK {
		t.Errorf("own session = %d, want 200", got)
	}
	if got := s.me(other); got != http.StatusUnauthorized {
		t.Errorf("other session = %d, want 401", got)
	}
	expect(t, "exchange other", s.exchange(other, tenant), http.StatusUnauthorized)
	expect(t, "exchange mine", s.exchange(mine, tenant), http.StatusOK)
	if s.active(t, other) {
		t.Error("introspection reports the ended token active")
	}
	if !s.active(t, mine) {
		t.Error("introspection reports the kept token inactive")
	}
	if n := str(t, `SELECT count(*)::text FROM sessions WHERE id = $1 AND revoked_at IS NOT NULL`, sess); n != "1" {
		t.Error("the session row was not revoked")
	}
	if n := str(t, `SELECT count(*)::text FROM oauth_device_codes WHERE device_code = $1 AND consumed_at IS NOT NULL`, device); n != "1" {
		t.Error("the approved device code was not consumed")
	}
	if got := s.login(p, oldPass); got != http.StatusUnauthorized {
		t.Errorf("old password login = %d, want 401", got)
	}
	if got := s.login(p, newPass); got != http.StatusOK {
		t.Errorf("new password login = %d, want 200", got)
	}
	if n := audits(t, tenant, localpassword.ActionChange); n != "1" {
		t.Errorf("change audit rows = %s, want 1", n)
	}
}

// Token exchange refuses a revoked (signed-out) token, not only a cut-off one.
func TestExchangeRefusesARevokedToken(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	tok := s.token(t, p)
	expect(t, "exchange before", s.exchange(tok, tenant), http.StatusOK)

	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	var claims struct {
		JTI string `json:"jti"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("claims: %v", err)
	}
	exec(t, `INSERT INTO oauth_revoked_tokens (jti, expires_at, revoked_by) VALUES ($1, now() + interval '1 hour', 'test')`, claims.JTI)

	expect(t, "exchange revoked", s.exchange(tok, tenant), http.StatusUnauthorized)
}

func TestChangeRefusesCredentialsThatAreNotAPersonsSession(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleAdmin)
	expect(t, "anonymous", s.change("", oldPass, newPass), http.StatusUnauthorized)

	sso := member(t, tenant, authz.RoleViewer)
	exec(t, `DELETE FROM local_credentials WHERE user_id = $1`, sso.id)
	rr := s.do(s.token(t, sso), http.MethodGet, "/v1/me", nil)
	if !strings.Contains(rr.Body.String(), `"has_local_password":false`) {
		t.Errorf("SSO-only profile: %s", rr.Body.String())
	}
	expect(t, "SSO-only change", s.change(s.token(t, sso), oldPass, newPass), http.StatusConflict)
	if n := str(t, `SELECT count(*)::text FROM local_credentials WHERE user_id = $1`, sso.id); n != "0" {
		t.Error("an SSO-only account gained a password")
	}
	if got := s.login(p, oldPass); got != http.StatusOK {
		t.Errorf("unrelated user login = %d", got)
	}
}

func TestChangeIsRateLimitedPerUser(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p, q := member(t, tenant, authz.RoleViewer), member(t, tenant, authz.RoleViewer)
	tok := s.token(t, p)
	for i := range 5 {
		expect(t, "guess "+strconv.Itoa(i), s.change(tok, "wrong password guess", newPass), http.StatusForbidden)
	}
	// Even the right password is refused until the bucket refills.
	rr := s.change(tok, oldPass, newPass)
	expect(t, "sixth", rr, http.StatusTooManyRequests)
	if rr.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	expect(t, "another user", s.change(s.token(t, q), oldPass, newPass), http.StatusNoContent)
}

func TestResetLinkSetsPasswordOnceAndEndsEverySession(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := member(t, tenant, authz.RoleAdmin)
	p := member(t, tenant, authz.RoleViewer)
	bossTok, a, b := s.token(t, boss), s.token(t, p), s.token(t, p)

	first := s.link(t, bossTok, p.id)
	link := s.link(t, bossTok, p.id)
	secret := link[strings.Index(link, ".")+1:]
	if row := str(t, `SELECT string_agg(row_to_json(r)::text, ' ') FROM local_password_resets r WHERE tenant_id = $1`, tenant); strings.Contains(row, secret) {
		t.Fatalf("the secret is stored: %s", row)
	}
	expect(t, "replaced link", s.reset(first, newPass), http.StatusBadRequest)
	expect(t, "weak", s.reset(link, "short"), http.StatusUnprocessableEntity)
	expect(t, "email as password", s.reset(link, p.email), http.StatusUnprocessableEntity)
	if got := s.me(a); got != http.StatusOK {
		t.Fatalf("issuing a link ended a session: %d", got)
	}
	expect(t, "reset", s.reset(link, newPass), http.StatusNoContent)
	expect(t, "reused link", s.reset(link, "yet another passphrase here"), http.StatusBadRequest)

	for _, tok := range []string{a, b} {
		if got := s.me(tok); got != http.StatusUnauthorized {
			t.Errorf("session after reset = %d, want 401", got)
		}
		if s.active(t, tok) {
			t.Error("introspection reports an ended token active")
		}
		expect(t, "exchange", s.exchange(tok, tenant), http.StatusUnauthorized)
	}
	if got := s.me(bossTok); got != http.StatusOK {
		t.Errorf("admin session = %d, want 200", got)
	}
	if got := s.login(p, newPass); got != http.StatusOK {
		t.Errorf("new password login = %d, want 200", got)
	}
	if n := audits(t, tenant, localpassword.ActionResetIssue); n != "2" {
		t.Errorf("issue audit rows = %s, want 2", n)
	}
	by := str(t, `SELECT after->>'issued_by' FROM me_audit_log WHERE tenant_id = $1 AND action = $2`,
		tenant, localpassword.ActionResetAccept)
	if by != boss.id.String() {
		t.Errorf("accept audit issued_by = %s, want %s", by, boss.id)
	}
	blob := str(t, `SELECT string_agg(after::text, ' ') FROM me_audit_log WHERE tenant_id = $1`, tenant)
	if strings.Contains(blob, secret) || strings.Contains(blob, newPass) || strings.Contains(blob, "argon2") {
		t.Errorf("audit holds a secret: %s", blob)
	}
}

// A super admin's token switched to another tenant carries the same subject,
// so the cutoff still ends it.
func TestCutoffFollowsATokenIntoAnotherTenant(t *testing.T) {
	s, tenant, elsewhere := newStack(t), seedTenant(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	switched := s.token(t, p, func(c *jwt.AtlasClaims) {
		c.CurrentTenantID = elsewhere
		c.AvailableTenants = []uuid.UUID{tenant, elsewhere}
	})
	mine := s.token(t, p)
	if !s.active(t, switched) {
		t.Fatal("token inactive before the change")
	}
	expect(t, "change", s.change(mine, oldPass, newPass), http.StatusNoContent)
	if s.active(t, switched) {
		t.Error("switched token still active")
	}
}

func TestIssueRefusals(t *testing.T) {
	s, tenant, elsewhere := newStack(t), seedTenant(t), seedTenant(t)
	boss := member(t, tenant, authz.RoleAdmin)
	p := member(t, tenant, authz.RoleViewer)
	sso := member(t, tenant, authz.RoleViewer)
	exec(t, `DELETE FROM local_credentials WHERE user_id = $1`, sso.id)
	gone := member(t, tenant, authz.RoleViewer)
	exec(t, `UPDATE users SET status = 'disabled' WHERE id = $1`, gone.id)
	super := member(t, tenant, authz.RoleAdmin)
	exec(t, `INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'bootstrap_first_install')`, super.id)
	stranger := member(t, elsewhere, authz.RoleViewer)
	tok := s.token(t, boss)

	expect(t, "SSO-only", s.issue(tok, sso.id), http.StatusConflict)
	// 403 here would say which SSO-only member is a super admin.
	ssoSuper := member(t, tenant, authz.RoleViewer)
	exec(t, `DELETE FROM local_credentials WHERE user_id = $1`, ssoSuper.id)
	grantSuperAdmin(t, ssoSuper)
	expect(t, "SSO-only super admin", s.issue(tok, ssoSuper.id), http.StatusConflict)
	expect(t, "disabled", s.issue(tok, gone.id), http.StatusConflict)
	expect(t, "super admin target", s.issue(tok, super.id), http.StatusForbidden)
	expect(t, "self", s.issue(tok, boss.id), http.StatusBadRequest)
	expect(t, "other tenant", s.issue(tok, stranger.id), http.StatusNotFound)
	// Answering 403 here would tell a tenant admin who is a super admin.
	foreign := member(t, elsewhere, authz.RoleViewer)
	grantSuperAdmin(t, foreign)
	expect(t, "other tenant's super admin", s.issue(tok, foreign.id), http.StatusNotFound)
	expect(t, "viewer issuer", s.issue(s.token(t, p), sso.id), http.StatusForbidden)
	expect(t, "super admin issuer", s.issue(s.token(t, super), boss.id), http.StatusCreated)
	if n := str(t, `SELECT count(*)::text FROM local_password_resets WHERE tenant_id = $1 AND user_id <> $2`, tenant, boss.id); n != "0" {
		t.Errorf("refused requests left %s link(s)", n)
	}
}

// Every way a link can die answers alike and changes nothing.
func TestDeadLinks(t *testing.T) {
	cases := map[string]func(t *testing.T, boss, p person){
		"expired": func(t *testing.T, _, p person) {
			exec(t, `UPDATE local_password_resets SET expires_at = now() - interval '1 second' WHERE user_id = $1`, p.id)
		},
		"issuer demoted": func(t *testing.T, boss, _ person) {
			exec(t, `DELETE FROM user_roles WHERE user_id = $1`, boss.id.String())
		},
		"issuer disabled": func(t *testing.T, boss, _ person) {
			exec(t, `UPDATE users SET status = 'disabled' WHERE id = $1`, boss.id)
		},
		"target disabled": func(t *testing.T, _, p person) {
			exec(t, `UPDATE users SET status = 'disabled' WHERE id = $1`, p.id)
		},
		"target became super admin": func(t *testing.T, _, p person) {
			exec(t, `INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'bootstrap_first_install')`, p.id)
		},
		"target changed it": func(t *testing.T, _, p person) {
			s := newStack(t)
			expect(t, "change", s.change(s.token(t, p), oldPass, "a third passphrase entirely"), http.StatusNoContent)
		},
	}
	for name, kill := range cases {
		t.Run(name, func(t *testing.T) {
			s, tenant := newStack(t), seedTenant(t)
			boss := member(t, tenant, authz.RoleAdmin)
			p := member(t, tenant, authz.RoleViewer)
			link := s.link(t, s.token(t, boss), p.id)
			kill(t, boss, p)
			before := str(t, `SELECT password_hash FROM local_credentials WHERE user_id = $1`, p.id)
			rr := s.reset(link, newPass)
			expect(t, name, rr, http.StatusBadRequest)
			if !strings.Contains(rr.Body.String(), localpassword.ErrInvalidLink.Error()) {
				t.Errorf("message = %s", rr.Body.String())
			}
			if after := str(t, `SELECT password_hash FROM local_credentials WHERE user_id = $1`, p.id); after != before {
				t.Error("a dead link changed the password")
			}
		})
	}
	t.Run("malformed", func(t *testing.T) {
		s := newStack(t)
		for _, bad := range []string{"", "nonsense", uuid.NewString() + ".unknown"} {
			expect(t, bad, s.reset(bad, newPass), http.StatusBadRequest)
		}
	})
}

func TestConcurrentRedeemsUseTheLinkOnce(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := member(t, tenant, authz.RoleAdmin)
	p := member(t, tenant, authz.RoleViewer)
	link := s.link(t, s.token(t, boss), p.id)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.store.Redeem(context.Background(), link, newPass)
		}()
	}
	wg.Wait()
	ok, refused := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, localpassword.ErrInvalidLink):
			refused++
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("results = %v, want one success and one refusal", errs)
	}
}

func TestOperatorSet(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleAdmin)
	tok := s.token(t, p)
	// atlas-cli runs this on the migrate role.
	cli := localpassword.NewStore(admin, nil, nil)
	if err := cli.OperatorSet(context.Background(), tenant, "nobody@example.test", newPass); !errors.Is(err, localpassword.ErrNotFound) {
		t.Fatalf("unknown email: %v", err)
	}
	if err := cli.OperatorSet(context.Background(), tenant, strings.ToUpper(p.email), newPass); err != nil {
		t.Fatalf("OperatorSet: %v", err)
	}
	if got := s.me(tok); got != http.StatusUnauthorized {
		t.Errorf("session after operator reset = %d, want 401", got)
	}
	if got := s.login(p, newPass); got != http.StatusOK {
		t.Errorf("login = %d", got)
	}
	if n := audits(t, tenant, localpassword.ActionResetOperator); n != "1" {
		t.Errorf("operator audit rows = %s, want 1", n)
	}
}

// A token exchanged from a personal API key (#3223) cannot set a password or
// issue a reset link: either would outlast the key.
func TestKeyDerivedTokenCannotTouchPasswords(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := member(t, tenant, authz.RoleAdmin)
	p := member(t, tenant, authz.RoleViewer)
	session := s.token(t, boss)

	rr := s.do(session, http.MethodPost, "/v1/me/api-keys",
		map[string]any{"label": "it-3226", "roles": []string{string(authz.RoleAdmin)}, "ttl_seconds": 3600})
	expect(t, "issue key", rr, http.StatusCreated)
	var key struct {
		BearerToken string `json:"bearer_token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &key); err != nil {
		t.Fatalf("decode key: %v", err)
	}
	t.Cleanup(func() { exec(t, `DELETE FROM api_keys WHERE tenant_id = $1`, tenant) })
	exchangeKey := func() string {
		t.Helper()
		rr := s.form("/oauth/token", url.Values{
			"grant_type":         {oauth.GrantTypeTokenExchange},
			"subject_token":      {key.BearerToken},
			"subject_token_type": {oauth.SubjectTokenTypeAPIKey},
		})
		expect(t, "exchange key", rr, http.StatusOK)
		var out struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode token: %v", err)
		}
		return out.AccessToken
	}

	derived := exchangeKey()
	if got := s.me(derived); got != http.StatusOK {
		t.Fatalf("key-derived token = %d, want 200", got)
	}
	expect(t, "change with a key token", s.change(derived, oldPass, newPass), http.StatusForbidden)
	expect(t, "reset link with a key token", s.issue(derived, p.id), http.StatusForbidden)

	// A password change ends the token already exchanged. The key itself
	// survives and can be exchanged again (ADR 0030).
	expect(t, "change with the session", s.change(session, oldPass, newPass), http.StatusNoContent)
	if got := s.me(derived); got != http.StatusUnauthorized {
		t.Errorf("earlier key token = %d, want 401", got)
	}
	if got := s.me(exchangeKey()); got != http.StatusOK {
		t.Errorf("key exchanged again = %d, want 200", got)
	}
	// The dialog and Settings list the surviving keys from this endpoint, so
	// a personal key has to be in it, and another person's must not.
	expect(t, "issue another user's key", s.do(s.token(t, p), http.MethodPost, "/v1/me/api-keys",
		map[string]any{"label": "other-3226", "ttl_seconds": 3600}), http.StatusCreated)
	rr = s.do(s.token(t, boss), http.MethodGet, "/v1/admin/credentials?minted_by="+boss.id.String(), nil)
	expect(t, "list the user's keys", rr, http.StatusOK)
	if !strings.Contains(rr.Body.String(), `"it-3226"`) {
		t.Errorf("the personal key is not listed: %s", rr.Body.String())
	}
	rr = s.do(s.token(t, boss), http.MethodGet, "/v1/admin/credentials?owned_by="+boss.id.String(), nil)
	expect(t, "list the user's own keys", rr, http.StatusOK)
	if !strings.Contains(rr.Body.String(), `"it-3226"`) {
		t.Errorf("the personal key is not listed: %s", rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), `"other-3226"`) {
		t.Errorf("another user's key is listed: %s", rr.Body.String())
	}
}

// sibling gives p a second membership in another tenant under one identity, as
// assigning a local user to a tenant does, and returns that row.
func sibling(t *testing.T, p person, tenant uuid.UUID, role authz.Role) person {
	t.Helper()
	q := member(t, tenant, role)
	exec(t, `UPDATE users SET idp_issuer = 'urn:atlas:local', idp_subject = $3 WHERE id IN ($1, $2)`,
		p.id, q.id, p.id.String())
	return q
}

func grantSuperAdmin(t *testing.T, p person) {
	t.Helper()
	exec(t, `INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')`, p.id)
}

// The super-admin grant sits on one row of a person who has one per tenant. It
// protects every row, and empowers every row, at issue and at redemption.
func TestSuperAdminGrantOnASiblingRow(t *testing.T) {
	setup := func(t *testing.T) (stack, uuid.UUID, uuid.UUID, string) {
		s, a, b := newStack(t), seedTenant(t), seedTenant(t)
		return s, a, b, s.token(t, member(t, a, authz.RoleAdmin))
	}

	t.Run("issue for the target", func(t *testing.T) {
		s, a, b, bossTok := setup(t)
		p := member(t, a, authz.RoleViewer)
		grantSuperAdmin(t, sibling(t, p, b, authz.RoleViewer))
		expect(t, "issue", s.issue(bossTok, p.id), http.StatusForbidden)
	})

	t.Run("redeem after the target was granted", func(t *testing.T) {
		s, a, b, bossTok := setup(t)
		p := member(t, a, authz.RoleViewer)
		inB := sibling(t, p, b, authz.RoleViewer)
		link := s.link(t, bossTok, p.id)
		before := str(t, `SELECT password_hash FROM local_credentials WHERE user_id = $1`, p.id)
		grantSuperAdmin(t, inB)
		expect(t, "redeem", s.reset(link, newPass), http.StatusBadRequest)
		if after := str(t, `SELECT password_hash FROM local_credentials WHERE user_id = $1`, p.id); after != before {
			t.Error("the super admin's password changed")
		}
	})

	t.Run("issue and redeem by the issuer", func(t *testing.T) {
		s, a, b, _ := setup(t)
		root := member(t, a, authz.RoleAdmin)
		grantSuperAdmin(t, sibling(t, root, b, authz.RoleViewer))
		target := member(t, a, authz.RoleAdmin)
		grantSuperAdmin(t, target)
		expect(t, "redeem", s.reset(s.link(t, s.token(t, root), target.id), newPass), http.StatusNoContent)
	})
}

// A machine client's token is no person's sign-in: it can neither change a
// password nor issue a link.
func TestClientCredentialsTokenCannotTouchPasswords(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	rr := s.form("/oauth/token", url.Values{
		"grant_type":    {oauth.GrantTypeClientCredentials},
		"client_id":     {s.clientID},
		"client_secret": {s.clientSecret},
	})
	expect(t, "client_credentials", rr, http.StatusOK)
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	expect(t, "change", s.change(out.AccessToken, oldPass, newPass), http.StatusForbidden)
	expect(t, "issue", s.issue(out.AccessToken, p.id), http.StatusForbidden)
}

// Someone who belongs to two tenants signs in again after a reset in A and can
// switch to B, but the A account holds none of B's roles (ADR 0030).
func TestResetInOneTenantGivesNoRoleInAnother(t *testing.T) {
	s, a, b := newStack(t), seedTenant(t), seedTenant(t)
	boss := member(t, a, authz.RoleAdmin)
	p := member(t, a, authz.RoleViewer)
	inB := sibling(t, p, b, authz.RoleAdmin)

	expect(t, "reset", s.reset(s.link(t, s.token(t, boss), p.id), newPass), http.StatusNoContent)
	rr := s.do("", http.MethodPost, "/auth/local/login",
		map[string]string{"tenant_id": a.String(), "email": p.email, "password": newPass})
	expect(t, "login", rr, http.StatusOK)
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	rr = s.exchange(out.Token, b)
	expect(t, "switch to B", rr, http.StatusOK)
	var switched struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &switched); err != nil {
		t.Fatalf("decode: %v", err)
	}
	expect(t, "admin of B's own row", s.do(s.token(t, inB), http.MethodGet, "/v1/admin/users", nil), http.StatusOK)
	// The token's role claim does list B's roles, but a session's roles come
	// from the live rows of its own user id, so none of them takes effect.
	expect(t, "admin route in B after the switch", s.do(switched.AccessToken, http.MethodGet, "/v1/admin/users", nil), http.StatusForbidden)
	expect(t, "mint an admin key in B", s.do(switched.AccessToken, http.MethodPost, "/v1/admin/credentials",
		map[string]any{"is_admin": true, "ttl_seconds": 3600}), http.StatusForbidden)
}

// Every change raises the version by one, so no later write can bring an
// ended token back.
func TestEveryResetRaisesTheSessionVersion(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	for _, want := range []string{"1", "2"} {
		s.resetPassword(t, p, newPass)
		if got := str(t, `SELECT version::text FROM user_session_cutoffs WHERE user_id = $1`, p.id); got != want {
			t.Errorf("version = %s, want %s", got, want)
		}
	}
}

type brokenChecker struct{ err error }

func (b brokenChecker) IsSuperAdmin(context.Context, uuid.UUID) (bool, error) { return false, b.err }
func (b brokenChecker) HasGrantAnyStatus(context.Context, uuid.UUID) (bool, error) {
	return false, b.err
}
func (b brokenChecker) Pin(context.Context) (superadmin.Grants, func(), error) {
	return b, func() {}, nil
}

// When the guard cannot run, no link is issued and none is redeemed.
func TestResetFailsClosedWithoutASuperAdminAnswer(t *testing.T) {
	boom := errors.New("boom")
	cases := map[string]struct {
		checker localpassword.SuperAdmins
		want    error
	}{
		"no checker":         {nil, superadmin.ErrNoPool},
		"checker on no pool": {superadmin.NewDBChecker(nil), superadmin.ErrNoPool},
		"query error":        {brokenChecker{boom}, boom},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, tenant := newStack(t), seedTenant(t)
			boss := member(t, tenant, authz.RoleAdmin)
			p := member(t, tenant, authz.RoleViewer)
			link := s.link(t, s.token(t, boss), p.id)
			before := str(t, `SELECT password_hash FROM local_credentials WHERE user_id = $1`, p.id)
			store := localpassword.NewStore(app, hasher(t), c.checker)

			_, token, err := store.Issue(context.Background(), tenant,
				localpassword.Actor{UserID: boss.id, Principal: "user:" + boss.id.String()}, p.id)
			if !errors.Is(err, c.want) || token != "" {
				t.Errorf("Issue = %q, %v; want %v and no token", token, err, c.want)
			}
			if err := store.Redeem(context.Background(), link, newPass); !errors.Is(err, c.want) {
				t.Errorf("Redeem = %v, want %v", err, c.want)
			}
			if after := str(t, `SELECT password_hash FROM local_credentials WHERE user_id = $1`, p.id); after != before {
				t.Error("the password changed")
			}
		})
	}
}

func setStatus(t *testing.T, p person, status string) {
	t.Helper()
	exec(t, `UPDATE users SET status = $2 WHERE id = $1`, p.id, status)
}

// For the TARGET, a disabled account that still holds a grant stays protected.
func TestSuperAdminGrantOnADisabledSiblingRow(t *testing.T) {
	setup := func(t *testing.T) (stack, person, person, string) {
		s, a, b := newStack(t), seedTenant(t), seedTenant(t)
		p := member(t, a, authz.RoleViewer)
		inB := sibling(t, p, b, authz.RoleViewer)
		grantSuperAdmin(t, inB)
		return s, p, inB, s.token(t, member(t, a, authz.RoleAdmin))
	}

	t.Run("issue", func(t *testing.T) {
		s, p, inB, bossTok := setup(t)
		setStatus(t, inB, "disabled")
		expect(t, "issue", s.issue(bossTok, p.id), http.StatusForbidden)
	})

	t.Run("redeem", func(t *testing.T) {
		s, a, b := newStack(t), seedTenant(t), seedTenant(t)
		p := member(t, a, authz.RoleViewer)
		inB := sibling(t, p, b, authz.RoleViewer)
		link := s.link(t, s.token(t, member(t, a, authz.RoleAdmin)), p.id)
		grantSuperAdmin(t, inB)
		setStatus(t, inB, "disabled")
		expect(t, "redeem", s.reset(link, newPass), http.StatusBadRequest)
	})

	// The route an admin of B really has ends the grant (#3288): p is then an
	// ordinary account, and nothing here hands super_admin back.
	t.Run("remove, reset, restore", func(t *testing.T) {
		s, p, inB, bossTok := setup(t)
		bAdmin := s.token(t, member(t, inB.tenant, authz.RoleAdmin))
		// Removing the last active super_admin is refused, so there is another.
		grantSuperAdmin(t, member(t, seedTenant(t), authz.RoleViewer))
		if !loginSuperAdmin(t, s, p, oldPass) {
			t.Fatal("before the removal the login token is not super_admin")
		}

		expect(t, "remove in B", s.do(bAdmin, http.MethodPost, "/v1/admin/users/revoke",
			map[string]any{"user_id": inB.id, "tenant_id": inB.tenant, "remove_membership": true}), http.StatusOK)
		expect(t, "redeem", s.reset(s.link(t, bossTok, p.id), newPass), http.StatusNoContent)
		expect(t, "restore in B", s.do(bAdmin, http.MethodPost, "/v1/admin/users/assign",
			map[string]any{"user_id": inB.id, "tenant_id": inB.tenant, "roles": []string{string(authz.RoleViewer)}}), http.StatusOK)

		if got := str(t, `SELECT count(*)::text FROM super_admins WHERE user_id IN ($1, $2)`, p.id, inB.id); got != "0" {
			t.Fatalf("grants after restore = %s, want 0", got)
		}
		if loginSuperAdmin(t, s, p, newPass) {
			t.Error("login after the restore is super_admin")
		}
	})
}

// loginSuperAdmin signs p in, expecting success, and returns the token's
// super_admin claim.
func loginSuperAdmin(t *testing.T, s stack, p person, pass string) bool {
	t.Helper()
	rr := s.do("", http.MethodPost, "/auth/local/login",
		map[string]string{"tenant_id": p.tenant.String(), "email": p.email, "password": pass})
	expect(t, "login", rr, http.StatusOK)
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	parts := strings.Split(out.Token, ".")
	if len(parts) != 3 {
		t.Fatalf("login token is not a JWT: %d parts", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var claims jwt.AtlasClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	return claims.SuperAdmin
}

// The guard finds sibling accounts by (idp_issuer, idp_subject). The routes a
// tenant admin has over their own account row (disable it, restore it) never
// rewrite that pair, and assigning an account with none only fills one in, so
// neither takes off the protection of a grant on a sibling.
func TestTenantAdminCannotChangeWhoASuperAdminGrantCovers(t *testing.T) {
	s, a, b := newStack(t), seedTenant(t), seedTenant(t)
	bossTok := s.token(t, member(t, a, authz.RoleAdmin))
	p := member(t, a, authz.RoleViewer)
	grantSuperAdmin(t, sibling(t, p, b, authz.RoleViewer))
	pair := func() string {
		return str(t, `SELECT idp_issuer || '|' || idp_subject FROM users WHERE id = $1`, p.id)
	}

	before := pair()
	expect(t, "disable", s.do(bossTok, http.MethodPost, "/v1/admin/users/revoke",
		map[string]any{"user_id": p.id, "tenant_id": a, "remove_membership": true}), http.StatusNoContent)
	expect(t, "restore", s.do(bossTok, http.MethodPost, "/v1/admin/users/assign",
		map[string]any{"user_id": p.id, "tenant_id": a, "roles": []string{string(authz.RoleViewer)}}), http.StatusOK)
	if after := pair(); after != before {
		t.Errorf("pair %q became %q", before, after)
	}
	expect(t, "issue", s.issue(bossTok, p.id), http.StatusForbidden)
}

// A grant on the removed account itself ends with the membership (#3288),
// leaving an ordinary account a tenant admin can reset.
func TestRemovingTheGrantedAccountEndsItsGrant(t *testing.T) {
	s, a := newStack(t), seedTenant(t)
	bossTok := s.token(t, member(t, a, authz.RoleAdmin))
	p := member(t, a, authz.RoleViewer)
	grantSuperAdmin(t, p)
	// Removing the last active super_admin is refused, so there is another.
	grantSuperAdmin(t, member(t, seedTenant(t), authz.RoleViewer))
	outcome := func(what string, rr *httptest.ResponseRecorder, want string) {
		t.Helper()
		expect(t, what, rr, http.StatusOK)
		var out struct {
			SuperAdminGrant string `json:"super_admin_grant"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if out.SuperAdminGrant != want {
			t.Errorf("%s super_admin_grant = %q, want %q", what, out.SuperAdminGrant, want)
		}
	}

	outcome("remove", s.do(bossTok, http.MethodPost, "/v1/admin/users/revoke",
		map[string]any{"user_id": p.id, "tenant_id": a, "remove_membership": true}), "ended")
	outcome("restore", s.do(bossTok, http.MethodPost, "/v1/admin/users/assign",
		map[string]any{"user_id": p.id, "tenant_id": a, "roles": []string{string(authz.RoleViewer)}}), "not_restored")
	expect(t, "issue", s.issue(bossTok, p.id), http.StatusCreated)
}

// A calendar feed token has an owner and no minter. The password screens have
// to list it, and revoking it there has to stop the feed at once.
func TestCalendarFeedTokenIsListedAndRevocable(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := member(t, tenant, authz.RoleAdmin)
	tok := s.token(t, boss)
	t.Cleanup(func() { exec(t, `DELETE FROM api_keys WHERE tenant_id = $1`, tenant) })

	rr := s.do(tok, http.MethodPost, "/v1/calendar/subscription", nil)
	expect(t, "subscribe", rr, http.StatusCreated)
	var sub struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &sub); err != nil {
		t.Fatalf("decode subscription: %v", err)
	}
	feed, err := url.Parse(sub.URL)
	if err != nil {
		t.Fatalf("feed url: %v", err)
	}
	expect(t, "feed", s.do("", http.MethodGet, feed.RequestURI(), nil), http.StatusOK)
	// Another person's feed token, which owned_by must leave out.
	other := member(t, tenant, authz.RoleViewer)
	expect(t, "other subscribes", s.do(s.token(t, other), http.MethodPost, "/v1/calendar/subscription", nil), http.StatusCreated)

	rr = s.do(tok, http.MethodGet, "/v1/admin/credentials?owned_by="+boss.id.String(), nil)
	expect(t, "list the user's keys", rr, http.StatusOK)
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("listed keys = %s (%v), want the feed token", rr.Body.String(), err)
	}
	expect(t, "revoke", s.do(tok, http.MethodPost, "/v1/admin/credentials/"+list.Items[0].ID+"/revoke", nil), http.StatusNoContent)
	expect(t, "feed after revoke", s.do("", http.MethodGet, feed.RequestURI(), nil), http.StatusUnauthorized)
}

// Started without DATABASE_URL, both routes say so instead of "internal error".
func TestResetRoutesSayWhyTheyAreUnavailable(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := member(t, tenant, authz.RoleAdmin)
	p := member(t, tenant, authz.RoleViewer)
	link := s.link(t, s.token(t, boss), p.id)
	broken := newStackWith(t, superadmin.NewDBChecker(nil))
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"issue":  broken.issue(broken.token(t, boss), p.id),
		"redeem": broken.reset(link, newPass),
	} {
		expect(t, name, rr, http.StatusServiceUnavailable)
		if !strings.Contains(rr.Body.String(), "without DATABASE_URL") {
			t.Errorf("%s: %s", name, rr.Body.String())
		}
	}
}
