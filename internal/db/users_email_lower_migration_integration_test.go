//go:build integration

// #3312 — migration 20261357000000 against accounts whose addresses differ
// only in letter case: it stops, names the command that lists them, and
// changes none. Everything runs in one transaction that rolls back.

package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgoodric/security-atlas/internal/auth/users"
)

const usersEmailLowerUp = "../../migrations/sql/20261357000000_users_email_lower_unique.sql"

func TestUsersEmailLowerMigration_StopsOnDuplicatesAndChangesNothing(t *testing.T) {
	if adminPool == nil || appPool == nil {
		t.Skip("DATABASE_URL / DATABASE_URL_APP not set")
	}
	up := readMigration(t, usersEmailLowerUp)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// A role RLS binds must not report a clean install. Asked before the
	// transaction below locks users.
	if _, err := users.DuplicateEmails(ctx, appPool); err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Errorf("list as the app role = %v, want a row_security error", err)
	}

	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("admin Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DROP INDEX users_email_lower_per_tenant_unique`); err != nil {
		t.Fatalf("drop index: %v", err)
	}
	dup, other := uuid.New(), uuid.New()
	first, second := uuid.New(), uuid.New()
	for _, u := range []struct {
		id, tenant uuid.UUID
		email      string
	}{
		{first, dup, "Ada-3312@example.test"},
		{second, dup, "ada-3312@example.test"},
		// The same address in another tenant is not a duplicate.
		{uuid.New(), other, "ADA-3312@example.test"},
	} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, tenant_id, email, display_name, status) VALUES ($1, $2, $3, 'u', 'active')`,
			u.id, u.tenant, u.email); err != nil {
			t.Fatalf("insert %s: %v", u.email, err)
		}
	}
	snapshot := func() string {
		var s string
		if err := tx.QueryRow(ctx, `SELECT string_agg(u::text, E'\n' ORDER BY u.id) FROM users u WHERE tenant_id = ANY($1)`,
			[]uuid.UUID{dup, other}).Scan(&s); err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		return s
	}
	// A local account assigned to a tenant carries a synthetic issuer, which
	// is no IdP.
	for id, issuer := range map[uuid.UUID]string{first: users.LocalSyntheticIssuer, second: "https://idp.test/"} {
		if _, err := tx.Exec(ctx, `UPDATE users SET idp_issuer = $2, idp_subject = 'ada' WHERE id = $1`, id, issuer); err != nil {
			t.Fatalf("issuer: %v", err)
		}
	}
	before := snapshot()

	run, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	_, err = run.Exec(ctx, up)
	_ = run.Rollback(ctx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("migration with duplicates = %v, want a Postgres error", err)
	}
	if !strings.Contains(pgErr.Hint, "atlas-cli users duplicate-emails") {
		t.Errorf("hint = %q, want the listing command", pgErr.Hint)
	}
	if said := pgErr.Message + pgErr.Detail + pgErr.Hint; strings.Contains(strings.ToLower(said), "ada-3312") {
		t.Errorf("the error prints an address: %q", said)
	}
	if after := snapshot(); after != before {
		t.Errorf("accounts changed:\n%s\nwas:\n%s", after, before)
	}

	accounts, err := users.DuplicateEmails(ctx, tx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	listed := map[uuid.UUID]uuid.UUID{}
	for _, a := range accounts {
		listed[a.UserID] = a.TenantID
		if want := map[uuid.UUID]string{first: "", second: "sso"}[a.UserID]; a.SignIn != want {
			t.Errorf("sign-in of %s = %q, want %q", a.UserID, a.SignIn, want)
		}
	}
	if len(listed) != 2 || listed[first] != dup || listed[second] != dup {
		t.Errorf("listed = %v, want the two accounts of tenant %s", listed, dup)
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET email = 'ada-3312+old@example.test' WHERE id = $1`, second); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatalf("migration after resolving: %v", err)
	}
}
