//go:build integration

// #3285: a sign-in or token mint that passed its checks before a reset
// committed must not leave behind anything that works.
package localpassword_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const redirectURI = "https://cli.example.test/callback"

// resetPassword resets p's password and commits.
func (s stack) resetPassword(t *testing.T, p person, pass string) {
	t.Helper()
	if err := s.store.OperatorSet(context.Background(), p.tenant, p.email, pass); err != nil {
		t.Fatalf("OperatorSet: %v", err)
	}
}

// resetMidway arms a reset to commit inside the next mint. The sleep puts the
// signature in a later second than the reset: a cutoff that compares times
// accepts that token, which is the bug.
func (s stack) resetMidway(t *testing.T, p person) (fired func() bool) {
	t.Helper()
	done := false
	f := func() {
		s.resetPassword(t, p, newPass)
		time.Sleep(1100 * time.Millisecond)
		done = true
	}
	s.between.Store(&f)
	return func() bool { return done }
}

func jsonField(t *testing.T, rr *httptest.ResponseRecorder, field string) string {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %d %q: %v", rr.Code, rr.Body.String(), err)
	}
	v, _ := out[field].(string)
	if v == "" {
		t.Fatalf("no %q in %s", field, rr.Body.String())
	}
	return v
}

func (s stack) loginResponse(p person, pass string) *httptest.ResponseRecorder {
	return s.do("", http.MethodPost, "/auth/local/login",
		map[string]string{"tenant_id": p.tenant.String(), "email": p.email, "password": pass})
}

// dead fails unless the API, introspection and token exchange all refuse tok.
func (s stack) dead(t *testing.T, what, tok string, tenant uuid.UUID) {
	t.Helper()
	if got := s.me(tok); got != http.StatusUnauthorized {
		t.Errorf("%s: /v1/me = %d, want 401", what, got)
	}
	if s.active(t, tok) {
		t.Errorf("%s: introspection says active", what)
	}
	if rr := s.exchange(tok, tenant); rr.Code != http.StatusUnauthorized {
		t.Errorf("%s: exchange = %d, want 401", what, rr.Code)
	}
}

func (s stack) live(t *testing.T, what, tok string) {
	t.Helper()
	if got := s.me(tok); got != http.StatusOK {
		t.Errorf("%s: /v1/me = %d, want 200", what, got)
	}
}

func TestLoginOvertakenByAResetGetsADeadToken(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)

	fired := s.resetMidway(t, p)
	rr := s.loginResponse(p, oldPass)
	if !fired() {
		t.Fatal("the reset did not run inside the login")
	}
	expect(t, "login", rr, http.StatusOK)
	s.dead(t, "login overtaken by a reset", jsonField(t, rr, "token"), tenant)

	after := s.loginResponse(p, newPass)
	expect(t, "login after the reset", after, http.StatusOK)
	tok := jsonField(t, after, "token")
	s.live(t, "login after the reset", tok)
	ex := s.exchange(tok, tenant)
	expect(t, "exchange after the reset", ex, http.StatusOK)
	s.live(t, "exchanged after the reset", jsonField(t, ex, "access_token"))
}

func TestExchangeOvertakenByAResetGetsADeadToken(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	// The claim makes the exchange re-check super_admins, which is where the
	// hook sits: after the subject_token is judged, before the mint.
	subject := s.token(t, p, func(c *jwt.AtlasClaims) { c.SuperAdmin = true })

	fired := s.resetMidway(t, p)
	rr := s.exchange(subject, tenant)
	if !fired() {
		t.Fatal("the reset did not run inside the exchange")
	}
	expect(t, "exchange", rr, http.StatusOK)
	s.dead(t, "exchange overtaken by a reset", jsonField(t, rr, "access_token"), tenant)
}

// The token the change kept is old, but what is derived from it must work.
func TestKeptTokenStillSwitchesTenantUntilTheNextReset(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	mine := s.token(t, p)
	expect(t, "change", s.change(mine, oldPass, newPass), http.StatusNoContent)

	rr := s.exchange(mine, tenant)
	expect(t, "exchange of the kept token", rr, http.StatusOK)
	switched := jsonField(t, rr, "access_token")
	s.live(t, "exchanged from the kept token", switched)

	s.resetPassword(t, p, "a third long passphrase here")
	s.dead(t, "kept token after a reset", mine, tenant)
	s.dead(t, "its child after a reset", switched, tenant)
}

