//go:build integration

// #3225: local invites against real Postgres with RLS. Admin requests run
// through jwtmw, tenancymw, authzmw (the embedded rego bundle with the
// DB-backed roles resolver) and the real handlers; accept runs through the
// real unauthenticated handler. The app pool is atlas_app.
//
// Run with: go test -tags=integration ./internal/auth/invites/...
package invites_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/adminusers"
	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	"github.com/mgoodric/security-atlas/internal/api/authzmw"
	"github.com/mgoodric/security-atlas/internal/api/tenancymw"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/notify/email"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const (
	issuer   = "https://atlas.example.test"
	goodPass = "correct horse battery staple"
)

var app, admin *pgxpool.Pool

func TestMain(m *testing.M) {
	appURL, adminURL := os.Getenv("DATABASE_URL_APP"), os.Getenv("DATABASE_URL")
	if appURL == "" || adminURL == "" {
		os.Stderr.WriteString("DATABASE_URL_APP / DATABASE_URL not set; skipping invites integration tests\n")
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

type mailbox struct {
	mu   sync.Mutex
	sent []email.Message
}

func (m *mailbox) Send(_ context.Context, msg email.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

type stack struct {
	signer *tokensign.Signer
	engine *authz.Engine
	admin  http.Handler
	public *authapi.Handler
	mail   *mailbox
}

// newStack builds the routes. Each call has its own accept rate limiter.
func newStack(t *testing.T) stack {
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
	mail := &mailbox{}
	h := adminusers.NewInviteHandler(invites.NewStore(app, hasher(t))).WithEmail(
		email.Config{Host: "smtp.example.test", Sender: "atlas@example.test", BaseURL: issuer + "/"}, mail)
	r := chi.NewRouter()
	r.Get("/v1/admin/users/invites", h.List)
	r.Post("/v1/admin/users/invites", h.Create)
	r.Put("/v1/admin/users/invites/settings", h.PutSettings)
	r.Post("/v1/admin/users/invites/{id}/reissue", h.Reissue)
	r.Post("/v1/admin/users/invites/{id}/cancel", h.Cancel)
	members := adminusers.New(app).SetAuthPool(admin)
	r.Patch("/v1/admin/users/{id}/roles", members.PatchRoles)
	r.Post("/v1/admin/users/revoke", members.Revoke)

	public := authapi.New(nil, users.NewStore(app), sessions.NewStore(app, time.Hour), false, nil)
	public.AttachInvites(invites.NewStore(app, hasher(t)))
	s := stack{signer: signer, engine: engine, public: public, mail: mail}
	s.admin = s.wrap(t, r)
	return s
}

// wrap puts the admin routes behind the auth, tenancy and authz layers.
func (s stack) wrap(t *testing.T, r http.Handler) http.Handler {
	t.Helper()
	return jwtmw.Middleware(s.signer, nil, jwtmw.Options{ExpectedIssuer: issuer, ExpectedAudience: issuer})(
		tenancymw.Middleware(authzmw.Middleware(s.engine, nil)(r)))
}

func seedTenant(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	exec(t, `INSERT INTO tenants (id, name) VALUES ($1, $2)`, id, "test-3225-"+id.String()[:8])
	t.Cleanup(func() {
		for _, table := range []string{
			"local_invites", "sessions", "local_credentials", "user_roles", "me_audit_log",
			"scim_audit_log", "group_role_audit_log", "oidc_idp_group_mappings", "users",
		} {
			_, _ = admin.Exec(context.Background(), `DELETE FROM `+table+` WHERE tenant_id = $1`, id)
		}
		_, _ = admin.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, id)
	})
	return id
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

func hasher(t *testing.T) *bearer.Hasher {
	t.Helper()
	h, err := bearer.NewHasher([]byte("test-bearer-hash-key-32-bytes-ok!!"))
	if err != nil {
		t.Fatalf("NewHasher: %v", err)
	}
	return h
}

// member seeds a local user holding role and returns their bearer.
func (s stack) member(t *testing.T, tenant uuid.UUID, role authz.Role) string {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	u, err := users.NewStore(app).CreateLocal(ctx, users.CreateLocalInput{
		TenantID: tenant, Email: uuid.NewString() + "@example.test", DisplayName: "M", Password: goodPass,
	})
	if err != nil {
		t.Fatalf("CreateLocal: %v", err)
	}
	exec(t, `INSERT INTO user_roles (tenant_id, user_id, role) VALUES ($1, $2, $3)`, tenant, u.ID.String(), string(role))
	now := time.Now()
	tok, err := s.signer.Sign(context.Background(), jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer, Subject: "user:" + u.ID.String(), Audience: []string{issuer},
			ExpiresAt: now.Add(time.Hour).Unix(), IssuedAt: now.Unix(), NotBefore: now.Unix(), ID: uuid.NewString(),
		},
		IDPIssuer:        "local",
		CurrentTenantID:  tenant,
		AvailableTenants: []uuid.UUID{tenant},
		Roles:            map[uuid.UUID][]string{tenant: {string(role)}},
	})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return tok
}

func (s stack) do(bearer, method, path string, body any) *httptest.ResponseRecorder {
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(buf))
	req.Header.Set("Authorization", "Bearer "+bearer)
	rr := httptest.NewRecorder()
	s.admin.ServeHTTP(rr, req)
	return rr
}

