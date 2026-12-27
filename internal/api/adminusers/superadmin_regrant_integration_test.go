//go:build integration

// #3377: super_admin is not granted while a password of the person's that can
// sign in was last set through an admin's reset link. Removal, restore, link
// issue, redemption, password change and grant all go through the real code.
package adminusers_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/adminsuperadmins"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/tenancymw"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/password"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
)

const (
	firstPass3377 = "correct horse battery staple"
	linkPass3377  = "an entirely different passphrase"
	ownPass3377   = "a third phrase nobody else knows"
)

func resetStore3377(t *testing.T) *localpassword.Store {
	t.Helper()
	return resetStoreOn3377(t, adminPool)
}

func resetStoreOn3377(t *testing.T, authPool *pgxpool.Pool) *localpassword.Store {
	t.Helper()
	h, err := bearer.NewHasher([]byte("test-bearer-hash-key-32-bytes-ok!!"))
	if err != nil {
		t.Fatalf("NewHasher: %v", err)
	}
	return localpassword.NewStore(appPool, h, superadmin.NewDBChecker(authPool))
}

// tenant3377 is seedTenant478 that also removes what these tests add.
func tenant3377(t *testing.T, name string) uuid.UUID {
	t.Helper()
	id := seedTenant478(t, name)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = adminPool.Exec(ctx, `DELETE FROM local_password_resets WHERE tenant_id = $1`, id)
		_, _ = adminPool.Exec(ctx, `DELETE FROM local_credentials WHERE tenant_id = $1`, id)
	})
	return id
}

func withPassword3377(t *testing.T, tenant, user uuid.UUID) {
	t.Helper()
	hash, err := password.Hash(firstPass3377)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if _, err := adminPool.Exec(context.Background(),
		`INSERT INTO local_credentials (user_id, tenant_id, password_hash, algo) VALUES ($1, $2, $3, $4)`,
		user, tenant, hash, password.Algorithm); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
}

func issueLink3377(t *testing.T, s *localpassword.Store, tenant, issuer, target uuid.UUID) string {
	t.Helper()
	_, token, err := s.Issue(context.Background(), tenant,
		localpassword.Actor{UserID: issuer, Principal: "user:" + issuer.String()}, target)
	if err != nil {
		t.Fatalf("issue link: %v", err)
	}
	return token
}

func resetByLink3377(t *testing.T, s *localpassword.Store, tenant, issuer, target uuid.UUID) {
	t.Helper()
	if err := s.Redeem(context.Background(), issueLink3377(t, s, tenant, issuer, target), linkPass3377); err != nil {
		t.Fatalf("redeem: %v", err)
	}
}

func ownChange3377(t *testing.T, s *localpassword.Store, tenant, user uuid.UUID, current string) {
	t.Helper()
	if err := s.Change(context.Background(), localpassword.ChangeInput{
		TenantID: tenant, UserID: user, Current: current, New: ownPass3377,
	}); err != nil {
		t.Fatalf("change: %v", err)
	}
}

// grant3377 asks, as the super_admin actor, for target to be granted.
func grant3377(t *testing.T, tenant, actor, target uuid.UUID) (int, string) {
	t.Helper()
	return grantOn3377(t, adminPool, tenant, actor, target)
}

