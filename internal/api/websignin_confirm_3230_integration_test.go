//go:build integration

// #3230: only a person signed in to the web app confirms an AI proposal.
// Every token here comes from the route that mints it in production and goes
// through the full HTTP chain.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const (
	redirect3230 = "https://web.example/oauth/callback"
	email3230    = "admin-3230@example.invalid"
	password3230 = "correct horse battery staple 3230"
)

type env3230 struct {
	*env3223
	signer *tokensign.Signer
	// client is bound to the tenant, as bootstrap binds it.
	clientID, clientSecret string
	// web is a local-password sign-in of a tenant admin; session its cookie.
	web     string
	session *http.Cookie
	auth    *authapi.Handler
}

func newEnv3230(t *testing.T) *env3230 {
	t.Helper()
	ctx := context.Background()
	admin, app := dbtest.NewMigratePool(t), dbtest.NewAppPool(t)
	base := &env3223{admin: admin, app: app}
	tenant := dbtest.SeedTenant(t, admin,
		"mcp_write_proposals", "risks", "api_keys", "me_audit_log", "decision_audit_log",
		"sessions", "local_credentials", "user_roles", "users")
	base.tenant = tenant
	// A bound client needs the tenants row.
	if _, err := admin.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $2)`, tenant, "it-3230-"+tenant); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM oauth_clients WHERE bound_tenant_id = $1`, tenant)
		_, _ = admin.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, tenant)
	})

	hasher, err := bearer.NewHasher([]byte("test-bearer-hash-key-at-least-32-bytes-long!!"))
	if err != nil {
		t.Fatalf("hasher: %v", err)
	}
	base.keys = apikeystore.NewStore(app, admin, hasher, time.Hour)
	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.Open: %v", err)
	}
	e := &env3230{env3223: base, signer: tokensign.New(ks)}

	srv := api.New(api.Config{RotationGrace: time.Hour})
	base.srv = srv
	srv.AttachDB(app)
	liveroletest.Attach(t, srv, app)
	revoked := revocation.New(app)
	srv.AttachJWTValidator(e.signer, revoked, issuer3223, issuer3223)

	clients := oauthclient.New(app)
	codes := oauthcode.New(app)
	deviceCodes := oauth.NewDeviceCodeStore(app)
	sess := sessions.NewStore(app, time.Hour)
	resolver := oauth.NewDBUserResolverWithAuthPool(app, admin)

	tokens := oauth.NewTokenEndpoint(e.signer, clients, oauth.TokenEndpointConfig{
		Issuer: issuer3223, AuditPool: app, RatePerMinute: 600,
	})
	tokens.AttachRevocationStore(revoked)
	tokens.AttachAuthCodeStore(codes)
	tokens.AttachDeviceCodeStore(deviceCodes)
	handler := oauth.New(ks, oauth.Config{Issuer: issuer3223})
	handler.AttachTokenEndpoint(tokens)
	handler.AttachAuthorizeEndpoint(oauth.NewAuthorizeEndpoint(oauth.AuthorizeEndpointConfig{
		Codes: codes, Clients: clients, Sessions: sess, Users: resolver, Issuer: issuer3223,
		// Stands in for a single-tenant install; this database holds many.
		ImplicitTenant: func(context.Context) (uuid.UUID, error) { return uuid.MustParse(tenant), nil },
	}))
	handler.AttachDeviceAuthorizationEndpoint(oauth.NewDeviceAuthorizationEndpoint(clients, deviceCodes,
		oauth.DeviceAuthorizationConfig{Issuer: issuer3223}))
	handler.AttachDeviceApprovalEndpoint(oauth.NewDeviceApprovalEndpoint(deviceCodes, oauth.DeviceApprovalConfig{
		SuperAdmins: superadmin.NewDBChecker(admin), Roles: authz.NewDBRolesResolver(app),
	}))
	tokens.AttachSuperAdminChecker(superadmin.NewDBChecker(admin))
	srv.AttachOAuthHandler(handler)
	srv.AttachAPIKeyStore(base.keys)
	userStore := users.NewStoreWithAuthPool(app, admin)
	e.auth = authapi.New(nil, userStore, sess, false, &authapi.LocalASConfig{
		Signer: e.signer, Resolver: resolver, Issuer: issuer3223,
	})
	srv.AttachAuthHandler(e.auth)

	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)
	base.url = ts.URL

	client, secret, err := clients.IssueForTenant(ctx, "it-3230-"+uuid.NewString(), uuid.MustParse(tenant))
	if err != nil {
		t.Fatalf("issue client: %v", err)
	}
	e.clientID, e.clientSecret = client.ClientID, secret
	if err := codes.RegisterRedirectURI(ctx, client.ClientID, redirect3230); err != nil {
		t.Fatalf("register redirect: %v", err)
	}
	e.localLogin(t, admin, userStore)
	return e
}

