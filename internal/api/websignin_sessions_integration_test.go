//go:build integration

// Ending a session from the settings page ends the tokens of that sign-in,
// and only a web sign-in may do it.
package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const verifierSess = "it-sessions-verifier-0123456789-0123456789-0123456789"

// browser is one password sign-in: the token and the session cookie.
type browser struct {
	token  string
	cookie *http.Cookie
}

func (e *env3230) signIn(t *testing.T, password string) browser {
	t.Helper()
	resp, err := http.Post(e.url+"/auth/local/login", "application/json", strings.NewReader(
		`{"tenant_id":"`+e.tenant+`","email":"`+email3230+`","password":"`+password+`"}`))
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
	b := browser{token: out.Token}
	for _, c := range resp.Cookies() {
		if c.Name == sessions.CookieName {
			b.cookie = c
		}
	}
	if b.cookie == nil {
		t.Fatal("login set no session cookie")
	}
	return b
}

// authorize writes the code the authorize endpoint would issue to the session
// behind cookie. That the endpoint records the session is asserted in
// internal/api/oauth.
func (e *env3230) authorize(t *testing.T, cookie *http.Cookie) string {
	t.Helper()
	var userID uuid.UUID
	var version int64
	if err := e.admin.QueryRow(context.Background(),
		`SELECT user_id, session_version FROM sessions WHERE id = $1`, cookie.Value).Scan(&userID, &version); err != nil {
		t.Fatalf("session user: %v", err)
	}
	tenant := uuid.MustParse(e.tenant)
	// Redemption accepts only the shape authorize issues: 32 bytes, base64url.
	sum := sha256.Sum256([]byte(uuid.NewString()))
	code := base64.RawURLEncoding.EncodeToString(sum[:])
	if _, err := oauthcode.New(e.app).Insert(context.Background(), oauthcode.InsertParams{
		Code: code, ClientID: e.clientID, RedirectURI: redirect3230,
		CodeChallenge: challenge3230(verifierSess), CodeChallengeMethod: oauthcode.PKCEMethodS256,
		UserID: userID, CurrentTenantID: tenant, AvailableTenants: []uuid.UUID{tenant},
		RolesJSON: []byte(`{"` + e.tenant + `":["admin"]}`), TTL: time.Minute,
		SessionRef: oauthcode.SessionRef(cookie.Value), SessionVersion: version,
	}); err != nil {
		t.Fatalf("insert code: %v", err)
	}
	return code
}

func (e *env3230) redeemForm(code string) url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifierSess},
		"redirect_uri": {redirect3230}, "client_id": {e.clientID},
	}
}

func (e *env3230) probe(t *testing.T, token string) int {
	t.Helper()
	status, _ := e.call(t, http.MethodGet, "/v1/me/sessions", token, "application/json", "")
	return status
}

// sessionRows lists sessions as token sees them: the handle of the one it is
// on, and the handles of the rest.
func (e *env3230) sessionRows(t *testing.T, token string) (current string, others []string) {
	t.Helper()
	status, out := e.call(t, http.MethodGet, "/v1/me/sessions", token, "application/json", "")
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, out)
	}
	rows, _ := out["sessions"].([]any)
	for _, r := range rows {
		row, _ := r.(map[string]any)
		id, _ := row["id"].(string)
		if row["is_current"] == true {
			current = id
		} else {
			others = append(others, id)
		}
	}
	return current, others
}

func (e *env3230) endSession(t *testing.T, token, handle string) int {
	t.Helper()
	status, _ := e.call(t, http.MethodDelete, "/v1/me/sessions/"+handle, token, "application/json", "")
	return status
}