func grantOn3377(t *testing.T, authPool *pgxpool.Pool, tenant, actor, target uuid.UUID) (int, string) {
	t.Helper()
	h := adminsuperadmins.New(appPool).SetAuthPool(authPool)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := jwtmw.WithClaimsForTest(req.Context(), &jwt.AtlasClaims{
				RegisteredClaims: jwt.RegisteredClaims{Subject: actor.String()},
				CurrentTenantID:  tenant,
				AvailableTenants: []uuid.UUID{tenant},
				SuperAdmin:       true,
			})
			ctx = authctx.WithCredential(ctx, credstore.Credential{
				ID: "jwt:test", TenantID: tenant.String(), UserID: actor.String(), IsAdmin: true,
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Use(tenancymw.Middleware)
	r.Post("/v1/admin/super-admins", h.Grant)
	rr := doJSON(t, r, http.MethodPost, "/v1/admin/super-admins", map[string]any{"user_id": target.String()})
	return rr.Code, rr.Body.String()
}

const (
	ownAccount3377   = "the account you picked has"
	otherAccount3377 = "another account of this person"
)

func wantRefused3377(t *testing.T, tenant, actor, target uuid.UUID, which string) {
	t.Helper()
	code, body := grant3377(t, tenant, actor, target)
	if code != http.StatusConflict || !strings.Contains(body, which) ||
		!strings.Contains(body, "change that account's password in Settings") {
		t.Fatalf("grant = %d %s, want 409 saying to change the password", code, body)
	}
	if hasGrant3288(t, target) {
		t.Fatal("refused grant was written")
	}
}

func wantGranted3377(t *testing.T, tenant, actor, target uuid.UUID) {
	t.Helper()
	if code, body := grant3377(t, tenant, actor, target); code != http.StatusOK {
		t.Fatalf("grant = %d %s, want 200", code, body)
	}
	if !hasGrant3288(t, target) {
		t.Fatal("no grant written")
	}
}

// people3377 is one tenant with a super_admin, a tenant admin and a local
// account.
func people3377(t *testing.T, name string) (tenant, super, admin, target uuid.UUID) {
	t.Helper()
	isolateSuperAdmins(t)
	tenant = tenant3377(t, name)
	super = member3288(t, tenant, "viewer")
	seedSuperAdmin(t, super)
	admin = member3288(t, tenant, "admin")
	target = member3288(t, tenant, "viewer")
	withPassword3377(t, tenant, target)
	return tenant, super, admin, target
}

func TestGrantAfterResetLink_RefusedUntilOwnChange_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, admin, target := people3377(t, "test-3377-flow")
	s := resetStore3377(t)
	// A password nobody has changed or reset is no bar.
	wantGranted3377(t, tenant, super, target)

	h := newTenantAdminRouter478(t, tenant, admin)
	rr := doJSON(t, h, http.MethodPost, "/v1/admin/users/revoke", revokeBody(target, tenant, true))
	if rr.Code != http.StatusOK || grantOutcome3288(t, rr.Body.Bytes()) != "ended" {
		t.Fatalf("remove = %d %s, want the grant ended", rr.Code, rr.Body)
	}
	rr = doJSON(t, h, http.MethodPost, "/v1/admin/users/assign", assignBody3288(target, tenant))
	if rr.Code != http.StatusOK {
		t.Fatalf("restore = %d %s, want 200", rr.Code, rr.Body)
	}
	resetByLink3377(t, s, tenant, admin, target)
	wantRefused3377(t, tenant, super, target, ownAccount3377)

	// A second link that is issued and not used changes nothing.
	issueLink3377(t, s, tenant, admin, target)
	wantRefused3377(t, tenant, super, target, ownAccount3377)

	ownChange3377(t, s, tenant, target, linkPass3377)
	wantGranted3377(t, tenant, super, target)
}

func TestGrantAfterResetLink_OperatorResetClears_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, admin, target := people3377(t, "test-3377-operator")
	s := resetStore3377(t)
	resetByLink3377(t, s, tenant, admin, target)
	wantRefused3377(t, tenant, super, target, ownAccount3377)

	var email string
	if err := adminPool.QueryRow(context.Background(),
		`SELECT email FROM users WHERE id = $1`, target).Scan(&email); err != nil {
		t.Fatalf("read email: %v", err)
	}
	if err := s.OperatorSet(context.Background(), tenant, email, ownPass3377); err != nil {
		t.Fatalf("operator set: %v", err)
	}
	wantGranted3377(t, tenant, super, target)
}