// localLogin seeds a local tenant admin and signs in with their password.
func (e *env3230) localLogin(t *testing.T, admin *pgxpool.Pool, store *users.Store) {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), e.tenant)
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	usr, err := store.CreateLocal(ctx, users.CreateLocalInput{
		TenantID: uuid.MustParse(e.tenant), Email: email3230, DisplayName: "Admin", Password: password3230,
	})
	if err != nil {
		t.Fatalf("CreateLocal: %v", err)
	}
	if _, err := admin.Exec(context.Background(),
		`INSERT INTO user_roles (tenant_id, user_id, role, granted_by) VALUES ($1, $2, 'admin', 'it-3230')`,
		e.tenant, usr.ID.String()); err != nil {
		t.Fatalf("grant admin: %v", err)
	}
	resp, err := http.Post(e.url+"/auth/local/login", "application/json", strings.NewReader(
		`{"tenant_id":"`+e.tenant+`","email":"`+email3230+`","password":"`+password3230+`"}`))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
		t.Fatalf("login = %d, no token (%v)", resp.StatusCode, err)
	}
	e.web = out.Token
	for _, c := range resp.Cookies() {
		if c.Name == sessions.CookieName {
			e.session = c
		}
	}
	if e.session == nil {
		t.Fatal("login set no session cookie")
	}
}

func (e *env3230) grant(t *testing.T, form url.Values) string {
	t.Helper()
	status, out := e.exchange(t, form)
	tok, _ := out["access_token"].(string)
	if status != http.StatusOK || tok == "" {
		t.Fatalf("grant %s = %d %v; want a token", form.Get("grant_type"), status, out)
	}
	return tok
}

func (e *env3230) switchTenant(t *testing.T, token string) string {
	t.Helper()
	return e.grant(t, url.Values{
		"grant_type":             {oauth.GrantTypeTokenExchange},
		"subject_token_type":     {oauth.SubjectTokenTypeJWT},
		"subject_token":          {token},
		"atlas:target_tenant_id": {e.tenant},
	})
}

// authCode redeems an authorization code for the web admin, carrying the
// identity an SSO session would when iss is set. The code is written
// straight to the store.
func (e *env3230) authCode(t *testing.T, iss string) string {
	t.Helper()
	const verifier = "it-3230-verifier-0123456789-0123456789-0123456789"
	var userID uuid.UUID
	if err := e.admin.QueryRow(context.Background(),
		`SELECT id FROM users WHERE tenant_id = $1 AND email = $2`, e.tenant, email3230).Scan(&userID); err != nil {
		t.Fatalf("user: %v", err)
	}
	tenant := uuid.MustParse(e.tenant)
	// The token endpoint looks up only codes of the shape atlas issues.
	a, b := uuid.New(), uuid.New()
	code := base64.RawURLEncoding.EncodeToString(append(a[:], b[:]...))
	if _, err := oauthcode.New(e.app).Insert(context.Background(), oauthcode.InsertParams{
		Code: code, ClientID: e.clientID, RedirectURI: redirect3230,
		CodeChallenge: challenge3230(verifier), CodeChallengeMethod: oauthcode.PKCEMethodS256,
		UserID: userID, IDPIssuer: iss, IDPSubject: iss,
		CurrentTenantID: tenant, AvailableTenants: []uuid.UUID{tenant},
		RolesJSON: []byte(`{"` + e.tenant + `":["admin"]}`), TTL: time.Minute,
		SessionRef: oauthcode.SessionRef(e.session.Value),
	}); err != nil {
		t.Fatalf("insert code: %v", err)
	}
	return e.grant(t, url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {redirect3230}, "client_id": {e.clientID},
	})
}

