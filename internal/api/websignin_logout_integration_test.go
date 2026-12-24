//go:build integration

// POST /auth/logout ends the session and its tokens, and ending a session
// holds up against a failure part way and a redemption at the same moment.
package api_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// logout posts /auth/logout with cookie, naming tenant when it is not "". It
// reports whether the response cleared the cookie.
func (e *env3230) logout(t *testing.T, cookie *http.Cookie, tenant string) (status int, cleared bool) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.url+"/auth/logout", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.AddCookie(cookie)
	if tenant != "" {
		req.Header.Set("X-Tenant-Id", tenant)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	for _, c := range resp.Cookies() {
		cleared = cleared || (c.Name == sessions.CookieName && c.MaxAge < 0)
	}
	return resp.StatusCode, cleared
}

func (e *env3230) sessionRevoked(t *testing.T, cookie *http.Cookie) (revoked bool) {
	t.Helper()
	if err := e.admin.QueryRow(context.Background(),
		`SELECT revoked_at IS NOT NULL FROM sessions WHERE id = $1`, cookie.Value).Scan(&revoked); err != nil {
		t.Fatalf("read session: %v", err)
	}
	return revoked
}

func TestLogoutEndsTheSessionAndItsTokens(t *testing.T) {
	e := newEnv3230(t)
	other := e.signIn(t, password3230)
	first := e.grant(t, e.redeemForm(e.authorize(t, other.cookie)))
	pending := e.authorize(t, other.cookie)
	tokens := map[string]string{
		"password sign-in": other.token, "redemption": first, "tenant switched": e.switchTenant(t, first),
	}

	if status, cleared := e.logout(t, other.cookie, e.tenant); status != http.StatusNoContent || !cleared {
		t.Fatalf("logout = %d, cleared %v; want 204 with the cookie cleared", status, cleared)
	}
	if !e.sessionRevoked(t, other.cookie) {
		t.Error("the session row is still live")
	}
	for name, tok := range tokens {
		if got := e.probe(t, tok); got != http.StatusUnauthorized {
			t.Errorf("%s after = %d, want 401", name, got)
		}
	}
	if status, out := e.exchange(t, e.redeemForm(pending)); status != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Errorf("pending code = %d %v; want 400 invalid_grant", status, out)
	}
	if got := e.probe(t, e.web); got != http.StatusOK {
		t.Errorf("the other sign-in = %d, want 200", got)
	}
	if status, _ := e.logout(t, other.cookie, e.tenant); status != http.StatusNoContent {
		t.Errorf("logout again = %d, want 204", status)
	}
}

type soleTenant struct{ id uuid.UUID }

func (s soleTenant) ImplicitTenant(context.Context) (uuid.UUID, error) { return s.id, nil }

func TestLogoutNeedsATenant(t *testing.T) {
	e := newEnv3230(t)

	// Nothing to go on: say so, and keep the cookie for another try.
	if status, cleared := e.logout(t, e.session, ""); status != http.StatusBadRequest || cleared {
		t.Errorf("logout without a tenant = %d, cleared %v; want 400 with the cookie kept", status, cleared)
	}
	// A tenant that does not hold the session ends nothing and says so. An
	// unknown session gets the same answer.
	unknown := &http.Cookie{Name: sessions.CookieName, Value: "unknown"}
	for name, c := range map[string]*http.Cookie{"another tenant": e.session, "unknown session": unknown} {
		tenant := e.tenant
		if c == e.session {
			tenant = uuid.NewString()
		}
		if status, cleared := e.logout(t, c, tenant); status != http.StatusNotFound || cleared {
			t.Errorf("logout, %s = %d, cleared %v; want 404 with the cookie kept", name, status, cleared)
		}
	}
	if e.sessionRevoked(t, e.session) || e.probe(t, e.web) != http.StatusOK {
		t.Fatal("the session ended without its tenant")
	}

	// A single-tenant install implies it.
	e.auth.AttachImplicitTenantResolver(soleTenant{uuid.MustParse(e.tenant)})
	if status, _ := e.logout(t, e.session, ""); status != http.StatusNoContent {
		t.Fatalf("logout = %d, want 204", status)
	}
	if !e.sessionRevoked(t, e.session) || e.probe(t, e.web) != http.StatusUnauthorized {
		t.Error("the session or its token survived")
	}
}

