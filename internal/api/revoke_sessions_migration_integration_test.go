//go:build integration

// Migration 20261390 ends every live session, and the tokens of its owner.
package api_test

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestRevokeSessionsMigrationEndsLiveSessions(t *testing.T) {
	ctx := context.Background()
	admin := dbtest.NewMigratePool(t)
	up, err := os.ReadFile("../../migrations/sql/20261390000000_revoke_sessions.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	// Rolled back: the migration ends every session in the database.
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tenant, live, idle := uuid.New(), uuid.New(), uuid.New()
	insert := func(user uuid.UUID, expires string) string {
		t.Helper()
		id := "it-migration-" + uuid.NewString()
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, tenant_id, email, display_name, status, time_zone)
			VALUES ($1, $2, $3, 'M', 'active', '')`, user, tenant, id+"@example.invalid"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO sessions
			(id, tenant_id, user_id, idp_issuer, idp_subject, expires_at, session_version)
			VALUES ($1, $2, $3, '', '', now() + $4::interval, 0)`, id, tenant, user, expires); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		return id
	}
	liveID := insert(live, "1 hour")
	expiredID := insert(idle, "-1 hour")

	if _, err := tx.Conn().PgConn().Exec(ctx, string(up)).ReadAll(); err != nil {
		t.Fatalf("migration: %v", err)
	}

	revoked := func(id string) (r bool) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM sessions WHERE id = $1`, id).Scan(&r); err != nil {
			t.Fatalf("read session: %v", err)
		}
		return r
	}
	if !revoked(liveID) {
		t.Error("a live session survived")
	}
	if revoked(expiredID) {
		t.Error("an expired session was rewritten")
	}
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM user_session_cutoffs WHERE user_id = $1`, live).Scan(&version); err != nil || version != 1 {
		t.Errorf("session version of a user with a live session = %d, %v; want 1", version, err)
	}
	err = tx.QueryRow(ctx, `SELECT version FROM user_session_cutoffs WHERE user_id = $1`, idle).Scan(&version)
	if err != pgx.ErrNoRows {
		t.Errorf("user with no live session was cut off: %d, %v", version, err)
	}
}