func (s stack) accept(token, pass string) *httptest.ResponseRecorder {
	buf, _ := json.Marshal(map[string]string{"token": token, "password": pass})
	rr := httptest.NewRecorder()
	s.public.AcceptInvite(rr, httptest.NewRequest(http.MethodPost, "/auth/local/invite", bytes.NewReader(buf)))
	return rr
}

type issued struct {
	Invite    invites.Invite `json:"invite"`
	Token     string         `json:"token"`
	EmailSent bool           `json:"email_sent"`
}

func (s stack) invite(t *testing.T, bearer, addr string, role authz.Role) issued {
	t.Helper()
	rr := s.do(bearer, http.MethodPost, "/v1/admin/users/invites",
		map[string]any{"email": addr, "display_name": "Second Person", "role": role})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rr.Code, rr.Body.String())
	}
	var out issued
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func TestInviteAcceptCreatesUserWithRoleAndSignsIn(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "second@example.test", authz.RoleGRCEngineer)

	secret := got.Token[strings.Index(got.Token, ".")+1:]
	if n := str(t, `SELECT count(*)::text FROM local_invites WHERE tenant_id = $1 AND token_hash = $2`,
		tenant, hasher(t).Hash(secret)); n != "1" {
		t.Fatalf("rows holding HMAC(secret) = %s, want 1", n)
	}
	if row := str(t, `SELECT row_to_json(i)::text FROM local_invites i WHERE tenant_id = $1`, tenant); strings.Contains(row, secret) {
		t.Fatalf("the secret is stored: %s", row)
	}

	rr := s.accept(got.Token, goodPass)
	if rr.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", rr.Code, rr.Body.String())
	}
	if len(rr.Result().Cookies()) == 0 {
		t.Error("accept set no session cookie")
	}
	if role := str(t, `SELECT string_agg(r.role, ',') FROM user_roles r JOIN users u ON u.id::text = r.user_id
		WHERE u.tenant_id = $1 AND u.email = 'second@example.test'`, tenant); role != "grc_engineer" {
		t.Errorf("roles = %q, want grc_engineer", role)
	}
	ctx, _ := tenancy.WithTenant(context.Background(), tenant.String())
	if _, err := users.NewStore(app).VerifyLocalLogin(ctx, tenant, "second@example.test", goodPass); err != nil {
		t.Errorf("password login after accept: %v", err)
	}
	actions := str(t, `SELECT string_agg(action, ',' ORDER BY action) FROM me_audit_log WHERE tenant_id = $1`, tenant)
	if actions != invites.ActionAccept+","+invites.ActionCreate {
		t.Errorf("audit actions = %q", actions)
	}
	if rows := str(t, `SELECT string_agg(row_to_json(a)::text, '') FROM me_audit_log a WHERE tenant_id = $1`, tenant); strings.Contains(rows, secret) {
		t.Errorf("the secret is in the audit log: %s", rows)
	}
}