// The row is revoked and the tokens are not, as when the revocation list
// cannot be written: asking again finishes the job.
func TestEndingASessionAgainFinishesAPartialRevoke(t *testing.T) {
	e := newEnv3230(t)
	other := e.signIn(t, password3230)
	_, others := e.sessionRows(t, e.web)
	if len(others) != 1 {
		t.Fatalf("others = %v, want 1", others)
	}
	var userID uuid.UUID
	if err := e.admin.QueryRow(context.Background(),
		`SELECT user_id FROM sessions WHERE id = $1`, other.cookie.Value).Scan(&userID); err != nil {
		t.Fatalf("session user: %v", err)
	}
	if _, err := e.admin.Exec(context.Background(),
		`UPDATE sessions SET revoked_at = now() WHERE id = $1`, other.cookie.Value); err != nil {
		t.Fatalf("revoke row: %v", err)
	}
	if got := e.probe(t, other.token); got != http.StatusOK {
		t.Fatalf("token with only the row revoked = %d, want 200", got)
	}
	if got := e.endSession(t, e.web, others[0]); got != http.StatusNoContent {
		t.Fatalf("end session = %d, want 204", got)
	}
	if got := e.probe(t, other.token); got != http.StatusUnauthorized {
		t.Errorf("token after the retry = %d, want 401", got)
	}
}

// lockWaiters waits until want backends are waiting on a lock.
func (e *env3230) lockWaiters(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		// pg_locks, unlike pg_stat_activity's wait columns, is open to every
		// role. The integration tier runs one test at a time.
		if err := e.admin.QueryRow(context.Background(),
			`SELECT count(DISTINCT pid) FROM pg_locks WHERE NOT granted`).Scan(&n); err != nil {
			t.Fatalf("pg_locks: %v", err)
		}
		if n >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d backends wait on a lock, want %d", n, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Whichever of a redemption and a revoke gets the session row first, no token
// is left working.
func TestRedeemingWhileASessionEnds(t *testing.T) {
	for _, first := range []string{"redeem", "revoke"} {
		t.Run(first+" first", func(t *testing.T) {
			e := newEnv3230(t)
			other := e.signIn(t, password3230)
			code := e.authorize(t, other.cookie)
			_, others := e.sessionRows(t, e.web)
			if len(others) != 1 {
				t.Fatalf("others = %v, want 1", others)
			}

			ctx := context.Background()
			hold, err := e.admin.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = hold.Rollback(ctx) }()
			if _, err := hold.Exec(ctx, `SELECT 1 FROM sessions WHERE id = $1 FOR UPDATE`, other.cookie.Value); err != nil {
				t.Fatalf("lock: %v", err)
			}

			var issued string
			var ended int
			done := make(chan struct{}, 2)
			redeem := func() {
				defer func() { done <- struct{}{} }()
				_, out := e.exchange(t, e.redeemForm(code))
				issued, _ = out["access_token"].(string)
			}
			revoke := func() {
				defer func() { done <- struct{}{} }()
				ended = e.endSession(t, e.web, others[0])
			}
			a, b := redeem, revoke
			if first == "revoke" {
				a, b = revoke, redeem
			}
			go a()
			e.lockWaiters(t, 1)
			go b()
			e.lockWaiters(t, 2)
			if err := hold.Rollback(ctx); err != nil {
				t.Fatalf("release: %v", err)
			}
			<-done
			<-done

			if ended != http.StatusNoContent {
				t.Fatalf("end session = %d, want 204", ended)
			}
			if (first == "redeem") != (issued != "") {
				t.Errorf("token issued = %v with %s first", issued != "", first)
			}
			if issued != "" {
				if got := e.probe(t, issued); got != http.StatusUnauthorized {
					t.Errorf("token issued during the revoke = %d, want 401", got)
				}
			}
		})
	}
}

func TestSignInColumnMigrationsGoDownAndUp(t *testing.T) {
	ctx := context.Background()
	admin := dbtest.NewMigratePool(t)
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	run := func(name string) {
		t.Helper()
		f, err := os.Open("../../migrations/sql/" + name)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer func() { _ = f.Close() }()
		body, err := io.ReadAll(f)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if _, err := tx.Conn().PgConn().Exec(ctx, string(body)).ReadAll(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	columns := func() string {
		t.Helper()
		var got []string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(table_name || '.' || column_name ORDER BY table_name), '{}')
			FROM information_schema.columns WHERE table_schema = 'public'
			AND (table_name, column_name) IN (('sessions', 'sign_ins'), ('oauth_auth_codes', 'session_ref'))`,
		).Scan(&got); err != nil {
			t.Fatalf("columns: %v", err)
		}
		return strings.Join(got, ",")
	}
	const both = "oauth_auth_codes.session_ref,sessions.sign_ins"

	run("20261392000000_oauth_code_session_ref.down.sql")
	run("20261391000000_session_sign_ins.down.sql")
	if got := columns(); got != "" {
		t.Fatalf("after down: %q, want neither column", got)
	}
	run("20261391000000_session_sign_ins.sql")
	run("20261392000000_oauth_code_session_ref.sql")
	if got := columns(); got != both {
		t.Errorf("after up: %q, want %q", got, both)
	}
}