// The person's account in another tenant counts while it can sign in.
func TestGrantAfterResetLink_OtherTenantAccount_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, _, target := people3377(t, "test-3377-person")
	other := tenant3377(t, "test-3377-person-other")
	otherAdmin := member3288(t, other, "admin")
	sibling := member3288(t, other, "viewer")
	withPassword3377(t, other, sibling)
	if _, err := adminPool.Exec(context.Background(),
		`UPDATE users SET idp_issuer = 'atlas-local', idp_subject = $3 WHERE id IN ($1, $2)`,
		target, sibling, target.String()); err != nil {
		t.Fatalf("link accounts: %v", err)
	}
	s := resetStore3377(t)
	resetByLink3377(t, s, other, otherAdmin, sibling)
	// The person changing the password of another account does not help.
	ownChange3377(t, s, tenant, target, firstPass3377)
	wantRefused3377(t, tenant, super, target, otherAccount3377)

	deactivate3288(t, sibling)
	wantGranted3377(t, tenant, super, target)
}

// An account with no local password is not affected, whatever history it has.
func TestGrantAfterResetLink_NoLocalPassword_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, admin, target := people3377(t, "test-3377-sso")
	resetByLink3377(t, resetStore3377(t), tenant, admin, target)
	if _, err := adminPool.Exec(context.Background(),
		`DELETE FROM local_credentials WHERE user_id = $1`, target); err != nil {
		t.Fatalf("drop credential: %v", err)
	}
	wantGranted3377(t, tenant, super, target)
}

// A grant already held is still the no-op it was.
func TestGrantAfterResetLink_AlreadyHeld_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, admin, target := people3377(t, "test-3377-held")
	s := resetStore3377(t)
	resetByLink3377(t, s, tenant, admin, target)
	seedSuperAdmin(t, target)
	if code, body := grant3377(t, tenant, super, target); code != http.StatusOK {
		t.Fatalf("re-grant = %d %s, want 200", code, body)
	}
}

// A redemption that waits on a grant in progress sees the grant once it has
// committed, and sets no password.
func TestRedeem_WaitsForGrantInProgress_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, _, admin, target := people3377(t, "test-3377-race")
	s := resetStore3377(t)
	token := issueLink3377(t, s, tenant, admin, target)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := localpassword.LockAgainstGrants(ctx, tx); err != nil {
		t.Fatalf("lock: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Redeem(ctx, token, linkPass3377) }()
	select {
	case err := <-done:
		t.Fatalf("redeem did not wait for the grant: %v", err)
	case <-time.After(2 * time.Second):
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')`, target); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := <-done; !errors.Is(err, localpassword.ErrInvalidLink) {
		t.Fatalf("redeem = %v, want ErrInvalidLink", err)
	}
}

// The grant takes the same lock, so it reads the history after a redemption
// in progress has committed.
func TestGrant_WaitsForRedemptionInProgress_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, _, target := people3377(t, "test-3377-race-grant")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := localpassword.LockAgainstGrants(ctx, tx); err != nil {
		t.Fatalf("lock: %v", err)
	}
	done := make(chan int, 1)
	go func() {
		code, _ := grant3377(t, tenant, super, target)
		done <- code
	}()
	select {
	case code := <-done:
		t.Fatalf("grant did not wait for the redemption: %d", code)
	case <-time.After(2 * time.Second):
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO me_audit_log (tenant_id, user_id, action, before, after)
		 VALUES ($1, $2, $3, '{}', '{}')`, tenant, target, localpassword.ActionResetAccept); err != nil {
		t.Fatalf("record reset: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if code := <-done; code != http.StatusConflict {
		t.Fatalf("grant = %d, want 409", code)
	}
}

// waitLockWaiters3377 returns once n transactions wait for the grant lock.
func waitLockWaiters3377(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var got int
		if err := adminPool.QueryRow(context.Background(),
			`SELECT count(*) FROM pg_locks
			  WHERE locktype = 'advisory' AND NOT granted AND classid = $1::int4::oid
			    AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
			int32(advisorylock.PasswordResetGrant)).Scan(&got); err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("lock waiters = %d, want %d", got, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// holdLock3377 takes the grant lock and returns the call that lets it go.
func holdLock3377(ctx context.Context, t *testing.T) (release func()) {
	t.Helper()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := localpassword.LockAgainstGrants(ctx, tx); err != nil {
		t.Fatalf("lock: %v", err)
	}
	return func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("release: %v", err)
		}
	}
}