// Used, expired, cancelled, replaced, unknown, malformed, switched-off and
// taken-email links all answer alike.
func TestDeadLinksAllAnswerAlike(t *testing.T) {
	s, tenant, other := newStack(t), seedTenant(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)

	used := s.invite(t, boss, "used@example.test", authz.RoleViewer)
	if rr := s.accept(used.Token, goodPass); rr.Code != http.StatusOK {
		t.Fatalf("first accept = %d %s", rr.Code, rr.Body.String())
	}
	expired := s.invite(t, boss, "expired@example.test", authz.RoleViewer)
	exec(t, `UPDATE local_invites SET expires_at = now() - interval '1 second' WHERE id = $1`, expired.Invite.ID)
	cancelled := s.invite(t, boss, "cancelled@example.test", authz.RoleViewer)
	if rr := s.do(boss, http.MethodPost, "/v1/admin/users/invites/"+cancelled.Invite.ID.String()+"/cancel", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("cancel = %d %s", rr.Code, rr.Body.String())
	}
	replaced := s.invite(t, boss, "replaced@example.test", authz.RoleViewer)
	rr := s.do(boss, http.MethodPost, "/v1/admin/users/invites/"+replaced.Invite.ID.String()+"/reissue", map[string]any{})
	if rr.Code != http.StatusOK {
		t.Fatalf("reissue = %d %s", rr.Code, rr.Body.String())
	}
	var fresh issued
	_ = json.Unmarshal(rr.Body.Bytes(), &fresh)
	taken := s.invite(t, boss, "taken@example.test", authz.RoleAdmin)
	exec(t, `INSERT INTO users (id, tenant_id, email, status) VALUES ($1, $2, 'TAKEN@example.test', 'active')`, uuid.New(), tenant)

	secret := used.Token[strings.Index(used.Token, ".")+1:]
	var first string
	for name, token := range map[string]string{
		"used":           used.Token,
		"expired":        expired.Token,
		"cancelled":      cancelled.Token,
		"replaced":       replaced.Token,
		"taken email":    taken.Token,
		"unknown secret": tenant.String() + ".nope",
		"other tenant":   other.String() + "." + secret,
		"malformed":      "nope",
	} {
		rr := newStack(t).accept(token, goodPass)
		if first == "" {
			first = rr.Body.String()
		}
		if rr.Code != http.StatusBadRequest || rr.Body.String() != first ||
			!strings.Contains(first, invites.ErrInvalidLink.Error()) {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body.String())
		}
	}
	if n := str(t, `SELECT count(*)::text FROM user_roles r JOIN users u ON u.id::text = r.user_id
		WHERE u.tenant_id = $1 AND lower(u.email) = 'taken@example.test'`, tenant); n != "0" {
		t.Errorf("the existing account gained %s roles", n)
	}
	if rr := newStack(t).accept(fresh.Token, goodPass); rr.Code != http.StatusOK {
		t.Errorf("reissued link = %d %s", rr.Code, rr.Body.String())
	}
}

func TestExistingAccountIsRefusedAndUnchanged(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	s.invite(t, boss, "have@example.test", authz.RoleViewer)
	open := str(t, `SELECT id::text FROM local_invites WHERE tenant_id = $1`, tenant)
	exec(t, `INSERT INTO users (id, tenant_id, email, status) VALUES ($1, $2, 'here@example.test', 'disabled')`, uuid.New(), tenant)
	snapshot := func() string {
		return str(t, `SELECT concat(
			(SELECT string_agg(row_to_json(u)::text, '' ORDER BY u.id) FROM users u WHERE tenant_id = $1),
			(SELECT string_agg(password_hash, '' ORDER BY user_id) FROM local_credentials WHERE tenant_id = $1),
			(SELECT string_agg(user_id || role, '' ORDER BY user_id, role) FROM user_roles WHERE tenant_id = $1))`, tenant)
	}
	before := snapshot()
	rr := s.do(boss, http.MethodPost, "/v1/admin/users/invites",
		map[string]any{"email": "HERE@example.test", "display_name": "X", "role": "admin"})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "already exists") {
		t.Errorf("existing email: %d %s", rr.Code, rr.Body.String())
	}
	if after := snapshot(); after != before {
		t.Errorf("account changed:\n%s\n%s", before, after)
	}
	rr = s.do(boss, http.MethodPost, "/v1/admin/users/invites",
		map[string]any{"email": "Have@example.test", "display_name": "X", "role": "viewer"})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "pending invite") {
		t.Errorf("second invite for %s: %d %s", open, rr.Code, rr.Body.String())
	}
}

func TestOnlyAdminInvitesAndOnlyInOwnTenant(t *testing.T) {
	s, tenant, other := newStack(t), seedTenant(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "x@example.test", authz.RoleViewer)
	path := "/v1/admin/users/invites/" + got.Invite.ID.String()

	for _, role := range []authz.Role{authz.RoleGRCEngineer, authz.RoleControlOwner, authz.RoleAuditor, authz.RoleViewer} {
		bearer := s.member(t, tenant, role)
		for _, c := range []struct{ method, path string }{
			{http.MethodGet, "/v1/admin/users/invites"},
			{http.MethodPost, "/v1/admin/users/invites"},
			{http.MethodPost, path + "/reissue"},
			{http.MethodPost, path + "/cancel"},
			{http.MethodPut, "/v1/admin/users/invites/settings"},
		} {
			rr := s.do(bearer, c.method, c.path, map[string]any{
				"email": "y@example.test", "display_name": "Y", "role": "admin", "enabled": false})
			if rr.Code != http.StatusForbidden {
				t.Errorf("%s %s %s = %d, want 403", role, c.method, c.path, rr.Code)
			}
		}
	}
	if rr := s.do(boss, http.MethodPost, "/v1/admin/users/invites",
		map[string]any{"email": "z@example.test", "display_name": "Z", "role": "super_admin"}); rr.Code != http.StatusBadRequest {
		t.Errorf("super_admin role = %d, want 400", rr.Code)
	}

	stranger := s.member(t, other, authz.RoleAdmin)
	for _, p := range []string{path + "/reissue", path + "/cancel"} {
		if rr := s.do(stranger, http.MethodPost, p, map[string]any{}); rr.Code != http.StatusNotFound {
			t.Errorf("other tenant %s = %d, want 404", p, rr.Code)
		}
	}
	rr := s.do(stranger, http.MethodGet, "/v1/admin/users/invites", nil)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "x@example.test") {
		t.Errorf("other tenant list: %d %s", rr.Code, rr.Body.String())
	}
}

