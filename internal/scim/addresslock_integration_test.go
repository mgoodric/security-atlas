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

	"github.com/mgoodric/security-atlas/internal/auth/users"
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
	verified := true
	signIn := func(email string) error {
		_, err := users.NewStore(appPool).UpsertOIDC(tenantCtx(t, tenant), users.UpsertOIDCInput{
			TenantID: tenant, Email: email, DisplayName: "U",
			Issuer: "https://idp.example.test", Subject: "sub-3262", EmailVerified: &verified,
		})
		return err
	}
	// Binds the sign-in to the SCIM row.
	if err := signIn("old-3262@example.com"); err != nil {
		t.Fatalf("first sign-in: %v", err)
	}

	// Hold the user row so both writes are under way at once, the replace
	// first: without its address lock it would queue on the row, the sign-in
	// would take the address, and each would then wait for the other.
	ctx := context.Background()
	holder, err := adminPool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	var pid int
	if err := holder.QueryRow(ctx, `SELECT pg_backend_pid() FROM users WHERE id = $1 FOR UPDATE`, u.ID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	// waitQueued waits until n backends wait on the holder, directly or
	// behind one another.
	waitQueued := func(n int) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var got int
			if err := adminPool.QueryRow(ctx, `WITH RECURSIVE q(pid) AS (
				SELECT pid FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))
				UNION
				SELECT a.pid FROM pg_stat_activity a JOIN q ON q.pid = ANY(pg_blocking_pids(a.pid)))
				SELECT count(*) FROM q`, pid).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got >= n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d of %d writes queued", got, n)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	replaced, signedIn := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := store.Replace(tenantCtx(t, tenant), uuid.New(), tenant.String(), u.ID,
			scim.ReplaceInput{UserName: next, DisplayName: "U", Active: true})
		replaced <- err
	}()
	waitQueued(1)
	go func() { signedIn <- signIn(next) }()
	waitQueued(2)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-replaced; err != nil {
		t.Errorf("replace: %v", err)
	}
	if err := <-signedIn; err != nil {
		t.Errorf("sign-in: %v", err)
	}
}