// A real redemption queued ahead of a real grant: the grant is refused.
func TestRedeemThenGrant_Queued_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, admin, target := people3377(t, "test-3377-redeem-first")
	s := resetStore3377(t)
	token := issueLink3377(t, s, tenant, admin, target)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	release := holdLock3377(ctx, t)
	redeemed := make(chan error, 1)
	go func() { redeemed <- s.Redeem(ctx, token, linkPass3377) }()
	waitLockWaiters3377(t, 1)
	granted := make(chan int, 1)
	go func() {
		code, _ := grant3377(t, tenant, super, target)
		granted <- code
	}()
	waitLockWaiters3377(t, 2)
	release()

	if err := <-redeemed; err != nil {
		t.Fatalf("redeem = %v, want nil", err)
	}
	if code := <-granted; code != http.StatusConflict || hasGrant3288(t, target) {
		t.Fatalf("grant = %d, want 409 and no grant", code)
	}
}

// A real grant queued ahead of a real redemption: the link no longer works.
func TestGrantThenRedeem_Queued_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, admin, target := people3377(t, "test-3377-grant-first")
	s := resetStore3377(t)
	token := issueLink3377(t, s, tenant, admin, target)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	release := holdLock3377(ctx, t)
	granted := make(chan int, 1)
	go func() {
		code, _ := grant3377(t, tenant, super, target)
		granted <- code
	}()
	waitLockWaiters3377(t, 1)
	redeemed := make(chan error, 1)
	go func() { redeemed <- s.Redeem(ctx, token, linkPass3377) }()
	waitLockWaiters3377(t, 2)
	release()

	if code := <-granted; code != http.StatusOK {
		t.Fatalf("grant = %d, want 200", code)
	}
	if err := <-redeemed; !errors.Is(err, localpassword.ErrInvalidLink) {
		t.Fatalf("redeem = %v, want ErrInvalidLink", err)
	}
}

// A link issued before a grant does not work after it.
func TestRedeem_LinkIssuedBeforeGrant_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, admin, target := people3377(t, "test-3377-earlier-link")
	s := resetStore3377(t)
	token := issueLink3377(t, s, tenant, admin, target)
	wantGranted3377(t, tenant, super, target)
	if err := s.Redeem(context.Background(), token, linkPass3377); !errors.Is(err, localpassword.ErrInvalidLink) {
		t.Fatalf("redeem = %v, want ErrInvalidLink", err)
	}
	ownChange3377(t, s, tenant, target, firstPass3377)
}

// With one auth-pool connection, a redemption and a grant waiting behind it
// both finish: the redemption takes its connection before the lock.
func TestRedeemAndGrant_OneAuthConnection_3377(t *testing.T) {
	skipIfNoAdminPool(t)
	tenant, super, admin, target := people3377(t, "test-3377-one-conn")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg := adminPool.Config()
	cfg.MaxConns, cfg.MinConns = 1, 0
	one, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer one.Close()
	s := resetStoreOn3377(t, one)
	token := issueLink3377(t, s, tenant, admin, target)

	release := holdLock3377(ctx, t)
	redeemed := make(chan error, 1)
	go func() {
		rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
		defer rcancel()
		redeemed <- s.Redeem(rctx, token, linkPass3377)
	}()
	waitLockWaiters3377(t, 1)
	granted := make(chan int, 1)
	go func() {
		code, _ := grantOn3377(t, one, tenant, super, target)
		granted <- code
	}()
	// Long enough for the grant to reach the pool or the lock.
	time.Sleep(time.Second)
	release()

	if err := <-redeemed; err != nil {
		t.Fatalf("redeem = %v, want nil", err)
	}
	select {
	case code := <-granted:
		if code != http.StatusConflict {
			t.Fatalf("grant = %d, want 409", code)
		}
	case <-ctx.Done():
		t.Fatal("grant did not finish")
	}
}
