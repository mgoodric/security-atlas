//go:build integration

// #3312: sign-ins that carry one address in two letter cases. Each test holds
// the address so both writes are under way at once.
package users_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type signInResult struct {
	user users.User
	err  error
}

func signInAs(t *testing.T, tenant uuid.UUID, subject, email string) <-chan signInResult {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatal(err)
	}
	verified := true
	out := make(chan signInResult, 1)
	go func() {
		u, err := users.NewStore(bootstrapAppPool).UpsertOIDC(ctx, users.UpsertOIDCInput{
			TenantID: tenant, Email: email, DisplayName: "U",
			Issuer: "https://idp.example.test", Subject: subject, EmailVerified: &verified,
		})
		out <- signInResult{u, err}
	}()
	return out
}

// holding runs write in an open transaction, starts the sign-ins, waits until
// n backends queue behind it and commits.
func holding(t *testing.T, n int, start func(), write string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := bootstrapAdminPool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, write, args...); err != nil {
		t.Fatalf("held write: %v", err)
	}
	start()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var got int
		if err := bootstrapAdminPool.QueryRow(ctx, `WITH RECURSIVE q(pid) AS (
			SELECT pid FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))
			UNION
			SELECT a.pid FROM pg_stat_activity a JOIN q ON q.pid = ANY(pg_blocking_pids(a.pid)))
			SELECT count(*) FROM q`, pid).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got >= n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d sign-ins queued", got, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func accountsFor(t *testing.T, tenant uuid.UUID, email string) int {
	t.Helper()
	return countRows(t, `SELECT COUNT(*) FROM users WHERE tenant_id = $1 AND lower(email) = lower($2)`, tenant, email)
}

func TestSignInsAtOnceWithDifferentCase(t *testing.T) {
	const lock = `SELECT lock_user_email($1, $2)`

	t.Run("one principal gets one account", func(t *testing.T) {
		tenant := uuid.New()
		var a, b <-chan signInResult
		holding(t, 2, func() {
			a = signInAs(t, tenant, "sub-one", "Twice@example.test")
			b = signInAs(t, tenant, "sub-one", "twice@example.test")
		}, lock, tenant, "twice@example.test")
		ra, rb := <-a, <-b
		if ra.err != nil || rb.err != nil {
			t.Fatalf("sign-ins = %v, %v; want both to succeed", ra.err, rb.err)
		}
		if ra.user.ID != rb.user.ID || accountsFor(t, tenant, "twice@example.test") != 1 {
			t.Errorf("accounts differ: %s, %s", ra.user.ID, rb.user.ID)
		}
	})

	t.Run("two principals: one is refused", func(t *testing.T) {
		tenant := uuid.New()
		var a, b <-chan signInResult
		holding(t, 2, func() {
			a = signInAs(t, tenant, "sub-a", "Shared@example.test")
			b = signInAs(t, tenant, "sub-b", "shared@example.test")
		}, lock, tenant, "shared@example.test")
		ra, rb := <-a, <-b
		won, lost := ra.err, rb.err
		if won != nil {
			won, lost = lost, won
		}
		if won != nil || !errors.Is(lost, users.ErrIdentityConflict) {
			t.Fatalf("sign-ins = %v, %v; want one success and one ErrIdentityConflict", ra.err, rb.err)
		}
		if n := accountsFor(t, tenant, "shared@example.test"); n != 1 {
			t.Errorf("accounts = %d, want 1", n)
		}
	})

	t.Run("links the SCIM account committed while it signed in", func(t *testing.T) {
		tenant, id := uuid.New(), uuid.New()
		var a <-chan signInResult
		holding(t, 1, func() { a = signInAs(t, tenant, "sub-scim", "person@example.test") },
			`INSERT INTO users (id, tenant_id, email, display_name, status, scim_managed)
			 VALUES ($1, $2, 'Person@Example.test', 'From SCIM', 'active', true)`, id, tenant)
		r := <-a
		if r.err != nil || r.user.ID != id {
			t.Fatalf("sign-in = %s, %v; want the SCIM account %s", r.user.ID, r.err, id)
		}
	})

	t.Run("a changed address that another account holds is refused", func(t *testing.T) {
		tenant := uuid.New()
		for subject, email := range map[string]string{"sub-x": "x@example.test", "sub-y": "y@example.test"} {
			if r := <-signInAs(t, tenant, subject, email); r.err != nil {
				t.Fatalf("first sign-in %s: %v", subject, r.err)
			}
		}
		if r := <-signInAs(t, tenant, "sub-y", "X@example.test"); !errors.Is(r.err, users.ErrIdentityConflict) {
			t.Errorf("sign-in = %v, want ErrIdentityConflict", r.err)
		}
	})
}
