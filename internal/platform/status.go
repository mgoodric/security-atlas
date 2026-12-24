// Package platform exposes platform-level read/write helpers that sit
// outside the tenancy model. The Status type backs the slice-073 first-time
// login UX: a singleton `platform_status` row records whether the platform
// has ever seen a successful sign-in.
//
// Two surfaces:
//
//   - IsFirstInstall(ctx) — public read. Used by the public GET
//     /v1/install-state endpoint. May run on any pool because the
//     migration grants SELECT to atlas_app and policy public_read is
//     USING (true).
//
//   - MarkFirstSignin(ctx, at) — elevated write. Must run on the migrate
//     pool (BYPASSRLS) because the migration intentionally grants atlas_app
//     no UPDATE policy on platform_status. Idempotent: only writes when
//     first_signin_at IS NULL; subsequent calls are no-ops. This is the
//     load-bearing P0-A1 property — the marker flips exactly once.
//
//   - ResetBootstrap(ctx, force) — elevated write used by the
//     atlas-cli `credentials issue --reset-bootstrap` recovery flag
//     (slice 073 AC-8). Clears bootstrap_token_consumed_at. Refuses
//     unless first_signin_at IS NULL OR force == true. Also runs on the
//     migrate pool.
//
// Why two pools? The read path is hot (every page render of /login on
// every visitor); the write path is rare (once per platform lifetime,
// plus the occasional recovery). Splitting them keeps the read on the
// app pool's connection budget and lets the write path run BYPASSRLS
// without exposing atlas_app to any cross-tenant mutation surface.
package platform

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DBExecutor is the narrow interface over pgxpool.Pool / pgx.Conn that
// Status uses. Defined for testability and to keep the dependency on
// jackc/pgx narrow (Status doesn't need transactions).
type DBExecutor interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Status reads and writes the singleton platform_status row.
//
// readPool: any pool with SELECT on platform_status. The app pool is fine
//
//	(the migration's public_read RLS policy is USING (true)).
//
// writePool: must be the migrate pool (BYPASSRLS). atlas_app has no
//
//	INSERT/UPDATE/DELETE policy under FORCE ROW LEVEL SECURITY and
//	would silently no-op (RLS-filtered zero rows) on a write attempt.
//	May be nil for unit-only tests that only exercise reads; in that
//	case MarkFirstSignin and ResetBootstrap return ErrWriteNotConfigured.
type Status struct {
	readPool  DBExecutor
	writePool DBExecutor
}

// ErrWriteNotConfigured is returned by write methods when the Status was
// constructed without a write pool. cmd/atlas configures both pools; unit
// servers that exercise only the read path leave the write pool nil.
var ErrWriteNotConfigured = errors.New("platform: write pool not configured (need migrate-role pool)")

// ErrResetForbidden is returned by ResetBootstrap when first_signin_at is
// already set and force was not supplied. The recovery flag exists for
// the case where the platform was never signed into; re-issuing the
// bootstrap token after a real user is on the system is a foot-gun and
// requires --force.
var ErrResetForbidden = errors.New("platform: refusing to reset bootstrap marker; real user has signed in (pass --force to override)")

// NewStatus constructs a Status. readPool is required; writePool may be
// nil for read-only servers.
func NewStatus(readPool DBExecutor, writePool DBExecutor) *Status {
	// A nil *pgxpool.Pool in an interface is not a nil interface.
	if p, ok := writePool.(*pgxpool.Pool); ok && p == nil {
		writePool = nil
	}
	return &Status{readPool: readPool, writePool: writePool}
}

// IsFirstInstall returns true when the singleton row's first_signin_at
// column is NULL — i.e. no successful sign-in has yet been recorded.
// Returns an error only when the read fails (no row found counts as
// an error: the migration seeds the row, so its absence is a corrupted
// install and the caller should surface that loudly).
func (s *Status) IsFirstInstall(ctx context.Context) (bool, error) {
	if s.readPool == nil {
		return false, errors.New("platform: read pool not configured")
	}
	var firstSigninAt *time.Time
	err := s.readPool.QueryRow(ctx, `SELECT first_signin_at FROM platform_status`).Scan(&firstSigninAt)
	if err != nil {
		return false, fmt.Errorf("platform: read platform_status: %w", err)
	}
	return firstSigninAt == nil, nil
}