// The cutoff is a version, so no host's clock can carry a token past it.
func TestResetRefusesATokenFromAFastClock(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	ahead := s.token(t, p, func(c *jwt.AtlasClaims) {
		c.IssuedAt = time.Now().Add(10 * time.Minute).Unix()
	})
	s.live(t, "before the reset", ahead)
	s.resetPassword(t, p, newPass)
	s.dead(t, "issued by a fast clock", ahead, tenant)
}

func TestSessionMadeAfterTheResetIsRefused(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	store := sessions.NewStore(app, time.Hour)
	// As startLocalSession runs: the password check, then the session row.
	checked, err := users.NewStore(app).VerifyLocalLogin(ctx, tenant, p.email, oldPass)
	if err != nil {
		t.Fatalf("VerifyLocalLogin: %v", err)
	}
	s.resetPassword(t, p, newPass)
	sess, err := store.Create(ctx, sessions.CreateInput{TenantID: tenant, UserID: p.id, Version: checked.SessionVersion})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.Read(ctx, tenant, sess.ID); !errors.Is(err, sessions.ErrRevoked) {
		t.Fatalf("Read = %v, want ErrRevoked", err)
	}
}

// browser is a signed-in session cookie and a client that can redirect.
func (s stack) browser(t *testing.T, p person, pass string) string {
	t.Helper()
	rr := s.loginResponse(p, pass)
	expect(t, "login", rr, http.StatusOK)
	for _, c := range rr.Result().Cookies() {
		if c.Name == sessions.CookieName {
			return c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

func (s stack) authorize(cookie, verifier string, tenant uuid.UUID) *httptest.ResponseRecorder {
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type": {"code"}, "client_id": {s.clientID}, "redirect_uri": {redirectURI},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "tenant_id": {tenant.String()},
	}
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: cookie})
	// The session read is tenant-scoped.
	ctx, err := tenancy.WithTenant(req.Context(), tenant.String())
	if err != nil {
		panic(err)
	}
	return s.send(req.WithContext(ctx))
}

func (s stack) redeem(t *testing.T, rr *httptest.ResponseRecorder, verifier string) *httptest.ResponseRecorder {
	t.Helper()
	expect(t, "authorize", rr, http.StatusFound)
	loc, err := url.Parse(rr.Header().Get("Location"))
	if err != nil || loc.Query().Get("code") == "" {
		t.Fatalf("redirect = %q (%v)", rr.Header().Get("Location"), err)
	}
	return s.form("/oauth/token", url.Values{
		"grant_type": {oauth.GrantTypeAuthorizationCode}, "code": {loc.Query().Get("code")},
		"code_verifier": {verifier}, "redirect_uri": {redirectURI}, "client_id": {s.clientID},
	})
}

func TestAuthorizeOvertakenByAResetGetsADeadToken(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	if err := oauthcode.New(app).RegisterRedirectURI(context.Background(), s.clientID, redirectURI); err != nil {
		t.Fatalf("RegisterRedirectURI: %v", err)
	}
	t.Cleanup(func() {
		exec(t, `DELETE FROM oauth_auth_codes WHERE client_id = $1`, s.clientID)
		exec(t, `DELETE FROM oauth_client_redirect_uris WHERE client_id = $1`, s.clientID)
	})
	verifier := uuid.NewString() + uuid.NewString()

	cookie := s.browser(t, p, oldPass)
	fired := s.resetMidway(t, p)
	// The reset commits after the session is read and before the code exists,
	// so it cannot consume the code.
	rr := s.redeem(t, s.authorize(cookie, verifier, tenant), verifier)
	if !fired() {
		t.Fatal("the reset did not run inside authorize")
	}
	expect(t, "redeem", rr, http.StatusOK)
	s.dead(t, "code made after a reset", jsonField(t, rr, "access_token"), tenant)

	ok := s.redeem(t, s.authorize(s.browser(t, p, newPass), verifier, tenant), verifier)
	expect(t, "redeem after the reset", ok, http.StatusOK)
	s.live(t, "authorization code after the reset", jsonField(t, ok, "access_token"))
}