// device is a command-line login the web user approved.
func (e *env3230) device(t *testing.T) string {
	t.Helper()
	status, auth := e.call(t, http.MethodPost, oauth.PathDeviceAuthorization, "",
		"application/x-www-form-urlencoded", url.Values{"client_id": {e.clientID}}.Encode())
	if status != http.StatusOK {
		t.Fatalf("device_authorization = %d %v", status, auth)
	}
	userCode, _ := auth["user_code"].(string)
	deviceCode, _ := auth["device_code"].(string)
	if status, out := e.call(t, http.MethodPost, oauth.PathDeviceApprove, e.web, "application/json",
		`{"user_code":"`+userCode+`"}`); status != http.StatusOK {
		t.Fatalf("device approve = %d %v", status, out)
	}
	return e.grant(t, url.Values{
		"grant_type": {oauth.GrantTypeDeviceCode}, "client_id": {e.clientID}, "device_code": {deviceCode},
	})
}

// file files a create_risk proposal with token.
func (e *env3230) file(t *testing.T, token string) string {
	t.Helper()
	status, out := e.call(t, http.MethodPost, "/v1/mcp/write-proposals", token, "application/json",
		`{"tool_name":"create_risk","tool_input":{"title":"R `+uuid.NewString()+`","category":"operational"},
		  "ai_model_name":"m","ai_model_version":"v"}`)
	p, _ := out["proposal"].(map[string]any)
	id, _ := p["id"].(string)
	if status != http.StatusCreated || id == "" {
		t.Fatalf("file = %d %v; want 201", status, out)
	}
	if link, _ := p["approval_url"].(string); !strings.HasSuffix(link, "/approvals/proposals/"+id) {
		t.Errorf("approval_url = %q, want it to end in the proposal's Approvals page", link)
	}
	return id
}

func (e *env3230) confirm(t *testing.T, token, id, version string) (int, map[string]any) {
	t.Helper()
	body := ""
	if version != "" {
		body = `{"review_version":"` + version + `"}`
	}
	return e.call(t, http.MethodPost, "/v1/mcp/write-proposals/"+id+"/confirm", token, "application/json", body)
}

func (e *env3230) version(t *testing.T, id string) string {
	t.Helper()
	status, out := e.call(t, http.MethodGet, "/v1/mcp/write-proposals/"+id, e.web, "", "")
	review, _ := out["review"].(map[string]any)
	v, _ := review["version"].(string)
	if status != http.StatusOK || v == "" {
		t.Fatalf("review = %d %v; want a version", status, out)
	}
	return v
}

