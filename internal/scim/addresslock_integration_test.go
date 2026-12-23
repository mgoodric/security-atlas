//go:build integration

// #3262: a SCIM replace and an SSO sign-in that carry the same new address for
// one user take the address lock and the user row in the same order.
package scim_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/scim"
)

func TestReplaceDoesNotDeadlockWithASignInCarryingTheSameAddress(t *testing.T) {
	tenant := seedTenant(t, "scim-3262-"+uuid.NewString()[:8])
	store := newProvStore()
	u, err := store.Provision(tenantCtx(t, tenant), uuid.New(), tenant.String(), scim.ProvisionInput{
		UserName: "old-3262@example.com", DisplayName: "U", Active: true,
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	const next = "new-3262@example.com"

	ctx := context.Background()
	signIn, err := adminPool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = signIn.Rollback(ctx) }()
	var pid int
	if err := signIn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	// The upsert's two steps, apart so the replace can run between them: its
	// insert trigger takes the address lock, then ON CONFLICT DO UPDATE locks
	// the user row.
	if _, err := signIn.Exec(ctx, `SELECT lock_user_email($1, $2)`, tenant, next); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := store.Replace(tenantCtx(t, tenant), uuid.New(), tenant.String(), u.ID,
			scim.ReplaceInput{UserName: next, DisplayName: "U", Active: true})
		done <- err
	}()
	deadline := time.After(30 * time.Second)
	for blocked := false; !blocked; {
		if err := adminPool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1::int = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("replace returned %v without waiting for the sign-in", err)
		case <-deadline:
			t.Fatal("replace never blocked on the sign-in")
		case <-time.After(20 * time.Millisecond):
		}
	}
	if _, err := signIn.Exec(ctx, `UPDATE users SET email = $3 WHERE tenant_id = $1 AND id = $2`,
		tenant, u.ID, next); err != nil {
		t.Fatalf("sign-in update: %v", err)
	}
	if err := signIn.Commit(ctx); err != nil {
		t.Fatalf("sign-in commit: %v", err)
	}
	if err := <-done; err != nil {
		t.Errorf("replace: %v", err)
	}
}