// BootstrapTenantID returns the canonical bootstrap-tenant id for the
// fresh-install login UX (slice 210, closing the slice 209 BE/FE
// contract gap). Returns `uuid.Nil` with a nil error when no bootstrap
// tenant can be resolved — callers treat that as "no tenant_id to
// surface" and degrade gracefully.
//
// POOL SELECTION (fix-forward 2026-05-23): this method MUST run
// against the writePool (the BYPASSRLS migrate pool), not the
// readPool. Both `tenants` and `users` are tenant-scoped tables under
// FORCE ROW LEVEL SECURITY (migrations 20260511000012 +
// 20260521010000); the read policy on each filters by
// `current_tenant_matches(tenant_id)`. The `/v1/install-state`
// surface is INTENTIONALLY unauthenticated (slice 073 contract), so
// no `app.current_tenant` GUC is set on the request, and
// `current_tenant_matches(...)` evaluates to NULL → row hidden. The
// migrate pool's BYPASSRLS attribute is the only way to resolve the
// bootstrap tenant id without first authenticating the caller —
// which would be circular (the caller is on the login page and needs
// the tenant id to sign in).
//
// When the write pool is nil (unit-test servers that exercise only
// the read path), this method returns `(uuid.Nil, nil)` — the
// install-state handler treats that as "no tenant_id to surface" and
// omits the field gracefully. This mirrors the existing
// MarkFirstSignin / ResetBootstrap shape where a missing write pool
// is a soft failure.
//
// Resolution order (writePool):
//
//  1. PRIMARY: `SELECT id FROM tenants WHERE is_bootstrap_tenant = TRUE
//     LIMIT 1`. Going forward, the `deploy/docker/bootstrap/seed.sql`
//     step populates this row on every fresh install.
//
//  2. FALLBACK: `SELECT tenant_id FROM users ORDER BY created_at ASC
//     LIMIT 1`. Used ONLY when the primary query returns no rows —
//     i.e. installs that pre-date the slice 210 seed.sql change (the
//     existing atlas-edge instance). The bootstrap user is by
//     construction the oldest user, so its tenant_id is the canonical
//     bootstrap tenant by definition. This is a graceful-degradation
//     path for already-deployed installs; not a permanent contract.
//
// Any DB failure other than `pgx.ErrNoRows` is propagated to the
// caller so the slice-210 install-state handler can log + omit the
// field.
func (s *Status) BootstrapTenantID(ctx context.Context) (uuid.UUID, error) {
	if s.writePool == nil {
		// No BYPASSRLS pool available — graceful degradation. Reading
		// via readPool would return zero rows (RLS hides them without
		// a tenant GUC), which would be observationally identical to
		// "no bootstrap tenant" but for the wrong reason. Returning
		// `(uuid.Nil, nil)` makes the handler omit the field, the FE
		// falls back to the legacy bearer-paste card. This is the
		// same shape unit-test servers (no write pool wired) see.
		return uuid.Nil, nil
	}
	var tid uuid.UUID
	err := s.writePool.QueryRow(ctx,
		`SELECT id FROM tenants WHERE is_bootstrap_tenant = TRUE LIMIT 1`).Scan(&tid)
	if err == nil {
		return tid, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, fmt.Errorf("platform: bootstrap tenant primary lookup: %w", err)
	}
	// FALLBACK path. The primary `tenants` lookup found nothing — assume
	// a pre-slice-210 installed instance where seed.sql never populated
	// the tenants row. Use the oldest user's tenant_id as the canonical
	// bootstrap tenant.
	err = s.writePool.QueryRow(ctx,
		`SELECT tenant_id FROM users ORDER BY created_at ASC LIMIT 1`).Scan(&tid)
	if err == nil {
		return tid, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		// No tenants AND no users — a genuinely empty install. Caller
		// treats `uuid.Nil` as "no tenant_id".
		return uuid.Nil, nil
	}
	return uuid.Nil, fmt.Errorf("platform: bootstrap tenant fallback lookup: %w", err)
}

// SignInEndsFirstInstall reports whether a sign-in by userID to tenantID
// ends the first-install state: the user is an admin of the bootstrap tenant,
// or a super admin. A super admin is matched as the token resolver matches
// one: on this user row, or on a row of the same IdP principal in another
// tenant. It reads across tenants, so it needs the migrate pool.
func (s *Status) SignInEndsFirstInstall(ctx context.Context, userID, tenantID uuid.UUID) (bool, error) {
	if s.writePool == nil {
		return false, ErrWriteNotConfigured
	}
	bootstrap, err := s.BootstrapTenantID(ctx)
	if err != nil {
		return false, err
	}
	var ends bool
	err = s.writePool.QueryRow(ctx,
		`SELECT EXISTS (
             SELECT 1 FROM user_roles
              WHERE tenant_id = $2 AND $2::uuid = $3::uuid
                AND user_id = ($1::uuid)::text AND role = 'admin')
         OR EXISTS (
             SELECT 1 FROM users me
               JOIN users u
                 ON u.id = me.id
                 OR (me.idp_issuer <> '' AND me.idp_subject <> '' AND u.status = 'active'
                     AND u.idp_issuer = me.idp_issuer AND u.idp_subject = me.idp_subject)
               JOIN super_admins sa ON sa.user_id = u.id
              WHERE me.id = $1 AND me.tenant_id = $2)`,
		userID, tenantID, bootstrap).Scan(&ends)
	if err != nil {
		return false, fmt.Errorf("platform: read sign-in role: %w", err)
	}
	return ends, nil
}