func TestTurningInvitesOffStopsCreateReissueAndAccept(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "off@example.test", authz.RoleViewer)
	if rr := s.do(boss, http.MethodPut, "/v1/admin/users/invites/settings", map[string]any{"enabled": false}); rr.Code != http.StatusOK {
		t.Fatalf("switch off = %d %s", rr.Code, rr.Body.String())
	}
	if rr := s.do(boss, http.MethodPost, "/v1/admin/users/invites",
		map[string]any{"email": "n@example.test", "display_name": "N", "role": "viewer"}); rr.Code != http.StatusForbidden {
		t.Errorf("create while off = %d, want 403", rr.Code)
	}
	if rr := s.do(boss, http.MethodPost, "/v1/admin/users/invites/"+got.Invite.ID.String()+"/reissue", map[string]any{}); rr.Code != http.StatusForbidden {
		t.Errorf("reissue while off = %d, want 403", rr.Code)
	}
	if rr := s.accept(got.Token, goodPass); rr.Code != http.StatusBadRequest {
		t.Errorf("accept while off = %d, want 400", rr.Code)
	}
	if n := str(t, `SELECT count(*)::text FROM me_audit_log WHERE tenant_id = $1 AND action = $2`, tenant, invites.ActionSetting); n != "1" {
		t.Errorf("setting audit rows = %s, want 1", n)
	}
	if rr := s.do(boss, http.MethodPut, "/v1/admin/users/invites/settings", map[string]any{"enabled": true}); rr.Code != http.StatusOK {
		t.Fatalf("switch on = %d", rr.Code)
	}
	if rr := s.accept(got.Token, goodPass); rr.Code != http.StatusOK {
		t.Errorf("accept after switching on = %d %s", rr.Code, rr.Body.String())
	}
}

func TestWeakPasswordKeepsTheLinkAndAttemptsAreRateLimited(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "weak.password@example.test", authz.RoleViewer)
	for _, weak := range []string{"short", "Weak.Password@example.test"} {
		if rr := s.accept(got.Token, weak); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%q = %d, want 422", weak, rr.Code)
		}
	}
	if rr := s.accept(got.Token, goodPass); rr.Code != http.StatusOK {
		t.Fatalf("link spent by a weak password: %d %s", rr.Code, rr.Body.String())
	}
	var last *httptest.ResponseRecorder
	for range 11 {
		last = s.accept("nope", goodPass)
	}
	if last.Code != http.StatusTooManyRequests || last.Header().Get("Retry-After") == "" {
		t.Errorf("attempt past the limit = %d, want 429 with Retry-After", last.Code)
	}
}

func TestConcurrentAcceptsUseTheLinkOnce(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "race@example.test", authz.RoleViewer)
	codes := make([]int, 6)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = s.accept(got.Token, goodPass).Code
		}()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == http.StatusOK {
			ok++
		} else if c != http.StatusBadRequest {
			t.Errorf("unexpected status %d", c)
		}
	}
	if ok != 1 {
		t.Errorf("successful accepts = %d, want 1 (%v)", ok, codes)
	}
}

func TestEmailIsSentOnlyWhenAsked(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	s.invite(t, boss, "quiet@example.test", authz.RoleViewer)
	rr := s.do(boss, http.MethodPost, "/v1/admin/users/invites", map[string]any{
		"email": "mail@example.test", "display_name": "M", "role": "viewer", "send_email": true})
	var out issued
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	if !out.EmailSent || len(s.mail.sent) != 1 || s.mail.sent[0].Recipient != "mail@example.test" {
		t.Fatalf("email_sent=%v messages=%d", out.EmailSent, len(s.mail.sent))
	}
	if !strings.Contains(s.mail.sent[0].HTMLBody, issuer+"/login/invite#"+out.Token) {
		t.Errorf("body lacks the link: %s", s.mail.sent[0].HTMLBody)
	}
}