// signOutOthers is DELETE /v1/me/sessions, with the cookie when the caller has one.
func (e *env3230) signOutOthers(t *testing.T, token string, cookie *http.Cookie) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, e.url+"/v1/me/sessions", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("sign out others: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestEndingOneSessionEndsItsTokens(t *testing.T) {
	e := newEnv3230(t)
	other := e.signIn(t, password3230)

	// Every way the other browser got a token from its session.
	first := e.grant(t, e.redeemForm(e.authorize(t, other.cookie)))
	second := e.grant(t, e.redeemForm(e.authorize(t, other.cookie)))
	pending := e.authorize(t, other.cookie)
	tokens := map[string]string{
		"password sign-in": other.token, "first redemption": first,
		"second redemption": second, "tenant switched": e.switchTenant(t, first),
	}
	for name, tok := range tokens {
		if got := e.probe(t, tok); got != http.StatusOK {
			t.Fatalf("%s before = %d, want 200", name, got)
		}
	}

	// A password browser holds no session cookie in the web app, so the
	// token alone has to say which row is current.
	current, others := e.sessionRows(t, e.web)
	if current == "" || len(others) != 1 {
		t.Fatalf("current = %q, others = %v; want one of each", current, others)
	}
	if got := e.endSession(t, e.web, others[0]); got != http.StatusNoContent {
		t.Fatalf("end session = %d, want 204", got)
	}
	for name, tok := range tokens {
		if got := e.probe(t, tok); got != http.StatusUnauthorized {
			t.Errorf("%s after = %d, want 401", name, got)
		}
	}
	if status, out := e.exchange(t, e.redeemForm(pending)); status != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Errorf("code issued before the session ended = %d %v; want 400 invalid_grant", status, out)
	}
	if got := e.probe(t, e.web); got != http.StatusOK {
		t.Errorf("caller after = %d, want 200", got)
	}
	// Ending it again finishes the job rather than failing.
	if got := e.endSession(t, e.web, others[0]); got != http.StatusNoContent {
		t.Errorf("end again = %d, want 204", got)
	}
}

// Signing out revokes a token, not the session row: the same cookie must
// still be able to get a working token.
func TestSessionStillWorksAfterOneTokenIsRevoked(t *testing.T) {
	e := newEnv3230(t)
	first := e.grant(t, e.redeemForm(e.authorize(t, e.session)))
	// As POST /oauth/revoke, which this server does not mount, records it.
	claims, err := e.signer.Verify(context.Background(), first)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	until := time.Now().Add(time.Hour)
	if err := revocation.New(e.app).RevokeSignIn(context.Background(), claims, until, until, "it-sessions", ""); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if got := e.probe(t, first); got != http.StatusUnauthorized {
		t.Fatalf("revoked token = %d, want 401", got)
	}
	if got := e.probe(t, e.grant(t, e.redeemForm(e.authorize(t, e.session)))); got != http.StatusOK {
		t.Errorf("next token of the session = %d, want 200", got)
	}
}

func TestSignOutOthersKeepsTheCaller(t *testing.T) {
	e := newEnv3230(t)
	otherWeb := e.signIn(t, password3230)
	switched := e.switchTenant(t, e.web)

	status, out := e.signOutOthers(t, switched, e.session)
	if status != http.StatusOK || out["revoked_count"] != float64(1) {
		t.Fatalf("sign out others = %d %v; want 200 with 1 session", status, out)
	}
	if got := e.probe(t, switched); got != http.StatusOK {
		t.Errorf("the switched token that asked = %d, want 200", got)
	}
	if got := e.probe(t, e.switchTenant(t, switched)); got != http.StatusOK {
		t.Errorf("a switch from it = %d, want 200", got)
	}
	if got := e.probe(t, otherWeb.token); got != http.StatusUnauthorized {
		t.Errorf("other web sign-in = %d, want 401", got)
	}
	if got := e.probe(t, e.grant(t, e.redeemForm(e.authorize(t, e.session)))); got != http.StatusOK {
		t.Errorf("a new token from the kept session = %d, want 200", got)
	}
}

// Only the token that asks survives, not its whole sign-in: asking with the
// original token ends the one it was switched to.
func TestSignOutOthersKeepsOnlyTheAskingToken(t *testing.T) {
	e := newEnv3230(t)
	switched := e.switchTenant(t, e.web)
	if status, out := e.signOutOthers(t, e.web, e.session); status != http.StatusOK {
		t.Fatalf("sign out others = %d %v", status, out)
	}
	if got := e.probe(t, e.web); got != http.StatusOK {
		t.Errorf("the token that asked = %d, want 200", got)
	}
	if got := e.probe(t, switched); got != http.StatusUnauthorized {
		t.Errorf("the token switched from it = %d, want 401", got)
	}
}