// AnyoneSignedIn reports whether any person has signed in: the first-sign-in
// marker is set, or a session exists. The marker is set by the pasted-token
// sign-in and by an admin's password, invite or SSO sign-in. A session also
// covers other users and installs that signed in before those set it. It
// reads across tenants,
// so it needs the migrate pool and returns ErrWriteNotConfigured without it.
func (s *Status) AnyoneSignedIn(ctx context.Context) (bool, error) {
	if s.writePool == nil {
		return false, ErrWriteNotConfigured
	}
	var signedIn bool
	err := s.writePool.QueryRow(ctx,
		`SELECT first_signin_at IS NOT NULL OR EXISTS (SELECT 1 FROM sessions)
           FROM platform_status`).Scan(&signedIn)
	if err != nil {
		return false, fmt.Errorf("platform: read sign-in state: %w", err)
	}
	return signedIn, nil
}

// MarkFirstSignin flips first_signin_at to `at` if it is currently NULL.
// Subsequent calls are no-ops (the UPDATE's WHERE first_signin_at IS NULL
// filters them out). Returns (didWrite, error): didWrite is true on the
// first call that actually flips the marker; false on every subsequent
// idempotent no-op. The caller (the BFF route's upstream handler) uses
// didWrite to know whether to also delete the bootstrap-token file.
//
// `at` is supplied by the caller for testability — production passes
// time.Now().UTC().
func (s *Status) MarkFirstSignin(ctx context.Context, at time.Time) (bool, error) {
	if s.writePool == nil {
		return false, ErrWriteNotConfigured
	}
	tag, err := s.writePool.Exec(
		ctx,
		`UPDATE platform_status
            SET first_signin_at = $1,
                bootstrap_token_consumed_at = $1
            WHERE first_signin_at IS NULL`,
		at.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("platform: mark first signin: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ResetBootstrap clears bootstrap_token_consumed_at so a re-issued
// bootstrap token can be consumed again. If first_signin_at is already
// set and `force` is false, returns ErrResetForbidden — re-arming
// bootstrap after a real user has signed in is a foot-gun and requires
// explicit intent (slice 073 AC-8, P0-A6).
//
// When force is true and first_signin_at is set, ResetBootstrap also
// clears first_signin_at — the operator is effectively declaring "treat
// this as a fresh install again". This is the recovery path for the case
// where the platform got into a corrupted state and the operator wants
// the install-state endpoint to return first_install=true so the login
// UX flips back to the guidance mode.
func (s *Status) ResetBootstrap(ctx context.Context, force bool) error {
	if s.writePool == nil {
		return ErrWriteNotConfigured
	}
	var firstSigninAt *time.Time
	err := s.writePool.QueryRow(ctx, `SELECT first_signin_at FROM platform_status`).Scan(&firstSigninAt)
	if err != nil {
		return fmt.Errorf("platform: read platform_status: %w", err)
	}
	if firstSigninAt != nil && !force {
		return ErrResetForbidden
	}
	_, err = s.writePool.Exec(
		ctx,
		`UPDATE platform_status
            SET first_signin_at = NULL,
                bootstrap_token_consumed_at = NULL`,
	)
	if err != nil {
		return fmt.Errorf("platform: reset bootstrap: %w", err)
	}
	return nil
}

// TenantCount returns the number of tenants on the install. It reads through
// the writePool (BYPASSRLS migrate role): `tenants` is RLS-scoped, so the app
// pool without a tenant GUC would count zero. The reset-bootstrap endpoint
// uses it to admit a tenant admin key only on a single-tenant install (#1851).
//
// The all-zeros tenant is not a tenant (#1885): it is excluded, as in
// migrations 20260810000000_single_tenant_bootstrap_super_admin.sql and
// 20260811000000_oauth_client_tenant_binding.sql. Counting it would make a
// single-tenant install that has the row look multi-tenant and refuse the
// admin-key fallback.
func (s *Status) TenantCount(ctx context.Context) (int, error) {
	if s.writePool == nil {
		return 0, ErrWriteNotConfigured
	}
	var n int
	if err := s.writePool.QueryRow(ctx,
		`SELECT count(*) FROM tenants WHERE id <> '00000000-0000-0000-0000-000000000000'`,
	).Scan(&n); err != nil {
		return 0, fmt.Errorf("platform: count tenants: %w", err)
	}
	return n, nil
}
