//go:build integration

// #3225 review: a link carries its issuer's authority, loses every race
// cleanly, and never reaches the logs.
package invites_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/api/adminusers"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/notify/email"
)

func secretOf(token string) string { return token[strings.Index(token, ".")+1:] }

// issuerOf is the user whose standing the invite rests on.
func issuerOf(t *testing.T, inviteID uuid.UUID) uuid.UUID {
	t.Helper()
	return uuid.MustParse(str(t, `SELECT created_by::text FROM local_invites WHERE id = $1`, inviteID))
}

// An admin who has since lost the standing to grant the role takes their
// open links with them.
func TestLinkDiesWithItsIssuersAdminStanding(t *testing.T) {
	for name, change := range map[string][]string{
		"demoted": {`UPDATE user_roles SET role = 'viewer' WHERE tenant_id = $1 AND user_id = $2`},
		"removed": {
			`DELETE FROM user_roles WHERE tenant_id = $1 AND user_id = $2`,
			`UPDATE users SET status = 'disabled' WHERE tenant_id = $1 AND id = $2::uuid`,
		},
		// SCIM deprovisioning disables the user and leaves the role rows.
		"disabled": {`UPDATE users SET status = 'disabled' WHERE tenant_id = $1 AND id = $2::uuid`},
	} {
		t.Run(name, func(t *testing.T) {
			s, tenant := newStack(t), seedTenant(t)
			boss := s.member(t, tenant, authz.RoleAdmin)
			got := s.invite(t, boss, "heir@example.test", authz.RoleAdmin)
			issuer := issuerOf(t, got.Invite.ID)
			for _, q := range change {
				exec(t, q, tenant, issuer.String())
			}
			rr := s.accept(got.Token, goodPass)
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), invites.ErrInvalidLink.Error()) {
				t.Fatalf("accept = %d %s, want the dead-link answer", rr.Code, rr.Body.String())
			}
			if n := str(t, `SELECT count(*)::text FROM users WHERE tenant_id = $1 AND email = 'heir@example.test'`, tenant); n != "0" {
				t.Errorf("accounts created = %s, want 0", n)
			}
		})
	}
}

// Reissuing puts the link in the reissuer's hands, so it is their standing
// that counts from then on.
func TestReissueMakesTheReissuerTheIssuer(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	first := s.member(t, tenant, authz.RoleAdmin)
	second := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, first, "handover@example.test", authz.RoleViewer)
	original := issuerOf(t, got.Invite.ID)

	rr := s.do(second, http.MethodPost, "/v1/admin/users/invites/"+got.Invite.ID.String()+"/reissue", map[string]any{})
	if rr.Code != http.StatusOK {
		t.Fatalf("reissue = %d %s", rr.Code, rr.Body.String())
	}
	var again issued
	if err := json.Unmarshal(rr.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	reissuer := issuerOf(t, got.Invite.ID)
	if reissuer == original {
		t.Fatal("reissue kept the first issuer")
	}
	email := str(t, `SELECT email FROM users WHERE id = $1`, reissuer)
	list := s.do(first, http.MethodGet, "/v1/admin/users/invites", nil)
	if !strings.Contains(list.Body.String(), `"invited_by":"`+email+`"`) {
		t.Errorf("pending list does not name the issuer %s: %s", email, list.Body.String())
	}
	exec(t, `DELETE FROM user_roles WHERE tenant_id = $1 AND user_id = $2`, tenant, reissuer.String())
	if rr := s.accept(again.Token, goodPass); rr.Code != http.StatusBadRequest {
		t.Errorf("accept after the reissuer lost admin = %d", rr.Code)
	}
}

// A token that says admin is not enough: the roster has to say so too.
func TestStaleAdminSessionCannotIssue(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	exec(t, `UPDATE users SET status = 'disabled' WHERE tenant_id = $1`, tenant)
	rr := s.do(boss, http.MethodPost, "/v1/admin/users/invites",
		map[string]any{"email": "late@example.test", "display_name": "L", "role": "admin"})
	if rr.Code != http.StatusForbidden {
		t.Errorf("create = %d %s, want 403", rr.Code, rr.Body.String())
	}
}

