//go:build integration

// Integration tests for slice 073: the platform_status singleton + the
// IsFirstInstall / MarkFirstSignin / ResetBootstrap helpers. Real
// Postgres only — the singleton CHECK constraint, RLS public-read, and
// the elevated-only write path are only meaningful against a real database.
// The DB is never mocked.
//
// Run with: go test -tags=integration -race ./internal/platform/...
//
// Required env:
//   DATABASE_URL      - migration role DSN (BYPASSRLS); used as the write
//                       pool and to verify the singleton constraint.
//   DATABASE_URL_APP  - application role DSN (NOSUPERUSER NOBYPASSRLS); used
//                       to verify the public_read RLS policy and to confirm
//                       atlas_app cannot write.

package platform_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/platform"
)

// resetPlatformStatus restores the singleton row to its post-migration
// state (both timestamps NULL). Tests that flip the marker call this in
// a t.Cleanup. Uses the migrate pool because atlas_app has no UPDATE
// policy.
func resetPlatformStatus(t *testing.T, admin *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	_, err := admin.Exec(ctx, `UPDATE platform_status
        SET first_signin_at = NULL, bootstrap_token_consumed_at = NULL`)
	if err != nil {
		t.Fatalf("reset platform_status: %v", err)
	}
}

// TestIsFirstInstall_PublicReadFromAppPool covers AC-14(a): the public_read
// RLS policy lets atlas_app read the singleton row, and a fresh post-
// migration state reports first_install=true.
func TestIsFirstInstall_PublicReadFromAppPool(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	resetPlatformStatus(t, admin)

	s := platform.NewStatus(app, admin)
	got, err := s.IsFirstInstall(context.Background())
	if err != nil {
		t.Fatalf("IsFirstInstall: %v", err)
	}
	if !got {
		t.Fatalf("IsFirstInstall = false; want true on fresh-install state")
	}
}

// TestMarkFirstSignin_FlipsMarker covers AC-14(b): MarkFirstSignin
// flips first_signin_at and the subsequent IsFirstInstall returns false.
func TestMarkFirstSignin_FlipsMarker(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })

	s := platform.NewStatus(app, admin)
	ts := time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)
	did, err := s.MarkFirstSignin(context.Background(), ts)
	if err != nil {
		t.Fatalf("MarkFirstSignin: %v", err)
	}
	if !did {
		t.Fatalf("didWrite = false; want true on the first flip")
	}

	got, err := s.IsFirstInstall(context.Background())
	if err != nil {
		t.Fatalf("IsFirstInstall: %v", err)
	}
	if got {
		t.Fatalf("IsFirstInstall = true; want false after MarkFirstSignin")
	}
}

// TestMarkFirstSignin_Idempotent covers AC-14(c): a second
// MarkFirstSignin call is a no-op (didWrite=false, timestamp unchanged).
func TestMarkFirstSignin_Idempotent(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })

	s := platform.NewStatus(app, admin)
	firstTs := time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)
	if _, err := s.MarkFirstSignin(context.Background(), firstTs); err != nil {
		t.Fatalf("first MarkFirstSignin: %v", err)
	}
	secondTs := firstTs.Add(time.Hour)
	did, err := s.MarkFirstSignin(context.Background(), secondTs)
	if err != nil {
		t.Fatalf("second MarkFirstSignin: %v", err)
	}
	if did {
		t.Fatalf("didWrite = true on second call; want false")
	}

	// Confirm the timestamp is the FIRST one, not the second.
	var stored time.Time
	err = admin.QueryRow(context.Background(), `SELECT first_signin_at FROM platform_status`).Scan(&stored)
	if err != nil {
		t.Fatalf("read platform_status: %v", err)
	}
	if !stored.Equal(firstTs) {
		t.Fatalf("first_signin_at = %v; want %v (first call's timestamp, idempotent)", stored, firstTs)
	}
}

// TestSingletonConstraint covers AC-14(d): the singleton_lock CHECK +
// PRIMARY KEY admits only one row.
func TestSingletonConstraint(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	resetPlatformStatus(t, admin)

	_, err := admin.Exec(context.Background(),
		`INSERT INTO platform_status (singleton_lock) VALUES (TRUE)`)
	if err == nil {
		t.Fatalf("second INSERT succeeded; expected primary-key collision")
	}
}