// After a tenant switch the caller's sessions are still in the home tenant.
func TestSignOutOthersAfterATenantSwitch(t *testing.T) {
	e := newEnv3230(t)
	otherWeb := e.signIn(t, password3230)

	claims, err := e.signer.Verify(context.Background(), e.web)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	elsewhere := uuid.New()
	claims.SignInID, claims.ID = claims.SignIn(), uuid.NewString()
	claims.CurrentTenantID = elsewhere
	claims.AvailableTenants = append(claims.AvailableTenants, elsewhere)
	claims.Roles[elsewhere] = []string{"viewer"}
	if _, err := e.admin.Exec(context.Background(),
		`INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
		 SELECT $1, id::text, 'viewer', 'it-sessions' FROM users WHERE tenant_id = $2 AND email = $3`,
		elsewhere, e.tenant, email3230); err != nil {
		t.Fatalf("grant viewer elsewhere: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.admin.Exec(context.Background(), `DELETE FROM user_roles WHERE tenant_id = $1`, elsewhere)
	})
	switched, err := e.signer.Sign(context.Background(), claims)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}

	status, out := e.signOutOthers(t, switched, nil)
	if status != http.StatusOK || out["revoked_count"] != float64(1) {
		t.Fatalf("sign out others = %d %v; want 200 with 1 session", status, out)
	}
	if got := e.probe(t, otherWeb.token); got != http.StatusUnauthorized {
		t.Errorf("other web sign-in = %d, want 401", got)
	}
	if got := e.probe(t, e.grant(t, e.redeemForm(e.authorize(t, e.session)))); got != http.StatusOK {
		t.Errorf("a new token from the kept session = %d, want 200", got)
	}
	// Nothing left to end: it is still recorded, in the home tenant.
	if status, out := e.signOutOthers(t, switched, nil); status != http.StatusOK {
		t.Fatalf("again = %d %v", status, out)
	}
	var n int
	if err := e.admin.QueryRow(context.Background(),
		`SELECT count(*) FROM me_audit_log WHERE tenant_id = $1 AND action = 'session.revoke'`,
		e.tenant).Scan(&n); err != nil || n != 2 {
		t.Errorf("audit rows = %d, %v; want 2", n, err)
	}
}

func TestOnlyAWebSignInEndsSessions(t *testing.T) {
	e := newEnv3230(t)
	otherWeb := e.signIn(t, password3230)
	_, others := e.sessionRows(t, e.web)
	if len(others) != 1 {
		t.Fatalf("others = %v, want 1", others)
	}
	for name, token := range map[string]string{
		"command-line login": e.device(t),
		"key-derived token":  e.keyToken(t, "admin"),
	} {
		if status, out := e.signOutOthers(t, token, nil); status != http.StatusForbidden {
			t.Errorf("%s: sign out others = %d %v; want 403", name, status, out)
		}
		if got := e.endSession(t, token, others[0]); got != http.StatusForbidden {
			t.Errorf("%s: end one = %d, want 403", name, got)
		}
	}
	if got := e.probe(t, otherWeb.token); got != http.StatusOK {
		t.Errorf("other web sign-in = %d, want 200", got)
	}
	var live int
	if err := e.admin.QueryRow(context.Background(),
		`SELECT count(*) FROM sessions WHERE tenant_id = $1 AND revoked_at IS NULL`, e.tenant).Scan(&live); err != nil || live != 2 {
		t.Errorf("live sessions = %d, %v; want 2", live, err)
	}
}

// The way back in after a lockout: an operator sets the password, and the
// password sign-in that follows may make every gated change.
func TestOperatorPasswordResetGivesAWebSignIn(t *testing.T) {
	e := newEnv3230(t)
	ctx, err := tenancy.WithTenant(context.Background(), e.tenant)
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	const next = "another long passphrase for the operator"
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := localpassword.NewStore(e.admin, nil, nil).OperatorSet(ctx, uuid.MustParse(e.tenant), email3230, next); err != nil {
		t.Fatalf("OperatorSet: %v", err)
	}
	b := e.signIn(t, next)
	for _, w := range accountWrites {
		if _, out := e.call(t, w.method, w.path, b.token, "application/json", w.body); out["code"] == "web_sign_in_required" {
			t.Errorf("%s %s refused: %v", w.method, w.path, out)
		}
	}
}