// waitUntilBlockedBy returns once some session waits on a lock the backend
// pid holds. An accept that answers first never waited.
func waitUntilBlockedBy(t *testing.T, pid int, done <-chan int) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		if str(t, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
		            WHERE $1::int = ANY(pg_blocking_pids(pid)))::text`, pid) == "true" {
			return
		}
		select {
		case code := <-done:
			t.Fatalf("accept answered %d without waiting for the open transaction", code)
		case <-deadline:
			t.Fatal("accept never blocked on the open transaction")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// acceptDuring starts an accept while a transaction holding sql is still
// open, then commits it, and returns the accept's status.
func (s stack) acceptDuring(t *testing.T, token, sql string, args ...any) int {
	t.Helper()
	ctx := context.Background()
	tx, err := admin.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- s.accept(token, goodPass).Code }()
	waitUntilBlockedBy(t, pid, done)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return <-done
}

// SSO or SCIM committing the same address while a link is being accepted is
// a dead link, not a server error.
func TestAccountAppearingDuringAcceptIsADeadLink(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "collide@example.test", authz.RoleViewer)
	code := s.acceptDuring(t, got.Token,
		`INSERT INTO users (id, tenant_id, email, display_name, status)
		 VALUES (gen_random_uuid(), $1, 'collide@example.test', 'From SSO', 'active')`, tenant)
	if code != http.StatusBadRequest {
		t.Errorf("accept = %d, want 400", code)
	}
}

func TestAccountDifferingOnlyInCaseIsADeadLink(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	got := s.invite(t, boss, "cased@example.test", authz.RoleViewer)
	exec(t, `INSERT INTO users (id, tenant_id, email, display_name, status)
	         VALUES (gen_random_uuid(), $1, 'Cased@Example.test', 'From SCIM', 'active')`, tenant)
	if rr := s.accept(got.Token, goodPass); rr.Code != http.StatusBadRequest {
		t.Errorf("accept = %d %s, want 400", rr.Code, rr.Body.String())
	}
}

// Accept against cancel: exactly one wins.
func TestCancelRacingAcceptHasOneWinner(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	for i := range 5 {
		addr := "cancel-race-" + string(rune('a'+i)) + "@example.test"
		got := s.invite(t, boss, addr, authz.RoleViewer)
		var accepted, cancelled int
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); accepted = s.accept(got.Token, goodPass).Code }()
		go func() {
			defer wg.Done()
			cancelled = s.do(boss, http.MethodPost, "/v1/admin/users/invites/"+got.Invite.ID.String()+"/cancel", nil).Code
		}()
		wg.Wait()
		users := str(t, `SELECT count(*)::text FROM users WHERE tenant_id = $1 AND email = $2`, tenant, addr)
		switch {
		case accepted == http.StatusOK && cancelled == http.StatusNotFound && users == "1":
		case accepted == http.StatusBadRequest && cancelled == http.StatusNoContent && users == "0":
		default:
			t.Errorf("accept=%d cancel=%d users=%s", accepted, cancelled, users)
		}
	}
}

// Accept against reissue: the old link is used, or it is dead. Never both
// an account and a fresh link.
func TestReissueRacingAcceptHasOneWinner(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)
	for i := range 5 {
		addr := "reissue-race-" + string(rune('a'+i)) + "@example.test"
		got := s.invite(t, boss, addr, authz.RoleViewer)
		var accepted, reissued int
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); accepted = s.accept(got.Token, goodPass).Code }()
		go func() {
			defer wg.Done()
			reissued = s.do(boss, http.MethodPost, "/v1/admin/users/invites/"+got.Invite.ID.String()+"/reissue", map[string]any{}).Code
		}()
		wg.Wait()
		users := str(t, `SELECT count(*)::text FROM users WHERE tenant_id = $1 AND email = $2`, tenant, addr)
		switch {
		case accepted == http.StatusOK && reissued == http.StatusNotFound && users == "1":
		case accepted == http.StatusBadRequest && reissued == http.StatusOK && users == "0":
		default:
			t.Errorf("accept=%d reissue=%d users=%s", accepted, reissued, users)
		}
	}
}

// quotingRelay is an SMTP server that refuses the message and quotes all of
// it back in the refusal.
func quotingRelay(t *testing.T) (port int, received func() string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var mu sync.Mutex
	var body strings.Builder
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				in := bufio.NewScanner(c)
				say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
				say("220 relay")
				inData := false
				for in.Scan() {
					line := in.Text()
					switch {
					case inData && line == ".":
						inData = false
						mu.Lock()
						quoted := strings.ReplaceAll(strings.ReplaceAll(body.String(), "\r", " "), "\n", " ")
						mu.Unlock()
						say("554 refused: " + quoted)
					case inData:
						mu.Lock()
						body.WriteString(line + "\n")
						mu.Unlock()
					case strings.HasPrefix(line, "DATA"):
						inData = true
						say("354 go on")
					case strings.HasPrefix(line, "QUIT"):
						say("221 bye")
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, func() string { mu.Lock(); defer mu.Unlock(); return body.String() }
}

// No log line carries the link's secret: not on create, reissue, accept,
// refusal, or when the mail server refuses the message and quotes it.
func TestSecretNeverReachesTheLogs(t *testing.T) {
	var logs bytes.Buffer
	var mu sync.Mutex
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &logs}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	s, tenant := newStack(t), seedTenant(t)
	boss := s.member(t, tenant, authz.RoleAdmin)

	port, received := quotingRelay(t)
	cfg := email.Config{Host: "127.0.0.1", Port: port, Sender: "atlas@example.test", BaseURL: issuer, Timeout: 5 * time.Second}
	h := adminusers.NewInviteHandler(invites.NewStore(app, hasher(t))).WithEmail(cfg, email.NewSMTPProvider(cfg))
	relayed := s
	router := chi.NewRouter()
	router.Post("/v1/admin/users/invites", h.Create)
	router.Post("/v1/admin/users/invites/{id}/reissue", h.Reissue)
	relayed.admin = s.wrap(t, router)

	rr := relayed.do(boss, http.MethodPost, "/v1/admin/users/invites", map[string]any{
		"email": "quoted@example.test", "display_name": "Q", "role": "viewer", "send_email": true})
	var created issued
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || rr.Code != http.StatusCreated || created.EmailSent {
		t.Fatalf("create = %d %s, want a link and email_sent false", rr.Code, rr.Body.String())
	}
	if !strings.Contains(received(), secretOf(created.Token)) {
		t.Fatal("the relay never got the link, so this proves nothing")
	}
	rr = relayed.do(boss, http.MethodPost, "/v1/admin/users/invites/"+created.Invite.ID.String()+"/reissue",
		map[string]any{"send_email": true})
	var reissued issued
	if err := json.Unmarshal(rr.Body.Bytes(), &reissued); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("reissue = %d %s", rr.Code, rr.Body.String())
	}
	s.accept(created.Token, goodPass)  // replaced
	s.accept(reissued.Token, "short")  // weak password
	s.accept(reissued.Token, goodPass) // used
	s.accept(reissued.Token, goodPass) // spent

	mu.Lock()
	defer mu.Unlock()
	out := logs.String()
	if !strings.Contains(out, "send invite email") || !strings.Contains(out, "smtp_code=554") {
		t.Fatalf("the send failure was not logged: %q", out)
	}
	for _, secret := range []string{secretOf(created.Token), secretOf(reissued.Token)} {
		if strings.Contains(out, secret) {
			t.Errorf("a link secret is in the logs:\n%s", out)
		}
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}