// TestAppPoolCannotWrite covers the load-bearing P0 safety property:
// atlas_app has no INSERT/UPDATE/DELETE policy on platform_status under
// FORCE ROW LEVEL SECURITY. An UPDATE attempt from the app pool reports
// zero rows affected (RLS-filtered).
func TestAppPoolCannotWrite(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })

	// The app pool may also lack UPDATE GRANT — either way the write must
	// not succeed. We accept either path: a permission error from the
	// GRANT layer, or an RLS-filtered zero-rows result.
	tag, err := app.Exec(context.Background(),
		`UPDATE platform_status SET first_signin_at = now()`)
	if err == nil && tag.RowsAffected() != 0 {
		t.Fatalf("app pool wrote %d rows to platform_status; want 0 (RLS or GRANT must block)", tag.RowsAffected())
	}

	// Confirm the read still sees the fresh-install state.
	s := platform.NewStatus(app, admin)
	got, err := s.IsFirstInstall(context.Background())
	if err != nil {
		t.Fatalf("IsFirstInstall after app-pool write attempt: %v", err)
	}
	if !got {
		t.Fatalf("IsFirstInstall = false; the app-pool write should not have taken effect")
	}
}

// TestResetBootstrap_RefusesWithoutForce covers AC-8's foot-gun gate.
func TestResetBootstrap_RefusesWithoutForce(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })

	s := platform.NewStatus(app, admin)
	if _, err := s.MarkFirstSignin(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("MarkFirstSignin: %v", err)
	}

	err := s.ResetBootstrap(context.Background(), false)
	if err == nil {
		t.Fatalf("ResetBootstrap without --force succeeded; want ErrResetForbidden")
	}
}

// TestResetBootstrap_ForceClearsBoth covers AC-8 with --force.
func TestResetBootstrap_ForceClearsBoth(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })

	s := platform.NewStatus(app, admin)
	if _, err := s.MarkFirstSignin(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("MarkFirstSignin: %v", err)
	}

	if err := s.ResetBootstrap(context.Background(), true); err != nil {
		t.Fatalf("ResetBootstrap --force: %v", err)
	}

	got, err := s.IsFirstInstall(context.Background())
	if err != nil {
		t.Fatalf("IsFirstInstall after reset: %v", err)
	}
	if !got {
		t.Fatalf("IsFirstInstall = false; want true after --force reset")
	}
}

// The BootstrapTenantID and TenantCount tests below need an install with no
// tenants and no users but their own. They used to TRUNCATE tenants and
// users CASCADE on the shared database, which deleted every other suite's
// tenants, users and everything cascading from them (#3094). Each now reads
// and writes empty copies of the two tables through
// dbtest.NewShadowMigratePool, and the shared tables are not touched. The
// RequiresWritePool test is the exception: it seeds and deletes one row of
// its own in public.tenants (#3096).