func (e *env3230) state(t *testing.T, id string) string {
	t.Helper()
	var s string
	if err := e.admin.QueryRow(context.Background(),
		`SELECT state FROM mcp_write_proposals WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatalf("state: %v", err)
	}
	return s
}

func (e *env3230) keyToken(t *testing.T, role string) string {
	t.Helper()
	_, key := e.issue(t, e.web, `{"ttl_seconds":3600,"roles":["`+role+`"]}`)
	return e.token(t, key)
}

// webTokens are the admin's web sign-ins, one per way in.
func (e *env3230) webTokens(t *testing.T) map[string]string {
	t.Helper()
	codeToken := e.authCode(t, "")
	return map[string]string{
		"local password":                  e.web,
		"local password, tenant switched": e.switchTenant(t, e.web),
		"browser session code":            codeToken,
		"browser session code, switched":  e.switchTenant(t, codeToken),
		"SSO session code":                e.authCode(t, "https://idp.example"),
	}
}

// refusedTokens are every token that is not a web sign-in, most of them with
// the admin role. It also returns the claims behind "origin unknown".
func (e *env3230) refusedTokens(t *testing.T) (map[string]string, jwt.AtlasClaims) {
	t.Helper()
	machine := e.grant(t, url.Values{
		"grant_type": {"client_credentials"}, "client_id": {e.clientID}, "client_secret": {e.clientSecret},
	})
	device := e.device(t)
	// An admin's sign-in as minted before the upgrade: no origin claim.
	// The control below shows the same claims are accepted once marked.
	var subject string
	if err := e.admin.QueryRow(context.Background(),
		`SELECT id::text FROM users WHERE tenant_id = $1 AND email = $2`, e.tenant, email3230).Scan(&subject); err != nil {
		t.Fatalf("user: %v", err)
	}
	unmarked := testjwt.OwnerFor(uuid.MustParse(e.tenant), []string{"admin"})
	unmarked.Subject = "user:" + subject
	old := e.srv.IssueTestJWT(t, unmarked)

	return map[string]string{
		"API key exchange, admin":   e.keyToken(t, "admin"),
		"API key exchange, viewer":  e.keyToken(t, "viewer"),
		"machine client":            machine,
		"machine client, exchanged": e.switchTenant(t, machine),
		"command-line login":        device,
		"command-line, switched":    e.switchTenant(t, device),
		"origin unknown":            old,
		"origin unknown, exchanged": e.switchTenant(t, old),
	}, unmarked
}

func TestConfirmNeedsWebSignIn3230_WebTokensConfirm(t *testing.T) {
	e := newEnv3230(t)
	// The person's own assistant files; they confirm in the web app.
	assistant := e.keyToken(t, "grc_engineer")

	for name, token := range e.webTokens(t) {
		id := e.file(t, assistant)
		status, out := e.confirm(t, token, id, e.version(t, id))
		if status != http.StatusOK || e.state(t, id) != "applied" {
			t.Errorf("%s: confirm = %d %v; want 200 and applied", name, status, out)
		}
	}
}

func TestConfirmNeedsWebSignIn3230_OtherTokensAreRefused(t *testing.T) {
	e := newEnv3230(t)
	id := e.file(t, e.web)
	version := e.version(t, id)

	refused, unmarked := e.refusedTokens(t)
	for name, token := range refused {
		status, out := e.confirm(t, token, id, version)
		msg, _ := out["error"].(string)
		if status != http.StatusForbidden || out["code"] != "web_sign_in_required" || !strings.Contains(msg, "web app") {
			t.Errorf("%s: confirm = %d %v; want 403 web_sign_in_required", name, status, out)
		}
	}
	_, key := e.issue(t, e.web, `{"ttl_seconds":3600,"roles":["admin"]}`)
	if status, out := e.confirm(t, key, id, version); status != http.StatusUnauthorized {
		t.Errorf("raw API key: confirm = %d %v; want 401", status, out)
	}
	if got := e.state(t, id); got != "ai_proposed" {
		t.Fatalf("state after refusals = %q, want ai_proposed", got)
	}

	unmarked.WebSignIn = true
	if status, out := e.confirm(t, e.srv.IssueTestJWT(t, unmarked), id, version); status != http.StatusOK {
		t.Errorf("the same claims marked as a web sign-in: confirm = %d %v; want 200", status, out)
	}
}

func TestConfirmNeedsWebSignIn3230_ReviewVersionRequired(t *testing.T) {
	e := newEnv3230(t)
	id := e.file(t, e.web)
	for _, body := range []string{"", "{}", `{"review_version":""}`} {
		status, out := e.call(t, http.MethodPost, "/v1/mcp/write-proposals/"+id+"/confirm", e.web, "application/json", body)
		msg, _ := out["error"].(string)
		if status != http.StatusBadRequest || !strings.Contains(msg, "review_version is required") {
			t.Errorf("confirm with body %q = %d %v; want 400 naming review_version", body, status, out)
		}
	}
	if got := e.state(t, id); got != "ai_proposed" {
		t.Fatalf("state = %q, want ai_proposed", got)
	}
}

func TestConfirmNeedsWebSignIn3230_AssistantsStillWithdraw(t *testing.T) {
	e := newEnv3230(t)
	for name, token := range map[string]string{
		"API key exchange":   e.keyToken(t, "grc_engineer"),
		"command-line login": e.device(t),
	} {
		id := e.file(t, token)
		status, out := e.call(t, http.MethodPost, "/v1/mcp/write-proposals/"+id+"/withdraw", token, "application/json", "")
		if status != http.StatusOK || e.state(t, id) != "withdrawn" {
			t.Errorf("%s: withdraw = %d %v; want 200", name, status, out)
		}
	}
}

// An authorization code is only issued to a browser sign-in.
func TestConfirmNeedsWebSignIn3230_CodeOnlyForBrowserSignIn(t *testing.T) {
	e := newEnv3230(t)
	for name, token := range map[string]string{
		"API key exchange":   e.keyToken(t, "admin"),
		"command-line login": e.device(t),
	} {
		status, out := e.call(t, http.MethodGet, "/v1/me/sessions", token, "", "")
		list, _ := out["sessions"].([]any)
		if status != http.StatusOK || len(list) == 0 {
			t.Fatalf("%s: sessions = %d %v", name, status, out)
		}
		id, _ := list[0].(map[string]any)["id"].(string)
		q := url.Values{
			"response_type": {"code"}, "client_id": {e.clientID}, "redirect_uri": {redirect3230},
			"code_challenge": {challenge3230(name)}, "code_challenge_method": {"S256"},
			"tenant_id": {e.tenant},
		}
		req, err := http.NewRequest(http.MethodGet, e.url+"/oauth/authorize?"+q.Encode(), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: id})
		noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		_ = resp.Body.Close()
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatalf("location: %v", err)
		}
		if loc.Query().Get("code") != "" {
			t.Errorf("%s: an authorization code is only issued to a browser sign-in", name)
		}
	}
}

func challenge3230(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// #3329: every route the golden file marks "web" or "refuse+web" refuses every
// token that is not a web sign-in, and lets a web sign-in past the gates. On a
// "refuse+web" route the key gate answers a key-derived token first. The gates
// answer before the handler, so the path parameters need no records behind them;
// each package's own integration tests approve for real.
func TestApprovalsNeedWebSignIn3329(t *testing.T) {
	e := newEnv3230(t)
	raw, err := os.ReadFile("testdata/keytoken_writes.golden")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	param := regexp.MustCompile(`\{[^}]*\}`)
	var routes [][3]string // verdict, method, path
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) == 3 && (f[0] == "web" || f[0] == "refuse+web") {
			routes = append(routes, [3]string{f[0], f[1], param.ReplaceAllString(f[2], uuid.NewString())})
		}
	}
	if len(routes) == 0 {
		t.Fatal("no web routes in the golden file")
	}
	refused, _ := e.refusedTokens(t)
	_, key := e.issue(t, e.web, `{"ttl_seconds":3600,"roles":["admin"]}`)
	web := e.webTokens(t)
	for _, route := range routes {
		verdict, method, path := route[0], route[1], route[2]
		// Cloud LLM routing has no web page, so its refusal names the login.
		want := "web app"
		if path == "/v1/admin/llm-routing" {
			want = "single-sign-on login"
		}
		for name, token := range refused {
			status, out := e.call(t, method, path, token, "application/json", "{}")
			msg, _ := out["error"].(string)
			if verdict == "refuse+web" && strings.HasPrefix(name, "API key") {
				if status != http.StatusForbidden || !strings.HasPrefix(msg, "a token exchanged from an API key") {
					t.Errorf("%s: %s = %d %v; want the key gate's 403", path, name, status, out)
				}
				continue
			}
			if status != http.StatusForbidden || out["code"] != "web_sign_in_required" || !strings.Contains(msg, want) {
				t.Errorf("%s: %s = %d %v; want 403 web_sign_in_required", path, name, status, out)
			}
		}
		if status, out := e.call(t, method, path, key, "application/json", "{}"); status != http.StatusUnauthorized {
			t.Errorf("%s: raw API key = %d %v; want 401", path, status, out)
		}
		// Ending sessions would end the sign-ins this loop goes on using;
		// the session tests make these calls for real.
		if strings.HasPrefix(path, "/v1/me/sessions") {
			continue
		}
		for name, token := range web {
			status, out := e.call(t, method, path, token, "application/json", "{}")
			if status == http.StatusUnauthorized || out["code"] == "web_sign_in_required" {
				t.Errorf("%s: %s = %d %v; want past the gate", path, name, status, out)
			}
		}
	}
}