// device runs RFC 8628: start, approve with approver, poll.
func (s stack) device(t *testing.T, approver string) string {
	t.Helper()
	start := s.form("/oauth/device_authorization", url.Values{"client_id": {s.clientID}})
	expect(t, "device start", start, http.StatusOK)
	deviceCode := jsonField(t, start, "device_code")
	t.Cleanup(func() { exec(t, `DELETE FROM oauth_device_codes WHERE device_code = $1`, deviceCode) })
	body := strings.NewReader(`{"user_code":"` + jsonField(t, start, "user_code") + `"}`)
	req := httptest.NewRequest(http.MethodPost, oauth.PathDeviceApprove, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+approver)
	expect(t, "approve", s.send(req), http.StatusOK)
	poll := s.form("/oauth/token", url.Values{
		"grant_type": {oauth.GrantTypeDeviceCode}, "device_code": {deviceCode}, "client_id": {s.clientID},
	})
	expect(t, "poll", poll, http.StatusOK)
	return jsonField(t, poll, "access_token")
}

func TestDeviceApprovalOvertakenByAResetGetsADeadToken(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)

	approver := s.token(t, p, func(c *jwt.AtlasClaims) { c.WebSignIn = true })
	fired := s.resetMidway(t, p)
	// The reset commits after the approver is authenticated and before the
	// approval is written.
	tok := s.device(t, approver)
	if !fired() {
		t.Fatal("the reset did not run inside the approval")
	}
	s.dead(t, "device approval overtaken by a reset", tok, tenant)

	// A token the change kept approves a device that works.
	after := s.loginResponse(p, newPass)
	expect(t, "login", after, http.StatusOK)
	mine := jsonField(t, after, "token")
	expect(t, "change", s.change(mine, newPass, "a third long passphrase here"), http.StatusNoContent)
	s.live(t, "device approved by the kept token", s.device(t, mine))
}

// A self-change keeps the caller's own session row, moved to the new version,
// and no other.
func TestChangeKeepsTheCallersSessionRowUsable(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	mine, other := s.browser(t, p, oldPass), s.browser(t, p, oldPass)

	body := strings.NewReader(`{"current_password":"` + oldPass + `","new_password":"` + newPass + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/me/password", body)
	req.Header.Set("Authorization", "Bearer "+s.token(t, p))
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: mine})
	expect(t, "change", s.send(req), http.StatusNoContent)

	store := sessions.NewStore(app, time.Hour)
	if _, err := store.Read(ctx, tenant, mine); err != nil {
		t.Errorf("own session: Read = %v, want nil", err)
	}
	if _, err := store.Read(ctx, tenant, other); !errors.Is(err, sessions.ErrRevoked) {
		t.Errorf("other session: Read = %v, want ErrRevoked", err)
	}
}

// claims are the verified claims of a token this stack minted.
func (s stack) claims(t *testing.T, tok string) jwt.AtlasClaims {
	t.Helper()
	c, err := s.signer.Verify(context.Background(), tok)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	return c
}

// A web sign-in after a reset carries both the web sign-in mark (#3230) and
// the session version, on every path that mints one.
func TestWebSignInTokensCarryTheSessionVersionToo(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleViewer)
	if err := oauthcode.New(app).RegisterRedirectURI(context.Background(), s.clientID, redirectURI); err != nil {
		t.Fatalf("RegisterRedirectURI: %v", err)
	}
	t.Cleanup(func() {
		exec(t, `DELETE FROM oauth_auth_codes WHERE client_id = $1`, s.clientID)
		exec(t, `DELETE FROM oauth_client_redirect_uris WHERE client_id = $1`, s.clientID)
	})
	s.resetPassword(t, p, newPass)

	login := s.loginResponse(p, newPass)
	expect(t, "login", login, http.StatusOK)
	tok := jsonField(t, login, "token")
	ex := s.exchange(tok, tenant)
	expect(t, "exchange", ex, http.StatusOK)
	verifier := uuid.NewString() + uuid.NewString()
	code := s.redeem(t, s.authorize(s.browser(t, p, newPass), verifier, tenant), verifier)
	expect(t, "redeem", code, http.StatusOK)

	for what, minted := range map[string]string{
		"password login":  tok,
		"token exchange":  jsonField(t, ex, "access_token"),
		"code redemption": jsonField(t, code, "access_token"),
	} {
		if c := s.claims(t, minted); !c.WebSignIn || c.SessionVersion != 1 {
			t.Errorf("%s: web_sign_in = %v, session_version = %d, want true and 1", what, c.WebSignIn, c.SessionVersion)
		}
	}
	// A device grant is not a web sign-in.
	if c := s.claims(t, s.device(t, tok)); c.WebSignIn || c.SessionVersion != 1 {
		t.Errorf("device grant: web_sign_in = %v, session_version = %d, want false and 1", c.WebSignIn, c.SessionVersion)
	}
}