// TestStatus_BootstrapTenantID_RequiresWritePool guards the
// fix-forward 2026-05-23 invariant: the method MUST use the writePool
// (BYPASSRLS migrate pool), not the readPool. Without a writePool,
// the method falls through to (uuid.Nil, nil) — graceful degradation
// — because the atlas_app readPool cannot see `tenants` or `users`
// rows without a tenant GUC set, and the unauth install-state
// surface has none.
//
// Concretely: seed a tenants row in the shared public table, confirm
// atlas_app cannot see it (RLS, no tenant GUC), then construct a Status
// with writePool=nil but readPool=app. Assert (uuid.Nil, nil) is returned
// — anything else (an error OR a returned UUID) means the method
// regressed back to readPool-based RLS-vulnerable behavior.
//
// Unlike its siblings this test does not use a shadow pool: the RLS check
// needs the row where atlas_app reads, in public.tenants. It seeds one row
// with a fresh id and deletes only that row (#3096), so no other suite's
// tenants are touched.
func TestStatus_BootstrapTenantID_RequiresWritePool(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	ctx := context.Background()

	seeded := uuid.New()
	if _, err := admin.Exec(ctx,
		`INSERT INTO tenants (id, name, is_bootstrap_tenant) VALUES ($1, $2, TRUE)`,
		seeded, "status-requires-write-pool-"+seeded.String()); err != nil {
		t.Fatalf("seed tenants row: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, seeded); err != nil {
			t.Errorf("delete seeded tenant %s: %v", seeded, err)
		}
	})

	// The RLS precondition: atlas_app, with no tenant GUC, cannot see it.
	var visible int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM tenants WHERE id = $1`, seeded).Scan(&visible); err != nil {
		t.Fatalf("app read of seeded tenant: %v", err)
	}
	if visible != 0 {
		t.Fatalf("atlas_app sees %d seeded tenants rows without a tenant GUC; want 0 (RLS)", visible)
	}

	// Construct Status with writePool=nil. The method must NOT try to
	// read via readPool (where RLS hides the row), and must return
	// (uuid.Nil, nil) for graceful degradation.
	s := platform.NewStatus(app, nil)
	got, err := s.BootstrapTenantID(ctx)
	if err != nil {
		t.Fatalf("BootstrapTenantID with nil writePool: err = %v; want nil (graceful degradation)", err)
	}
	if got != uuid.Nil {
		t.Fatalf("BootstrapTenantID with nil writePool: got = %s; want uuid.Nil (would expose RLS-vulnerable readPool)", got)
	}
}

// TestStatus_BootstrapTenantID_PrimaryQueryHitsTenantsRow exercises
// the slice-210 primary lookup: when a `tenants` row exists with
// `is_bootstrap_tenant=true`, BootstrapTenantID returns its id without
// touching the users-fallback path.
//
// Verifies the writePool path (the only correct path — atlas_app
// readPool would see zero rows due to RLS without a tenant GUC).
func TestStatus_BootstrapTenantID_PrimaryQueryHitsTenantsRow(t *testing.T) {
	admin := dbtest.NewShadowMigratePool(t, "tenants", "users")
	app := dbtest.NewAppPool(t)

	want := uuid.MustParse("d0000000-0000-4000-8000-000000000001")
	_, err := admin.Exec(context.Background(),
		`INSERT INTO tenants (id, name, is_bootstrap_tenant) VALUES ($1, 'Default Tenant', TRUE)`,
		want)
	if err != nil {
		t.Fatalf("seed tenants row: %v", err)
	}

	s := platform.NewStatus(app, admin)
	got, err := s.BootstrapTenantID(context.Background())
	if err != nil {
		t.Fatalf("BootstrapTenantID: %v", err)
	}
	if got != want {
		t.Fatalf("BootstrapTenantID = %s; want %s", got, want)
	}
}

// TestStatus_BootstrapTenantID_FallbackToUsers exercises the
// slice-210 fallback: with no `tenants` row, the method falls back to
// the oldest user's tenant_id. This is the path the live atlas-edge
// instance (pre-slice-210 seed.sql) walks until its next re-bootstrap.
func TestStatus_BootstrapTenantID_FallbackToUsers(t *testing.T) {
	admin := dbtest.NewShadowMigratePool(t, "tenants", "users")
	app := dbtest.NewAppPool(t)

	want := uuid.MustParse("e0000000-0000-4000-8000-000000000001")
	// Insert a users row with NO matching tenants row (the pre-slice-210
	// state). The oldest user is by created_at; we rely on the column
	// default of now() — only one user exists, so it's trivially oldest.
	_, err := admin.Exec(context.Background(),
		`INSERT INTO users (id, tenant_id, email, display_name, status)
		 VALUES ($1, $2, $3, $4, 'active')`,
		uuid.MustParse("e0000000-0000-4000-8000-000000000099"),
		want,
		"bootstrap@example.com",
		"Bootstrap")
	if err != nil {
		t.Fatalf("seed users row: %v", err)
	}

	s := platform.NewStatus(app, admin)
	got, err := s.BootstrapTenantID(context.Background())
	if err != nil {
		t.Fatalf("BootstrapTenantID (fallback): %v", err)
	}
	if got != want {
		t.Fatalf("BootstrapTenantID = %s; want %s (fallback to oldest user's tenant)", got, want)
	}
}

// TestStatus_BootstrapTenantID_NoBootstrapAtAll exercises the empty
// state: no tenants, no users. Returns (uuid.Nil, nil) so the
// install-state handler omits the field gracefully.
func TestStatus_BootstrapTenantID_NoBootstrapAtAll(t *testing.T) {
	admin := dbtest.NewShadowMigratePool(t, "tenants", "users")
	app := dbtest.NewAppPool(t)

	s := platform.NewStatus(app, admin)
	got, err := s.BootstrapTenantID(context.Background())
	if err != nil {
		t.Fatalf("BootstrapTenantID (empty install): %v", err)
	}
	if got != uuid.Nil {
		t.Fatalf("BootstrapTenantID = %s; want uuid.Nil", got)
	}
}

// TestStatus_TenantCount counts every tenant through the BYPASSRLS write
// pool (#1851), excluding the all-zeros row (#1885): the reset-bootstrap
// gate reads it to decide whether a tenant admin key may stand in for
// super_admin.
func TestStatus_TenantCount(t *testing.T) {
	admin := dbtest.NewShadowMigratePool(t, "tenants", "users")
	app := dbtest.NewAppPool(t)

	s := platform.NewStatus(app, admin)

	// The all-zeros tenant is not a tenant (#1885): with only that row the
	// install has zero tenants, and it never counts toward the total below.
	if _, err := admin.Exec(context.Background(),
		`INSERT INTO tenants (id, name) VALUES ($1, $2)`,
		uuid.Nil, "all-zeros"); err != nil {
		t.Fatalf("seed all-zeros tenant: %v", err)
	}
	if got, err := s.TenantCount(context.Background()); err != nil || got != 0 {
		t.Fatalf("TenantCount with only the all-zeros row = %d, %v; want 0, nil", got, err)
	}

	for i, id := range []string{
		"e0000000-0000-4000-8000-000000000001",
		"e0000000-0000-4000-8000-000000000002",
	} {
		if _, err := admin.Exec(context.Background(),
			`INSERT INTO tenants (id, name) VALUES ($1, $2)`,
			uuid.MustParse(id), "tenant "+id); err != nil {
			t.Fatalf("seed tenant: %v", err)
		}
		got, err := s.TenantCount(context.Background())
		if err != nil {
			t.Fatalf("TenantCount: %v", err)
		}
		if got != i+1 {
			t.Fatalf("TenantCount = %d, want %d", got, i+1)
		}
	}

	if _, err := platform.NewStatus(app, nil).TenantCount(context.Background()); err == nil {
		t.Fatalf("TenantCount with nil writePool succeeded; want ErrWriteNotConfigured")
	}
}

func TestAnyoneSignedIn(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	ctx := context.Background()
	resetPlatformStatus(t, admin)
	t.Cleanup(func() { resetPlatformStatus(t, admin) })
	if _, err := admin.Exec(ctx, `DELETE FROM sessions`); err != nil {
		t.Fatalf("clear sessions: %v", err)
	}
	s := platform.NewStatus(app, admin)
	want := func(expect bool, when string) {
		t.Helper()
		got, err := s.AnyoneSignedIn(ctx)
		if err != nil || got != expect {
			t.Fatalf("%s: AnyoneSignedIn = %v, %v; want %v", when, got, err, expect)
		}
	}
	want(false, "fresh install")

	// A password or SSO sign-in leaves a session and no marker.
	tenant, user, sess := uuid.New(), uuid.New(), "sess-"+uuid.NewString()
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, `DELETE FROM users WHERE id = $1`, user) // cascades to sessions
	})
	if _, err := admin.Exec(ctx, `INSERT INTO users (id, tenant_id, email, display_name)
		VALUES ($1, $2, $3, 'x')`, user, tenant, user.String()+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO sessions (id, tenant_id, user_id, expires_at, revoked_at)
		VALUES ($1, $2, $3, now() - interval '1 day', now())`, sess, tenant, user); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	want(true, "a signed-out session")

	if _, err := admin.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, sess); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if _, err := s.MarkFirstSignin(ctx, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	want(true, "marker set")

	if _, err := platform.NewStatus(app, nil).AnyoneSignedIn(ctx); err == nil {
		t.Fatal("without the migrate pool the answer must be unknown, not false")
	}
	// cmd/atlas passes a nil *pgxpool.Pool when DATABASE_URL is unset.
	var unset *pgxpool.Pool
	if _, err := platform.NewStatus(app, unset).AnyoneSignedIn(ctx); !errors.Is(err, platform.ErrWriteNotConfigured) {
		t.Fatalf("nil migrate pool: err = %v; want ErrWriteNotConfigured", err)
	}
}
